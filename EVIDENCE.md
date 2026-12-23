# Drive maintenance evidence

## 2026-12-23

### A send waited on what had already landed

**Decision: a wait on a transcript looks when the file is written, asked by a stat ten times a second, rather than every 2 s.** Of 1,140 sends in three weeks that arrived, `/compact` aside, the median took 9.6 s. From the first assistant row's own timestamp to the send's return was 3.2 s, which is two waits. Claude Code (2.1.357) writes a response's rows only once the response is done, so a finished thinking row reached the file a median 2.1 s after its timestamp. The rest, a median 1.5 s after the response's last row, was drive's 2 s look.

Timed on real sessions, from the row reaching the file to `drive send` returning:

| Transcript | Before (`3d7c7f5`) | After (`c3a4461`) | CPU for the whole send, before and after |
| --- | --- | --- | --- |
| Short | median 0.93 s, most 1.58 s (13 sends) | median 0.05 s, most 0.10 s (10) | 0.5 s, 0.4 s |
| 60 MB | median 1.19 s, most 1.34 s (6) | median 0.11 s, most 0.15 s (6) | 0.63 s, 0.55 s |

Eight seconds of waiting on a 60 MB transcript that nothing wrote took 7 ms of CPU, and 78 ms on a session with no transcript yet. Finding a transcript listed each of 1,813 project folders, 57 ms a look, against 51 ms to read one of 64 MB. An open with a first step took 3.1 s against 5.8 s, as its session was looked for every 2 s too; the first steps of eight opened together all arrived whole. With a `rex` that dropped the Enter, a send still ended unknown after a minute with the line in the box, with one that dropped the line's first three characters it was recovered, and a model that does not exist failed the send with its API error.

**Decision: a send watches the turn it started for a failure for 5 s, not 15 s.** The owner chose it on 2026-12-23. 226 of the 1,140 sends ran the 15 s out on a long first response. Of the failures that were a turn's first answer, the 590 usage limits and 3 missing models of the last month came within 0.7 s of the prompt and the 4 rejected logins on record within 2.3 s; one invalid request came at 7.3 s. Applied to the same sends, the looks above take 204 minutes to about 171; a 5 s window to about 110 and a 3 s one to 82, by estimate. A second count, over every main-session transcript of three weeks, found 594 of 595 such failures within 3 s and one between 5 and 15 s; 813 Codex rollouts of 45 days hold no turn that failed as its first answer. A later failure is told by the session's wake, or in a batch without wakes by its next `read` or `wait`. Reopen it if failures start arriving after sends have returned.

**Rejected:**
- Reading only what was appended to a transcript: a send reads it whole a handful of times, 51 ms each at 64 MB, and a second way to read it would have to agree with the first when Claude Code rewrites a file.
- Taking the screen's token count as the answer: it shows a response under way before any row does, but in words Claude Code rewords, and a stream that then fails would be missed.
- A shorter pause than the second between a line and its Enter, most of the 1.2 s before the prompt is recorded: it is what lets the line be drawn and checked first, and nothing here measured it shorter.

## 2026-12-22

### A brief buried by its builder's own wait

**Decision: the reply to a step its driver sent for that reply (a recap, a strategic-review brief) is left for its listener the moment its turn ends, whatever still runs, until a wake since its step has told it.** On 2026-12-21 a builder wrote its brief at 17:31:24 while its CI wait ran. The wake was held by the 3-minute gap after the wake before; the wait ended at 17:32:54 and resumed the builder, whose next turn ended waiting on a new job and was held two hours. The owner noticed at 17:38. Of 111 brief requests in the batch logs, 87 could be matched to their reply: brief to reviewer took a median 148 s, and the 4 whose builder resumed on its own before the wake took 7 minutes to 4 hours. A stricter join on the pull request and brief path gave 149.5 s over 30 reviewer opens. In session batches 520 of 1,742 posts were held by the gap, 311 of them replies to a step sent after the post before (137 recap, 68 brief, 23 `/compact`), and only 29 of those carried another session along.

Webhook batches keep the quiet minute and the gap and run holds, as a post there starts a paid run, possibly inside the run that sent the step. They take the same rule otherwise, so a brief there skips its job hold and its builder's own later turns post as any turn does: one rule rather than two. The cost is a run for the brief's own wake, which the old pacing buried under the builder's next turn.

