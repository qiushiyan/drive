package session

import (
	"os"
	"strings"
	"testing"
	"time"
)

// A registration as Claude Code 2.1.308 writes it (ids and paths invented).
const registration = `{"pid":94469,"sessionId":"e484432e-0000-4000-8000-000000000001","cwd":"/Users/example/dev/drive","startedAt":1792682702245,"procStart":"Thu Oct 22 15:25:01 2026","version":"2.1.308","kind":"interactive","entrypoint":"cli","status":"waiting","waitingFor":"permission prompt","updatedAt":1792685100347,"statusUpdatedAt":1792685100347}`

func TestARegistrationSaysWhatTheSessionDoes(t *testing.T) {
	reg, err := ParseRegistration([]byte(registration))
	if err != nil {
		t.Fatal(err)
	}
	if reg.ID != "e484432e-0000-4000-8000-000000000001" || reg.Status != "waiting" || reg.WaitingFor != "permission prompt" ||
		!reg.StatusAt.Equal(time.UnixMilli(1792685100347)) {
		t.Fatalf("%+v", reg)
	}
	// Bytes that are not UTF-8 in a field cost no other.
	cut := strings.Replace(registration, "permission prompt", "permission \xe2", 1)
	if got, err := ParseRegistration([]byte(cut)); err != nil || got.ID != reg.ID || got.Status != "waiting" {
		t.Fatalf("%+v %v", got, err)
	}
}

// Claude Code records procStart as ps prints lstart in UTC; Started reads
// the same, so a live process matches its own registration and a reused pid
// does not.
func TestAProcessIsKnownByItsStart(t *testing.T) {
	started := Machine{}.Started(os.Getpid())
	if _, err := time.ParseInLocation(lstart, started, time.UTC); err != nil {
		t.Fatalf("ps lstart %q does not read as a start: %v", started, err)
	}
	if !sameStart(started, started) || !sameStart("Thu Oct  2 15:25:01 2026", "Thu Oct 2 15:25:01 2026") {
		t.Fatal("one process's start must match itself")
	}
	if sameStart("Thu Oct 22 15:25:01 2026", "Thu Oct 22 15:25:09 2026") {
		t.Fatal("another start is another process")
	}
	if !sameStart("1792682702245", "Thu Oct 22 15:25:09 2026") || !sameStart("", started) {
		t.Fatal("a start in a form drive cannot read is not taken for another process")
	}
}

// The job a Claude Code Bash shell runs, out of the setup Claude Code wraps it in (2.1.308).
func TestAJobIsWhatItsShellEvals(t *testing.T) {
	line := `/bin/zsh -c source /Users/example/.claude/shell-snapshots/snapshot-zsh-1.sh 2>/dev/null || true && setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL 2>/dev/null || true && eval 'find ~ -name twin.toml; echo '\''done'\''' < /dev/null && pwd -P >| /tmp/claude-1-cwd`
	if got := JobCommand(line); got != `find ~ -name twin.toml; echo 'done'` {
		t.Fatalf("%q", got)
	}
}

// 2.1.316 sets variables ahead of the eval, ends it with no stdin redirect,
// quotes a quote as '"'"', and ps prints each newline as \012 (paths
// invented).
func TestAJobIsWhatItsShellEvalsHoweverItIsQuoted(t *testing.T) {
	line := `/bin/zsh -c source /Users/example/.claude/shell-snapshots/snapshot-zsh-1.sh 2>/dev/null || true && unset CODEX_THREAD_ID\012export AGENT=example\012: && setopt NO_EXTENDED_GLOB NO_BARE_GLOB_QUAL 2>/dev/null || true && { \builtin unalias -- 'which'; } >/dev/null 2>&1 || true && eval 'cd /work; cat > a.sql <<'"'"'SQL'"'"'\012SELECT 1\012SQL\012psql -f a.sql | head -3' && pwd -P >| /tmp/claude-1-cwd`
	if got := JobCommand(line); got != "cd /work; cat > a.sql <<'SQL'\nSELECT 1\nSQL\npsql -f a.sql | head -3" {
		t.Fatalf("%q", got)
	}
	if got := JobCommand("/usr/bin/node server.js"); got != "/usr/bin/node server.js" {
		t.Fatalf("a line that evals nothing is the job itself: %q", got)
	}
}
