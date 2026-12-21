package rex

import "testing"

// program_status answers as Rex gave them (2026-12-14), messages invented:
// a Claude Code block carries Rex's own "claude-code" record before the
// hook's, and the hook's is the one read; Codex and Antigravity CLI carry
// one each; a program drive does not read is no session.
func TestStatusOfReadsTheRecordOfACLIDriveReads(t *testing.T) {
	cases := []struct {
		name, out  string
		app, state string
		pid        int
	}{
		{"claude", `{"records":[{"state":"working","app":"claude-code","effective_app":"claude-code","msg":"Running go test","updated_at":"2026-12-14T14:04:53.336191Z","owner":{"pid":97287,"name":"2.1.346"}},{"id":"claude","state":"done","app":"claude","effective_app":"claude","title":"main","msg":"ran Bash","updated_at":"2026-12-14T14:04:35.755109Z","owner":{"pid":97287,"name":"2.1.346"}}]}`,
			"claude", "done", 97287},
		{"codex", `{"records":[{"state":"idle","app":"codex","effective_app":"codex","updated_at":"2026-12-14T14:06:38.404712Z","owner":{"pid":18290,"name":"codex"}}]}`,
			"codex", "idle", 18290},
		{"antigravity", `{"records":[{"state":"working","app":"antigravity","effective_app":"antigravity","updated_at":"2026-12-14T10:00:00Z","owner":{"pid":31068}}]}`,
			"antigravity", "working", 31068},
		{"a message cut mid-character", `{"records":[{"id":"claude","state":"done","app":"claude","effective_app":"claude","msg":"ran ` + "\xe2\x80" + `","updated_at":"2026-12-14T14:04:35Z","owner":{"pid":97287}}]}`,
			"claude", "done", 97287},
	}
	for _, c := range cases {
		st, err := StatusOf([]byte(c.out))
		if err != nil || st == nil || st.App != c.app || st.State != c.state || st.PID != c.pid || st.UpdatedAt.IsZero() {
			t.Errorf("%s: %+v, %v", c.name, st, err)
		}
	}
	for _, out := range []string{`{"records":[]}`, `{"records":[{"state":"working","app":"opencode","owner":{"pid":5}}]}`} {
		if st, err := StatusOf([]byte(out)); err != nil || st != nil {
			t.Errorf("%s: %+v, %v, want no session", out, st, err)
		}
	}
}