**Rejected:**
- Watching for the `/strategic-review` line: drive already knows which step it sent and when its turn ended.
- drive opening the reviewer itself: about 9 s saved, with the model, goal and room decisions moved into the engine.
- A driver rule to read the builder back on the next wake of any kind: it still waits on some other wake.
- `/compact` in the list: its reply is not read.

**The builder stops its own wait before it replies.** The snippet asks for it, so no driver has to: two drivers told builders that day to keep their wait running. In 6 of 6 real builders told to stop a wait before writing the brief (TaskStop 5, kill 1), the stopped job's notification was absorbed by that same turn, and nothing resumed them afterwards; the late `killed` notifications elsewhere came 20 to 30 minutes after a turn, from jobs stopped outside it.

**Review found five faults the gap had hidden or the first build missed.** Two watches ending together could tell the same replies twice, and a watch whose session finished a newer turn meanwhile could tell its overtaken reply over the newer one, as a watch plans and reads what it carries before the batch lock; the claim now posts only while the session's wake record carries the stamp its plan read, which moves when a post about the session begins or lands and when a step is sent. A take that showed a timer as well recorded the overtaken brief as told, which recreated the two-hour hold; a take now names the sessions it kept watching, and the run it started still counts for pacing, hearing and metrics whichever watch carried which. A session opened again on its conversation told an answered brief again; a step now counts only for the block it was sent to.

