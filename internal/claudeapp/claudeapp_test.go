package claudeapp

import (
	"slices"
	"strings"
	"testing"
)

func TestEnable(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"app", "claude", "claude|--remote-control=app"},
		{"app", "/usr/bin/claude|--model|opus|fix it", "/usr/bin/claude|--remote-control=app|--model|opus|fix it"},
		{"app", `C:\npm\Claude.cmd`, `C:\npm\Claude.cmd|--remote-control=app`},
		{"app", "claude|--|-p", "claude|--remote-control=app|--|-p"}, // a prompt, not a flag
		{"my app & %PATH%", "claude", "claude|--remote-control=my-app----PATH"},
		{"/", "claude", "claude|--remote-control=setu"},
		{"app", "claude|--remote-control|mine", "claude|--remote-control|mine"},
		{"app", "claude|--rc=mine", "claude|--rc=mine"},
	} {
		got, err := Enable(strings.Split(tc.in, "|"), tc.name)
		if err != nil || strings.Join(got, "|") != tc.want {
			t.Errorf("Enable(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"bash", "claude-wrapper", "claude|mcp|list", "claude|rc", "claude|-p|hi", "claude|--model|opus|--bg"} {
		if got, err := Enable(strings.Split(in, "|"), "app"); err == nil {
			t.Errorf("Enable(%q) = %q, want an error", in, got)
		}
	}
}

func TestDisable(t *testing.T) {
	for _, in := range []string{"claude", "claude|fix it", "claude|-c|--|--rc"} {
		cmd := strings.Split(in, "|")
		on, err := Enable(cmd, "app")
		if err != nil || !Enabled(on) {
			t.Fatalf("Enable(%q) = %q, %v", in, on, err)
		}
		if off, err := Disable(on); err != nil || !slices.Equal(off, cmd) {
			t.Errorf("Disable(%q) = %q, %v; want %q", on, off, err, cmd)
		}
	}
	if got, err := Disable([]string{"claude", "--remote-control", "fix it"}); err == nil {
		t.Errorf("ambiguous name: got %q, want an error", got)
	}
	if got, err := Disable([]string{"claude", "--remote-control", "-c"}); err != nil || !slices.Equal(got, []string{"claude", "-c"}) {
		t.Errorf("bare flag: got %q, %v", got, err)
	}
}

func TestBlockers(t *testing.T) {
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX",
		"CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "CLAUDE_CODE_DISABLE_FEATURE_FLAGS"} {
		t.Setenv(k, "")
	}
	t.Setenv("ANTHROPIC_BASE_URL", "https://api.anthropic.com/")
	if got := Blockers(); len(got) != 0 {
		t.Errorf("Blockers() = %q, want none", got)
	}
	t.Setenv("ANTHROPIC_API_KEY", "x")
	t.Setenv("ANTHROPIC_BASE_URL", "https://gateway.example.com")
	if got := Blockers(); !slices.Equal(got, []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"}) {
		t.Errorf("Blockers() = %q", got)
	}
}
