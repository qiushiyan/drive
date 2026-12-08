package harness

import (
	"testing"

	"github.com/qiushiyan/drive/internal/config"
)

func TestNormalizeAndLookup(t *testing.T) {
	cases := map[string]string{
		"":            Claude,
		"claude":      Claude,
		"x":           Claude,
		"agy":         Agy,
		"neon":        Agy,
		"antigravity": Agy,
		" NEON ":      Agy,
	}
	for in, want := range cases {
		got, err := Normalize(in)
		if err != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := Normalize("codex"); err == nil {
		t.Error("expected unknown harness error")
	}

	if s, ok := ByApp("antigravity"); !ok || s.Name != Agy || s.PromptGlyph != ">" || s.SupportsQueue {
		t.Errorf("ByApp(antigravity) = %+v, %v", s, ok)
	}
	if s, ok := ByApp("claude"); !ok || s.Name != Claude || s.PromptGlyph != "❯" || !s.SupportsQueue {
		t.Errorf("ByApp(claude) = %+v, %v", s, ok)
	}
	if _, ok := ByApp("vim"); ok {
		t.Error("ByApp(vim) should not match")
	}
}

func TestCallerFromEnv(t *testing.T) {
	claude := map[string]string{"CLAUDE_CODE_SESSION_ID": "s-1", "REX_BLOCK": "b-1", "CLAUDE_CONFIG_DIR": "/c"}
	sid, blk, cfg, kind := Caller(func(k string) string { return claude[k] })
	if sid != "s-1" || blk != "b-1" || cfg != "/c" || kind != Claude {
		t.Fatalf("claude caller: %q %q %q %q", sid, blk, cfg, kind)
	}
	agy := map[string]string{"ANTIGRAVITY_CONVERSATION_ID": "conv-1", "REX_BLOCK": "b-2", "ANTIGRAVITY_APP_DATA_DIR": "/a"}
	sid, blk, cfg, kind = Caller(func(k string) string { return agy[k] })
	if sid != "conv-1" || blk != "b-2" || cfg != "/a" || kind != Agy {
		t.Fatalf("agy caller: %q %q %q %q", sid, blk, cfg, kind)
	}
}

func TestLaunchLine(t *testing.T) {
	cfg := config.Config{Launcher: "x", AgyLauncher: "neon", PrimaryName: "main"}
	if got := LaunchLine(cfg, LaunchOptions{Harness: Claude, Account: "work", Model: "fable", Effort: "xhigh"}); got != "x-work --model fable --effort xhigh" {
		t.Errorf("claude launch: %q", got)
	}
	if got := LaunchLine(cfg, LaunchOptions{Harness: Claude, Account: "primary"}); got != "x-main" {
		t.Errorf("claude primary launch: %q", got)
	}
	if got := LaunchLine(cfg, LaunchOptions{Harness: Agy, Effort: "high", Resume: "abc"}); got != "neon --effort high --resume abc" {
		t.Errorf("agy launch: %q", got)
	}
	// Passing --model neon alongside neon launcher is redundant and skipped.
	if got := LaunchLine(cfg, LaunchOptions{Harness: Agy, Model: "neon"}); got != "neon" {
		t.Errorf("agy redundant model: %q", got)
	}
}