**Not built: reading the reply to the step itself.** A builder that resumes before its driver reads the brief still buries it from what the listener prints, in three ways: before the watch's look, up to 5 s, when the brief is never posted and the turn that resumed is posted at once in its place; between the post and the take, a few seconds while a listener runs and as long as none does (one take came 675 s after its post, `burns-2026-12-14`); and, resuming and finishing before the take, with a newer reply shown and nothing on record. The driver sends the snippet again. 0 of 87 briefs had a notification within 20 s of the reply. The log shows only the second way directly. This screen prints it, every brief asked for again before its reviewer opened, and every brief whose reviewer opened more than five minutes after it was first asked for, or not yet; each of those is read in its builder's transcript for a turn the builder started itself between its brief and the reviewer. Over December it flags 9 briefs, among them all 4 known to be buried. Build the prompt-anchored read (the reply that ended the turn the send's prompt started, across the three transcript readers) at the first brief found buried on this build:

```bash
python3 -I - ~/.local/state/drive/batches/*/events.jsonl <<'PY'
import json, sys
from datetime import datetime
T = lambda s: datetime.fromisoformat(s.replace("Z", "+00:00"))
BRIEF, SINCE = "strategic-review-brief", T("2026-12-22T00:00:00Z")
for path in sys.argv[1:]:
    asked = {}   # builder -> when it was first asked for a brief that no reviewer has opened on yet
    latest = {}  # builder -> whether its latest delivered step asked for the brief
    woke, last = {}, {}  # builder -> its brief's wake not yet taken; -> its latest wake
    for line in open(path):
        e = json.loads(line)
        s, at = e.get("session", ""), e["at"]
        if T(at) < SINCE:
            continue
        if e["kind"] == "send" and e.get("outcome") in ("arrived", "queued", "recovered"):
            latest[s] = e.get("key") == BRIEF or e.get("text", "").strip().lstrip("/$") == BRIEF
            woke.pop(s, None)
            if latest[s] and s in asked:
                print(path, s, "brief asked for again at", at, "before a reviewer opened: read its builder's transcript")
            elif latest[s]:
                asked[s] = at
        elif e["kind"] == "wake" and e.get("inbox") and latest.get(s):
            last[s] = at
            if e.get("why") == "sent-for":
                woke[s] = at
        elif e["kind"] == "taken":
            kept = set(e.get("resumed", [])) | (set(woke) if e.get("outcome") == "resumed" else set())
            for k in kept & set(woke):
                print(path, k, "brief woken at", woke[k], "and taken while its builder worked: buried")
            woke.clear()
        elif e["kind"] == "open-intent" and (s.startswith("sr") or "strategic-review" in e.get("text", "")) and asked:
            # its builder: one the reviewer is named after, else the one woken last
            k = next((k for k in asked if k in s), max(asked, key=lambda k: last.get(k, asked[k])))
            mins = (T(at) - T(asked.pop(k))).total_seconds() / 60
            if mins > 5:
                print(path, k, f"reviewer opened {mins:.0f} min after the brief was asked for: read its builder's transcript")
    for k, at in asked.items():
        print(path, k, "brief asked for at", at, "and no reviewer opened yet: read its builder's transcript")
PY
```

## 2026-12-21

### Transcripts read through encoding/json/v2

At `c4eadcc` the ten longest Claude Code transcripts (543 MB) read in 0.74 s of CPU against 1.26 s before, and the ten longest Codex rollouts (270 MB) in 0.44 s against 1.18 s, the two readers taking turns in one process. Decoding a Codex row once instead of twice saves about 37% over a plain port, and reusing a row's buffers about 4%. Both readers gave the same result on 461 Claude Code, 73 Codex and 710 Antigravity transcripts.

### The page waited for every live read

**Decision: the page opens on the record and fills in the rest, and no older read stands in for one under way.** It took 4 to 18 s to open whenever its last read was over 30 s old, and it reloads itself after a minute away, so every return to it waited. A read has three steps in a row for each batch: Rex and the processes, `claude-steps summary`, then `gh` once per pull request. One profiled read of four batches finished them at 1.8, 3.8 and 5.7 s with 22 pull requests. A page drawn from a fresh read took 5 ms, and one drawn from the record alone 104 ms with nothing cached.

`claude-steps` listed its whole store for every session it was asked about. Under load a summary reached drive's 10 s limit in both reads timed, and the page showed that batch without stages or pull requests. Since its `ea7bc56`, two reads under similar load took 7.7 and 5.8 s, against 18.2 and 13.8 s, and no summary took over 1.4 s.

**Rejected: showing the last read, dated, until the new one ends.** It is the usual answer, and it was the first proposal. The owner would rather wait than read where a session no longer stands, and a date beside a wrong state does not make it right.

**Rejected: reading in the background so that a fresh read is always at hand.** At 22 pull requests a read, one every 30 s or so is over 2,000 `gh` lookups an hour against a limit of 5,000, whether or not anyone looks.

**Browser check.** Hold the live read of a fake batch for 5 s and open the page at 390px. In Chrome, at the top, scrolled, on All and at a session's link, the parts filled in place, an opened session stayed open and the questions were the same element. A linked session stayed where the link put it. With the server stopped during the read, the page said the sessions could not be read and offered Reload. Telling a reader's scroll from the browser's own jump to an anchor by the scroll position failed, which is why the script goes by input. Repeat after a change to `fill`, `take` or `route`.

### How a batch's page is laid out

**Decision: a batch opens on Now, with every open question unfolded and all of them listed in view, and keeps what is past on its Record, a line each.** On a 390px screen one night's batch ran 12,072px, 59% of it past decisions, 15% authority and 5% the sessions at work. Up to 12 questions had been open at once in it, and with 12 open, Send sat 9,446px down. Of 698 questions on record the median was 339 characters and the longest 1,627; 92 numbered their options and 47 held an address. Of 317 session labels, 293 were longer than the five characters or so their tile showed.

The owner compared five live versions over a copy of that record with 12 questions reopened. Page lengths are for that batch at 390px.

| Version | Length | Outcome |
| --- | ---: | --- |
| One scroll, as it was | 17,592px | Replaced |
| Now and Record, questions in a list | 10,380px | The base. Its own cards for decisions lost to the ledger's lines |
| Ledger: a line for every question, session and decision | 3,531px | Rejected for questions: only the first stood open, so the owner had to open each to see what waits. Its lines were kept for the Record |
| Since you looked: a feed of what changed, sessions in a side panel | 11,726px | Rejected. Its open questions suited the owner, its cards for past decisions did not, and driver notes filled much of the feed |
| Now and Record, with every question open, the list in view and the ledger's lines | 10,943px | Chosen |

**Rejected: one question at a time.** It was the shortest by far (2,142px under Now and Record) and hides the rest just as folding does. Reopen it if owners stop partway through a long list.

**Batches are called by their own names.** Tabs used to take the Rex session's name as the project's. Recent batches open Rex sessions of their own, so tabs read `batch-1220` or `session`, and two batches of one project needed a rule to tell them apart.

A link to a batch used to open past its questions: the browser scrolled to the batch's section, which came below them, after the script had scrolled to the top. The page is checked by hand in Chrome at 390, 768, 1024, 1180 and 1440px. No test runs its script.

## 2026-12-20

### A Codex reply after daemon recovery

Two workers completed after a daemon restart on 17–18 December. Their watches missed both replies and Drive refused the next steps. Each rollout was a single file. The December 19 rewind changes selected the right rows, but the reader discarded completion because the restarted turn had no new user message.

Reading the saved event sequences with message bodies replaced reproduced both unanswered prompts. Two further sequences showed an automatic compaction arriving before the user message, which the reader counted as a typed command. At `937043e` all four completions answer the intended prompt and the only standalone compaction left is the one the driver sent. A third recovered worker that received a new message continued to read correctly. The fake driver checks that the prompt stays pending during work, the listener receives the result and the following send succeeds.

## 2026-12-19

### A worker resumes before its driver listens

Of 27 listener results that only reported a session working again, 26 had a task notification within three seconds of the post. In one case the job disappeared at 11:35:40. The listener saw work at 11:35:45 and the worker finished at 11:36:11. The watchdog restored the watch at 11:39:32. The next post came at 11:40:35.

At `f338526`, replaying the gap in the fake terminal posted the waiting reply 31 seconds before the decision. With `ebcfc02` the watch posts once after the decision stays quiet. When work resumes even later, the listener restores the watch and keeps waiting unless something else needs the driver. The replay also covers a job that never resumes, a failed restoration and a concurrent timer. A separate case at `ba87333` keeps a carried decision when its carrier resumes.

In 75 verified decision briefs, 38 had sends between recording the question and presenting the brief. Eight of the nine slow briefs included sends. One compaction confirmation took 88 seconds. This supports putting decisions before unrelated work. The listener replay measures wake behavior only. To judge the reporting change, compare record-to-message delays and messages per group of decisions in driver transcripts. A log entry alone cannot establish when the owner saw the question.

### The page says when questions changed

**Decision: a visible page shows a reload bar when its open questions change, rather than redrawing them in place.** In-place redraw (`76d9283`) kept a second rendering of the questions, their totals, tab counts and session chips in the page's script. It needed a review round to make them agree (`d045341`), and only a manual browser run checked it. The owner reads the driver's conversation while working and the page when away, and a page left in the background reloads when they come back. At `cbe1724` the script compares a key of the record and the server draws everything. Chrome against a fake batch showed no bar while nothing changed, a bar without a redraw after a new question, the question after Reload, and a warning that cleared once a failed check succeeded.

### Reading a rewound Codex thread

**Decision: cut a rewound thread where each file's first row places it.** Every Codex rollout row carries an `ordinal`, its place in the thread's history. Across all 592 rollouts on Mini 2 (Codex 0.166.0 to 0.179.0), ordinals ran without a gap within every file. Each of the six continuations from 0.177.3 to 0.178.0 started at the ordinal that its session header's count of kept rows named. The one 0.179.0 continuation, a rewind to the first prompt after a content-filter refusal, carried no such count and started at ordinal 0. The earlier reader cut by that count, and refused the thread, which left the session unreachable for reads and sends. At `cdafc0c` the seven real rewound threads read the same prompts, replies and states as at `3854a73`. No 0.179.0 rewind to a later prompt, and no thread with two continuations, has been seen yet.

**Rejected: reading only the newest file.** For 1 to 62 s after each real rewind, the continuation held no turn yet. Reading it alone would show an empty thread while the owner edits, and lose the prompts typed since the driver's last step. It is the fallback when a file's rows carry no ordinal, not the model.

**Rejected for now: asking Codex's app-server.** The 0.179.0 schema offers `thread/read`, `thread/turns/list` and `thread/items/list`, which would remove file reading altogether. It costs a JSON-RPC client, a running daemon to read a closed thread, and a surface Codex marks experimental. Reconsider if Codex stops numbering rollout rows, or renumbers them in a way the ordinal cut cannot absorb.

## 2026-12-18

### What changed for drivers

**A quick restart of `drive listen` answers the wake it follows.** On December 14 a driver took two wakes and restarted its listener about four seconds after each take. The next recorded driver traces came 20m24s and 15m36s after delivery. Both gaps crossed the ten-minute threshold for an unanswered wake. The previous trace was less than a minute old in each case, so the old reader suppressed the restart. Twelve of 1,665 primary inbox deliveries had a trace that recent. Only two had both a take and a gap that long before the next recorded trace. No claim about paid runs saved.

In `ad5d7f2` a fresh post ends the window for combining reads. In the two-timer replay neither post had a trace before the fix. After it, the restart answers the first and taking the second leaves it unanswered. A separate replay of a read and a later post with the same timestamp changed from zero strikes to one. Log order now settles that case for pacing as it does for the session's wake.

**One driver takes each wake.** Five indexed tool results mentioned an already-running listener. Simultaneous starts were a separate stress test. Run three real `drive listen` processes together against an empty private session batch, sample after 320 ms, then stop only those children. Across ten trials at `c9bc279`, 21 processes waited and nine failed renaming the shared temporary pidfile. At `08537d5`, exactly one waited per trial, 20 reported an existing listener and none failed. Ten race-enabled repeats of the six-caller Go test also passed.

A handoff during a read let the old driver take the reply. A replacement driver starting immediately could also miss a timer because the previous listener still held the name. Both failed on the baseline in the fake terminal. Both passed after `ad5d7f2`. Claims, handoffs and takes share the batch lock. A change of conversation distinguishes listeners. Moving the same conversation keeps its listener. The log format, original listener name before any handoff and older watch command lines remain valid. A listener already running an old executable keeps its old behavior until it exits.

**A new park cannot erase its only deadline.** Of 395 parks, 64 replaced parks. Three dropped a deadline. One on December 6 had neither an open ask nor a hold and dropped a check due at 05:34 UTC. Replaying `drive park S6@… --until 1h 'check the build'` followed by an untimed park on the same view returned success twice. After `6698dd8` the second is refused, leaving the original deadline. Opening an ask first permits the change and the previous deadline stays quiet.

**The watchdog checks the whole reminder before Enter.** Four doorbell records motivated testing this recovery path. In the fake terminal, a draft starting with `[drive]`, an edited reminder and a draft substituted while the watchdog typed all received Enter. The substituted words also reached the failure log. In `2505be5` the watchdog leaves those drafts alone, checks whether a listener has started and still submits an intact wrapped reminder after a lost Enter. No live draft incident was established. Rex capture and key delivery are separate operations. A change after the final capture can still race Enter. A garbled turn is reported without interrupting the driver or clearing the box.

### Follow-up after review

**Five quiet days hide a live batch from All.** A batch created on December 11 last logged activity on December 12 at 15:27 UTC and was still shown on December 18. With the reviewed build installed on December 18, the local and tailnet responses each had All and two recent tabs. The older batch was absent. The footer counted the hidden batch. Opening the page left it live. A webhook driver's reads count as activity, including reads from an ordinary shell that Drive cannot distinguish from the bot.

**Browser check.** With a recent and a quiet live batch on the same host, open `/#all`, then the recent batch's fragment, then the quiet batch's fragment. In Chromium the active tab followed all three. The quiet link reloaded with its batch name in the query. Selecting All dropped the query and the quiet batch. Back and Forward restored the corresponding tabs. On the final install we repeated the navigation through All and checked that a bare `/?batch=NAME` stayed on its tab. Removing both redirects in a scratch tree left the Go page tests green. They exercise HTTP selection, not fragment navigation. Repeat the browser check after changes to the router.

**Rex and the watchdog.** The installed `drive batch current --block ID` printed the expected batch and a newline for a live driver. A worker and a missing block each produced zero bytes. All three exited 0 with empty stderr. Removing each no-match branch separately broke the expanded CLI test for a missing block and an ambiguous Codex pane respectively. In the fake terminal, losing three initial keystrokes stalled a reminder before Enter. Claude Code now receives the complete reminder through that loss. Antigravity receives the original line without padding. A loss beyond the padding that changes the reminder still leaves it unsent.

**Listener lock.** In a scratch copy of `eda892c`, replacing the claim's locked read with an ordinary events read failed `go test -race -count=30 -run '^TestSimultaneousListenersClaimOnePidfile$' ./internal/drive` in 30 of 30 runs. With the lock, all 30 passed. The reviewed code passed uncached `make check` with 446 top-level tests. The earlier maintenance figures below precede the page and shortcut work.

### Decision on clipped reads

**Keep the current text format for now.** The alternative, a prototype since deleted (`9fbbf9d`), puts the same line count and long-output ranges as `listen` above every text read. It changes 23 text fixtures, leaves JSON alone and passed uncached `make check` in 49.2 s. No driver instructions changed.

Of 171 calls classified as reads, 43 included a head filter and 48 a tail filter as their first recognized filter. In the narrower sample of simple single reads with a numeric limit, optional column cut and a complete indexed result, three of 15 head outputs filled the limit without a view. None of 21 tails filled it. The next matched call after each of those three heads sent a step to **a different session**. That is weak evidence for changing the first line every caller sees.

With a question at the end of a 44-line result, `drive read a00001 | head -8` showed neither question nor view on either build. The prototype warned that 44 lines followed. For 1,504 lines it named ranges 2–1044 and 1045–1505. It does not recover text already discarded by a pipe. Reconsider if a clipped read leads to a missed question or a repeat read of the same turn. Compare whether drivers read the saved ranges and answer the question. If such cases stay scarce, keep the existing output.

### For the next pass

**Use sample.** Read-only snapshot of 19,069 events from 32 Mini 2 batches, plus Obelisk from December 1 through December 18 at 10:25 UTC. Matched driver conversations registered in logs over 100 events. Counted the first recognizable drive command per shell tool call, including after a directory change and with a leading batch selector. This yields 3,270 calls across 12 drivers, including 1,021 listens (717 implicit batch), 705 records, 487 sends and 262 status calls. The next matched call in the same session after a listen was a record 355 times, a send 184 times and status 110 times. Shell wrappers, compounds and background starts limit inference about outcomes. Mini answered the initial sweep. Mac was unreachable. Mini 2 reported 1,365 Claude root warnings, so the sample is incomplete. No project names, private messages or session IDs are needed to repeat the measurement.

**Performance.** Go 1.27.4, darwin/arm64. Alternate fresh processes in both orders on the same private copy of a 2,139-event log with a registered test driver and one pending timer. Reset before every run. Twenty measured calls per build after warmup, median and min–max in milliseconds. This times command startup and timer delivery without a live Rex or remote progress lookup.

| Command | c9bc279 | 08537d5 |
| --- | ---: | ---: |
| `drive --help` | 8.02 (7.46–8.77) | 8.24 (7.53–8.86) |
| `drive listen` | 19.00 (17.93–43.93) | 18.52 (17.94–63.07) |
| `drive --batch b1 listen` | 18.65 (17.65–19.89) | 17.81 (16.91–21.39) |

The ranges overlap. No startup optimization or persistent cache justified. The listener reuses its event snapshot for rendering and stops looking back for wakes at the last take.

**Checks and test audit.** `GOFLAGS=-count=1 make check` passed in 52.9 s on main, including vet, empty fix diff, race tests and formatting. Top-level tests from `go test -list '^Test' ./...` went from 438 to 443. Production +231/−166 lines, tests +180/−42. Focused audit of listener, park, wake and delivery risks. Ten hand mutations in a scratch clone, zero survivors.

| Deliberate break | Guard that failed |
| --- | --- |
| Borrow the old park deadline | `TestAReplacementParkNeedsItsOwnEnd` |
| Suppress a fast restart across a post | `TestAListenerStartedWithNothingWaitingIsHeard` |
| Credit a preceding read at equal time | `TestAReadBeforeThePostCannotAnswerItAtTheSameInstant` |
| Skip the ownership check at take | `TestAHandoffWhileReadingLeavesTheWakeForTheNewListener` |
| Ignore arrivals during a read | `TestAWakeLeftWhileAListenerReadsIsTakenWithTheRest` |
| Reuse the previous driver's listener name | `TestAReplacementDriverCanListenBeforeTheOldListenerExits` |
| Accept the prefix alone | `TestARingWhoseEnterWasLostIsPressedAgain` |
| Skip pre-Enter validation or ignore a new listener, separately | `TestTheWatchdogRingsADriverWhoseWakesWaitWithNoListener` |
| Count taking a wake as answering it | `TestASessionDriversWakeWaitsForItsListenerWhichTakingDoesNotHear` |

Kept the arrival-during-read and take-without-hearing guards. Repaired the restart test that slept past the entire fault window and the draft test that discarded Enter. Kept the garbled ring regression by introducing the loss after the last look. No whole tests deleted. `deadcode` went from 95 to 93, with `-test` from one to zero. Removed the orphaned notice-era terminal double, the test-only Claude input wrapper and the unused event classification that disagreed with metrics. Kept 92 testkit functions and the custody enumeration used by two packages to catch a missing state. The documentation pass corrected the metrics reader and back-off description in `docs/batches.md`.

**Other choices.** Of 154 status calls containing a sed pipe, 132 came from one driver. Keep compact blocks. Of 19 results mentioning a stale view, 14 reported a new prompt and five more writing. None of the eight immediately following send calls named the stale label. Keep the view check and avoid automatic retries. `go list -m -u all` showed Kong 1.17.0 and repr 0.5.4. The Kong changes inspected did not address a demonstrated drive failure and repr is outside the command's dependency graph. No module changes. No vulnerability scan, live batch actions, install or review in this pass.
