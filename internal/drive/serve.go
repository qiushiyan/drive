package drive

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qiushiyan/drive/internal/batch"
)

// Page serves the batch's overview as a web page its owner opens when they
// choose, read on demand and never pushed. A visit never waits for the live
// reads: it is answered at once from the record, which says what is still
// being read rather than showing an older read as where things stand, and the
// page then asks for itself again, settled, and takes the parts that waited.
// One read of a batch runs at a time and is reused for ReuseFor after it
// ends, since each costs a lookup per session. A settled visit waits for it
// up to Deadline, so a stuck lookup never stalls one; a read still running
// after GiveUpAfter is left to finish on its own, and the next visit starts
// another.
type Page struct {
	ReuseFor    time.Duration
	Deadline    time.Duration
	GiveUpAfter time.Duration

	// Owners are the tailnet logins that may answer on the page, and
	// Loopback says it listens only where tailscale serve reaches it, which
	// is what makes the login it is sent believable. With either missing
	// the page only reads.
	Owners   []string
	Loopback bool

	sameOrigin *http.CrossOriginProtection
	d          *Driver
	mu         sync.Mutex
	reads      map[string]*pageReads // by batch
}

// pageReads is a batch's newest read that ended well, and the read under
// way, if any.
type pageReads struct {
	last, running *pageRead
}

// pageRead is one read of a batch.
type pageRead struct {
	began time.Time     // on the wall clock, which giving up counts on
	done  chan struct{} // closed when it ends
	ov    *Overview
	err   error
	ended time.Time // on the driver's clock, which reuse counts from
}

// NewPage is the page of d's batches: recently active ones, or the
// one --batch or --driver names.
func NewPage(d *Driver) *Page {
	return &Page{ReuseFor: 10 * time.Second, Deadline: 20 * time.Second, GiveUpAfter: 2 * time.Minute, sameOrigin: http.NewCrossOriginProtection(), d: d, reads: map[string]*pageReads{}}
}

// visit is how much of the live reads a request asks for.
type visit int

const (
	asksOnly visit = iota // none: it starts no read and waits for none
	atOnce                // a fresh read, else the record, with a read started
	settled               // that read, waited for
)

