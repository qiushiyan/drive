package drive

import (
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
)

// Page serves the batch's overview as a web page its owner opens when they
// choose, read on demand and never pushed. One read of a batch runs at a
// time and is reused for ReuseFor after it ends, since each costs a lookup
// per session. A visit while a read runs waits for what is left of that
// read's Deadline, then is answered from the record alone, so a stuck lookup
// never stalls the page; a read still running after GiveUpAfter is left to
// finish on its own, and the next visit starts another.
type Page struct {
	ReuseFor    time.Duration
	Deadline    time.Duration
	GiveUpAfter time.Duration

	d     *Driver
	mu    sync.Mutex
	reads map[string]*pageReads // by batch
}

// pageReads is a batch's newest read that ended well, and the read under
// way, if any.
type pageReads struct {
	last, running *pageRead
}

// pageRead is one read of a batch.
type pageRead struct {
	began time.Time     // on the wall clock, which the deadline counts on
	done  chan struct{} // closed when it ends
	ov    *Overview
	err   error
	ended time.Time // on the driver's clock, which reuse counts from
}

// NewPage is the page of d's batches: recently active ones, or the
// one --batch or --driver names.
func NewPage(d *Driver) *Page {
	return &Page{ReuseFor: 30 * time.Second, Deadline: 20 * time.Second, GiveUpAfter: 2 * time.Minute, d: d, reads: map[string]*pageReads{}}
}

func (p *Page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the page only reads", http.StatusMethodNotAllowed)
		return
	}
	onlyAsks := r.URL.Path == "/decisions"
	if r.URL.Path != "/" && !onlyAsks {
		http.NotFound(w, r)
		return
	}
	ovs, quiet, err := p.overviews(r.URL.Query().Get("batch"), onlyAsks)
	if err != nil {
		http.Error(w, "the batch could not be read: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store") // a reload asks again, and is answered within ReuseFor
	if onlyAsks {
		out, err := decisionsHTML(ovs, p.d.now())
		if err != nil {
			http.Error(w, "the decisions could not be read", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(out)
		return
	}
	_, _ = w.Write(pageHTML(ovs, p.d.now(), quiet))
}

// overviews reads the batches the page shows: the one --batch or --driver
// names, else recent live batches and the one a direct link names.
// Batches are resolved once per visit and read at once, each on its own
// deadline, so one slow batch keeps none of the others off the page.
func (p *Page) overviews(linked string, onlyAsks bool) ([]*Overview, int, error) {
	var bs []*batch.Batch
	var quiet int
	if p.d.BatchName != "" || p.d.DriverName != "" {
		b, err := p.d.resolve()
		if errors.Is(err, batch.ErrNoBatch) {
			return []*Overview{{Zone: time.Local, At: p.d.now()}}, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
		bs = append(bs, b)
	} else {
		live, err := p.d.Store.Live()
		if err != nil {
			return nil, 0, err
		}
		cutoff := p.d.now().Add(-5 * 24 * time.Hour)
		bs = slices.DeleteFunc(live, func(b *batch.Batch) bool {
			return b.Meta.Name != linked && b.QuietSince(cutoff)
		})
		quiet = len(live) - len(bs)
	}
	if len(bs) == 0 {
		return []*Overview{{Zone: time.Local, At: p.d.now()}}, quiet, nil
	}
	ovs := make([]*Overview, len(bs))
	var wg sync.WaitGroup
	for i, b := range bs {
		if onlyAsks {
			// Never start or wait for a live read on a refresh.
			last := p.lastRead(b)
			ov, err := withDecisions(b, last)
			if err != nil {
				ov = recordUnread(b, last, err, p.d.now())
			}
			ovs[i] = ov
			continue
		}
		wg.Go(func() {
			ov, err := p.overview(b)
			if err == nil {
				ov, err = withDecisions(b, ov)
			}
			if err != nil {
				ov = recordUnread(b, p.lastRead(b), err, p.d.now())
			}
			ovs[i] = ov
		})
	}
	wg.Wait()
	return ovs, quiet, nil
}

// lastRead is b's newest live read, nil before the first.
func (p *Page) lastRead(b *batch.Batch) *Overview {
	p.mu.Lock()
	defer p.mu.Unlock()
	if rs := p.reads[b.Meta.Name]; rs != nil && rs.last != nil {
		return rs.last.ov
	}
	return nil
}

// recordUnread is b once its log cannot be read: its questions as last read
// stay beside the reason, since an empty list would tell the owner nothing
// waits on them, and the other batches read on.
func recordUnread(b *batch.Batch, last *Overview, err error, now time.Time) *Overview {
	ov := Overview{Batch: &b.Meta, Zone: zoneOf(b), At: now}
	if last != nil {
		ov = *last
		ov.lastRead = last.At
	}
	ov.Live = "its record could not be read: " + firstLine(err.Error())
	ov.recordUnread = true
	return &ov
}

// withDecisions overlays the log on a private copy. Session and PR reads
// are shared across visitors and keep their original timestamp.
func withDecisions(b *batch.Batch, snapshot *Overview) (*Overview, error) {
	evs, err := b.Events()
	if err != nil {
		return nil, err
	}
	ov := Overview{Batch: &b.Meta, Zone: zoneOf(b)}
	if snapshot != nil {
		ov = *snapshot
	}
	_, asks, _ := batch.Records(evs)
	ov.Asks, ov.Answered = splitAsks(asks)
	ov.askMembers = batch.Members(evs)
	return &ov, nil
}

// overview is b's last read if it is fresh, else what a read gives within
// its deadline, else what the record holds.
func (p *Page) overview(b *batch.Batch) (*Overview, error) {
	p.mu.Lock()
	rs := p.reads[b.Meta.Name]
	if rs == nil {
		rs = &pageReads{}
		p.reads[b.Meta.Name] = rs
	}
	if l := rs.last; l != nil && p.d.now().Sub(l.ended) < p.ReuseFor {
		p.mu.Unlock()
		return l.ov, nil
	}
	r := rs.running
	if r == nil || time.Since(r.began) > p.GiveUpAfter {
		r = &pageRead{began: time.Now(), done: make(chan struct{})}
		rs.running = r
		go p.read(b, rs, r)
	}
	p.mu.Unlock()

	wait := time.NewTimer(max(p.Deadline-time.Since(r.began), 0))
	defer wait.Stop()
	select {
	case <-r.done:
		return r.ov, r.err
	case <-wait.C:
	}
	ov, err := p.d.overviewOf(b, false)
	if err != nil {
		return nil, err
	}
	ov.Live = "the sessions are still being read, since " + r.began.In(ov.Zone).Format("15:04:05")
	return ov, nil
}

// read reads b live into r. A read that ends after a newer one does not
// replace it.
func (p *Page) read(b *batch.Batch, rs *pageReads, r *pageRead) {
	ov, err := p.d.overviewOf(b, true)
	p.mu.Lock()
	r.ov, r.err, r.ended = ov, err, p.d.now()
	if rs.running == r {
		rs.running = nil
	}
	if err == nil && (rs.last == nil || r.began.After(rs.last.began)) {
		rs.last = r
	}
	p.mu.Unlock()
	close(r.done)
}
