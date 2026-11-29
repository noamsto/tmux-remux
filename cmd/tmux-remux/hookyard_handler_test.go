package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/noamsto/tmux-remux/internal/snapshot"
)

func runHookyard(t *testing.T, f *fakeSetter, stdin string, owner func(int, string) (int, int64)) {
	t.Helper()
	if err := runHookyardHandler(context.Background(), f, strings.NewReader(stdin), "%3", owner); err != nil {
		t.Fatalf("runHookyardHandler: %v", err)
	}
}

func TestHookyardHandlerStampsPerEngine(t *testing.T) {
	tests := []struct {
		name, stdin, want string
	}{
		{"codex", `{"engine":"codex","session_id":"abc"}`, "codex resume abc"},
		{"claude-code", `{"engine":"claude-code","session_id":"abc"}`, "claude --resume abc"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeSetter{}
			runHookyard(t, f, tc.stdin, nil)
			assertCalls(t, f.calls,
				setCall{"%3", relaunchOwnerOption, ""},
				setCall{"%3", relaunchOption, tc.want})
		})
	}
}

func TestHookyardHandlerIgnoresUnusableInput(t *testing.T) {
	for _, stdin := range []string{
		`{"engine":"cursor","session_id":"abc"}`,
		`{"session_id":"abc"}`,
		`not json`,
		``,
		`{"engine":"codex"}`,
	} {
		f := &fakeSetter{}
		runHookyard(t, f, stdin, nil)
		if len(f.calls) != 0 {
			t.Errorf("stdin %q: calls = %+v, want none", stdin, f.calls)
		}
	}
}

func TestHookyardHandlerBindsOwner(t *testing.T) {
	f := &fakeSetter{panePID: 77}
	runHookyard(t, f, `{"engine":"codex","session_id":"abc"}`, func(int, string) (int, int64) { return 123, 456 })
	if len(f.calls) != 2 || f.calls[0].name != relaunchOwnerOption || f.calls[0].value == "" {
		t.Fatalf("owner not stamped: %+v", f.calls)
	}
	want := snapshot.FormatRelaunchOwner(123, 456, "codex resume abc")
	if f.calls[0].value != want {
		t.Errorf("owner = %q, want %q", f.calls[0].value, want)
	}
}

func TestRejectTerminalStdin(t *testing.T) {
	tty, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tty.Close() }()
	if err := rejectTerminalStdin(tty); err == nil {
		t.Error("char device stdin: want error")
	}

	file := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if err := rejectTerminalStdin(r); err != nil {
		t.Errorf("regular file stdin: %v", err)
	}
}