func (p *Page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// Every request that changes anything passes admit before its route
		// is read, so no route added later can skip it.
		who, status, why := p.admit(r)
		switch {
		case status != 0:
			if status == http.StatusMethodNotAllowed {
				w.Header().Set("Allow", "GET, HEAD")
			}
			http.Error(w, why, status)
		case r.Method == http.MethodPost && r.URL.Path == "/answers":
			p.answers(w, r, who)
		default:
			http.NotFound(w, r)
		}
		return
	}
	onlyAsks := r.URL.Path == "/decisions"
	if r.URL.Path != "/" && !onlyAsks {
		http.NotFound(w, r)
		return
	}
	query, how := r.URL.Query(), atOnce
	switch {
	case onlyAsks:
		how = asksOnly
	case query.Has("live"):
		how = settled // the page's script, for the parts that waited on a read
	}
	ovs, quiet, err := p.overviews(query.Get("batch"), how)
	if err != nil {
		http.Error(w, "the batch could not be read: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store") // a reload asks again, and reuses a read within ReuseFor
	if onlyAsks {
		// What a visible page compares with the key it was drawn with.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, decisionKey(ovs))
		return
	}
	var form *PageForm
	if p.owner(r) != "" {
		form = &PageForm{}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(pageHTML(ovs, p.d.now(), quiet, form))
}

// ownerHeader is the login tailscale serve names a tailnet reader by. Serve
// removes a copy the reader sent, and sends none for Funnel traffic or a
// tagged device, so a request without it is never the owner's.
const ownerHeader = "Tailscale-User-Login"

// owner is the login r may answer as, "" for a reader. The header is only
// to be believed behind the proxy, so a page listening anywhere but
// loopback, where anyone who reaches it can send the header, has no owners.
func (p *Page) owner(r *http.Request) string {
	if who := r.Header.Get(ownerHeader); p.Loopback && who != "" && slices.Contains(p.Owners, who) {
		return who
	}
	return ""
}

// admit says who a request that changes something comes from, or the
// status and words that refuse it: a page with no owners only reads, a
// browser sent here by another site is refused, and so is anyone but an
// owner.
func (p *Page) admit(r *http.Request) (who string, status int, why string) {
	if !p.Loopback || len(p.Owners) == 0 {
		return "", http.StatusMethodNotAllowed, "the page only reads"
	}
	if err := p.sameOrigin.Check(r); err != nil {
		return "", http.StatusForbidden, "the page takes answers only from its own form"
	}
	if who = p.owner(r); who == "" {
		return "", http.StatusForbidden, "only the batch's owner answers here"
	}
	return who, 0, ""
}

// answers takes the form's submission: every answer written for a batch
// goes to that batch as one reply, each batch's on its own, since each has
// its own log and its own driver. When all were taken the reader is sent
// back to the page, which shows each reply beside its question; when any
// was refused the page is drawn with what was written kept, saying why.
func (p *Page) answers(w http.ResponseWriter, r *http.Request, who string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "the form could not be read: "+err.Error(), http.StatusBadRequest)
		return
	}
	scope := r.PostForm.Get("scope")
	written := map[string][]PageAnswer{} // by batch
	form := &PageForm{Posted: true, Values: map[string]PageAnswer{}}
	for field := range r.PostForm {
		name, ok := strings.CutPrefix(field, "ver:")
		if !ok {
			continue
		}
		batchName, ask, _ := strings.Cut(name, "/")
		in := PageAnswer{Ask: ask, Words: strings.TrimSpace(r.PostForm.Get("words:" + name)), Recommended: r.PostForm.Get("rec:"+name) != ""}
		if scope != "" && batchName != scope || in.Words == "" && !in.Recommended {
			continue // another tab's, or left blank
		}
		stood, seen, _ := strings.Cut(r.PostForm.Get(field), ".")
		nanos, _ := strconv.ParseInt(stood, 10, 64)
		in.Stood, in.Seen = time.Unix(0, nanos), seen
		written[batchName] = append(written[batchName], in)
		form.Values[name] = in
	}
	live, err := p.d.Store.Live()
	if err != nil {
		http.Error(w, "the batches could not be read: "+err.Error(), http.StatusInternalServerError)
		return
	}
	refused := len(written) == 0
	if refused {
		form.Outcomes = append(form.Outcomes, outcomeView{Text: "Nothing was sent: no answer was written."})
	}
	for _, name := range slices.Sorted(maps.Keys(written)) {
		in := written[name]
		slices.SortFunc(in, func(a, b PageAnswer) int { return cmp.Compare(askNumber(a.Ask), askNumber(b.Ask)) })
		var id string
		err := error(&Refused{Reason: "batch " + name + " is no longer live"})
		if slices.ContainsFunc(live, func(b *batch.Batch) bool { return b.Meta.Name == name }) {
			to := *p.d // a driver of its own, bound to this batch
			to.BatchName, to.DriverName, to.bound, to.boundFor = name, "", nil, ""
			id, err = to.Reply(who, in)
		}
		if err != nil {
			refused = true
			form.Outcomes = append(form.Outcomes, outcomeView{Text: name + ": " + firstLine(err.Error()) + ". What you wrote is kept below."})
			continue
		}
		form.Outcomes = append(form.Outcomes, outcomeView{OK: true, Text: fmt.Sprintf("%s: sent to its driver as %s.", name, id)})
		for _, a := range in {
			delete(form.Values, fieldName(name, a.Ask)) // sent, so its field starts empty
		}
	}
	if !refused {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	ovs, quiet, err := p.overviews(scope, atOnce)
	if err != nil {
		http.Error(w, "the batch could not be read: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	_, _ = w.Write(pageHTML(ovs, p.d.now(), quiet, form))
}

// askNumber orders a reply's answers as the page lists their asks.
func askNumber(id string) int {
	n, _ := strconv.Atoi(strings.TrimLeft(id, "A"))
	return n
}

// overviews reads the batches the page shows: the one --batch or --driver
// names, else recent live batches and the one a direct link names.
// Batches are resolved once per visit and read at once, each on its own
// deadline, so one slow batch keeps none of the others off the page.
func (p *Page) overviews(linked string, how visit) ([]*Overview, int, error) {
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
		if how == asksOnly {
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
			ov, err := p.overview(b, how == settled)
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

// overview is b's last read if it is fresh. Otherwise a read runs, and it is
// what that gives when wait is set and it ends within the deadline, else what
// the record holds, marked as still being read.
func (p *Page) overview(b *batch.Batch, wait bool) (*Overview, error) {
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

	if wait {
		select {
		case <-r.done:
			return r.ov, r.err
		case <-time.After(p.Deadline):
		}
	}
	ov, err := p.d.overviewOf(b, false)
	if err != nil {
		return nil, err
	}
	ov.Reading = true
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
