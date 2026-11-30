package tmux_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/tmux-remux/pkg/tmux"
)

func TestRunReturnsStdoutTrimmed(t *testing.T) {
	c := tmux.NewClient("echo")
	out, err := c.Run(context.Background(), []string{"hello"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimRight(out, "\n"); got != "hello" {
		t.Errorf("Run = %q, want \"hello\"", got)
	}
}

func TestRunReturnsErrorOnNonZero(t *testing.T) {
	c := tmux.NewClient("false")
	_, err := c.Run(context.Background(), nil)
	if err == nil {
		t.Error("expected error for non-zero exit")
	}
}

// TestRunMapsNoServerStderrToSentinel uses a tiny fake tmux script that
// writes a "no server running" message and exits non-zero, the way real tmux
// behaves when its socket file is gone. Run must surface ErrNoServer so
// callers can branch on errors.Is without parsing stderr themselves.
func TestRunMapsNoServerStderrToSentinel(t *testing.T) {
	fake := writeFakeTmux(t, `>&2 echo "no server running on /tmp/tmux-1000/default"; exit 1`)
	c := tmux.NewClient(fake)
	_, err := c.Run(context.Background(), []string{"list-sessions"})
	if !errors.Is(err, tmux.ErrNoServer) {
		t.Errorf("got %v, want ErrNoServer", err)
	}
}

// TestRunMapsErrorConnectingToSentinel covers the second phrasing tmux emits
// when the socket file does not exist at all (vs. exists-but-dead-server).
func TestRunMapsErrorConnectingToSentinel(t *testing.T) {
	fake := writeFakeTmux(t, `>&2 echo "error connecting to /tmp/tmux-1000/default (No such file or directory)"; exit 1`)
	c := tmux.NewClient(fake)
	_, err := c.Run(context.Background(), []string{"list-sessions"})
	if !errors.Is(err, tmux.ErrNoServer) {
		t.Errorf("got %v, want ErrNoServer", err)
	}
}

// TestRunPropagatesOtherStderr ensures real tmux errors (bad flag, unknown
// command, etc.) are NOT swallowed as ErrNoServer.
func TestRunPropagatesOtherStderr(t *testing.T) {
	fake := writeFakeTmux(t, `>&2 echo "unknown command: bogus"; exit 1`)
	c := tmux.NewClient(fake)
	_, err := c.Run(context.Background(), []string{"bogus"})
	if err == nil {
		t.Fatal("expected error")
	}
	if errors.Is(err, tmux.ErrNoServer) {
		t.Errorf("got ErrNoServer, want generic error (stderr was %q)", err)
	}
	if !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("error %v does not include stderr", err)
	}
}

// TestRunSynthesizesTmuxEnvWhenUnset verifies that when the parent has no
// TMUX env, Run sets one before exec. This is what prevents tmux 3.x from
// rewriting the \x1f field separator to "_" in -F output (see client.go
// comment on Run).
func TestRunSynthesizesTmuxEnvWhenUnset(t *testing.T) {
	parentTmux, hadParentTmux := os.LookupEnv("TMUX")
	t.Cleanup(func() {
		if hadParentTmux {
			_ = os.Setenv("TMUX", parentTmux)
		} else {
			_ = os.Unsetenv("TMUX")
		}
	})
	if err := os.Unsetenv("TMUX"); err != nil {
		t.Fatal(err)
	}

	fake := writeFakeTmux(t, `printf 'TMUX=%s\n' "$TMUX"`)
	c := tmux.NewClient(fake)
	out, err := c.Run(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(out)
	if !strings.HasPrefix(got, "TMUX=") || got == "TMUX=" {
		t.Fatalf("expected non-empty TMUX in subprocess env, got %q", got)
	}
	wantSuffix := fmt.Sprintf("/tmux-%d/default,0,0", os.Getuid())
	if !strings.HasSuffix(got, wantSuffix) {
		t.Errorf("got %q, want suffix %q", got, wantSuffix)
	}
}

// TestRunPreservesParentTmuxEnv confirms we don't clobber TMUX when the
// caller already sits inside a tmux client (hooks, keybindings).
func TestRunPreservesParentTmuxEnv(t *testing.T) {
	const sentinel = "/some/socket,1,2"
	t.Setenv("TMUX", sentinel)

	fake := writeFakeTmux(t, `printf '%s' "$TMUX"`)
	c := tmux.NewClient(fake)
	out, err := c.Run(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if out != sentinel {
		t.Errorf("TMUX = %q, want %q (Run must not overwrite an existing value)", out, sentinel)
	}
}

// TestServerStartTimeParsesSecondsToMillis verifies #{start_time} (epoch
// seconds) is converted to the millisecond scale used by events.ts.
func TestServerStartTimeParsesSecondsToMillis(t *testing.T) {
	fake := writeFakeTmux(t, `echo 1780811351`)
	c := tmux.NewClient(fake)
	got, err := c.ServerStartTime(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != 1780811351000 {
		t.Errorf("ServerStartTime = %d, want 1780811351000", got)
	}
}

// A session's @bridge_host is read session-scoped with show-options, so a
// placed mirror window (og-remote-open --into, #985) can never leak its
// window-scoped host as the session's and misread a shared session as a
// dedicated mirror.
func TestListSessionsReadsBridgeHostSessionScoped(t *testing.T) {
	fake := writeFakeTmux(t, `
case "$1" in
  list-sessions) printf 'shared\037123\nhalo-remote\037456\n' ;;
  show-options)
    case "$*" in
      *halo-remote*) printf 'halo\n' ;;
    esac ;;
esac
exit 0`)
	c := tmux.NewClient(fake)
	got, err := c.ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d sessions, want 2", len(got))
	}
	if got[0].Name != "shared" || got[0].LastAttached != 123 || got[0].BridgeHost != "" {
		t.Errorf("got[0] = %+v, want shared/123/no host", got[0])
	}
	if got[1].Name != "halo-remote" || got[1].LastAttached != 456 || got[1].BridgeHost != "halo" {
		t.Errorf("got[1] = %+v, want halo-remote/456/halo", got[1])
	}
}

// Window-scoped bridge markers are captured via show-options and kept out of
// Decoration, so restore never re-applies them as window options.
func TestListWindowsCapturesBridgeOptionsAndStripsDecoration(t *testing.T) {
	fake := writeFakeTmux(t, `
case "$1" in
  list-windows) printf 'shared\0371\037mirror\037L\037@1\0370\n' ;;
  show-options) printf '@crew_name atlas\n@bridge_host halo\n@bridge_session work\n@bridge_placed 1\n' ;;
esac
exit 0`)
	c := tmux.NewClient(fake, "@crew_name")
	got, err := c.ListWindows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d windows, want 1", len(got))
	}
	w := got[0]
	if w.BridgeHost != "halo" || w.BridgeSession != "work" || !w.BridgePlaced {
		t.Errorf("bridge fields = (%q,%q,%v), want (halo,work,true)", w.BridgeHost, w.BridgeSession, w.BridgePlaced)
	}
	if len(w.Decoration) != 1 || w.Decoration["@crew_name"] != "atlas" {
		t.Errorf("Decoration = %v, want only @crew_name (bridge keys stripped)", w.Decoration)
	}
}

func TestWindowFormatHasNoDecorationFields(t *testing.T) {
	c := tmux.NewClient("tmux", "@crew_name", "@crew_color")
	if strings.Contains(c.WindowFormat(), "#{@") {
		t.Errorf("decoration is captured via show-options now, format must not embed it: %q", c.WindowFormat())
	}
}

// TestCaptureDecorationRoundTripsRawValues asserts the byte-exact acceptance
// criteria against a single multi-line `show-options` response: a value
// containing spaces, #[...] style sequences, or commas round-trips verbatim
// once quoting is stripped, and only allow-listed names survive the filter.
func TestCaptureDecorationRoundTripsRawValues(t *testing.T) {
	fake := writeFakeTmux(t, fmt.Sprintf(`printf '%%s\n%%s\n%%s\n' %s %s %s`,
		shellQuote(`@crew_name atlas`),
		shellQuote(`pane-border-format "`+" #[bold]#{@crew_name}#[nobold] "+`"`),
		shellQuote(`pane-border-style "bg=#{@thm_bg},fg=colour99,bold"`),
	))
	c := tmux.NewClient(fake)
	got, err := c.CaptureDecoration(context.Background(), "@4", []string{"@crew_name", "pane-border-format", "pane-border-style"}, false)
	if err != nil {
		t.Fatalf("CaptureDecoration: %v", err)
	}
	want := map[string]string{
		"@crew_name":         "atlas",
		"pane-border-format": " #[bold]#{@crew_name}#[nobold] ",
		"pane-border-style":  "bg=#{@thm_bg},fg=colour99,bold",
	}
	if len(got) != len(want) {
		t.Fatalf("CaptureDecoration = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("CaptureDecoration[%q] = %q, want %q", k, got[k], v)
		}
	}
}

// shellQuote wraps s in single quotes for embedding in a fake tmux script's
// printf argument, escaping any single quotes in s itself.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func TestCaptureDecorationUnsetReturnsNil(t *testing.T) {
	fake := writeFakeTmux(t, `true`) // empty stdout, exit 0 (as tmux does when nothing is locally set)
	c := tmux.NewClient(fake)
	got, err := c.CaptureDecoration(context.Background(), "@4", []string{"@crew_name"}, false)
	if err != nil {
		t.Fatalf("CaptureDecoration: %v", err)
	}
	if got != nil {
		t.Errorf("CaptureDecoration = %v, want nil", got)
	}
}

func TestCaptureDecorationNonServerFailureIsNotFatal(t *testing.T) {
	// A closed-mid-save window/pane fails the tmux invocation without a "no
	// server" stderr message; this must not propagate as an error.
	fake := writeFakeTmux(t, `>&2 echo "can't find window"; exit 1`)
	c := tmux.NewClient(fake)
	got, err := c.CaptureDecoration(context.Background(), "@4", []string{"@crew_name"}, false)
	if err != nil {
		t.Fatalf("CaptureDecoration: unexpected error %v", err)
	}
	if got != nil {
		t.Errorf("CaptureDecoration = %v, want nil", got)
	}
}

func TestCaptureDecorationNoServerPropagates(t *testing.T) {
	fake := writeFakeTmux(t, `>&2 echo "no server running on /tmp/tmux-1000/default"; exit 1`)
	c := tmux.NewClient(fake)
	_, err := c.CaptureDecoration(context.Background(), "@4", []string{"@crew_name"}, false)
	if !errors.Is(err, tmux.ErrNoServer) {
		t.Errorf("CaptureDecoration err = %v, want ErrNoServer", err)
	}
}

func TestCaptureDecorationEmptyNamesShortCircuits(t *testing.T) {
	// No tmux invocation should happen at all: a binary that always fails
	// proves CaptureDecoration never runs it.
	fake := writeFakeTmux(t, `exit 1`)
	c := tmux.NewClient(fake)
	got, err := c.CaptureDecoration(context.Background(), "@4", nil, false)
	if err != nil {
		t.Fatalf("CaptureDecoration: %v", err)
	}
	if got != nil {
		t.Errorf("CaptureDecoration = %v, want nil", got)
	}
}

// TestCaptureDecorationFiltersUnlistedNames ensures options set locally but
// not in the allow-list (e.g. an unrelated @remux_* option) are dropped by
// the Go-side filter rather than leaking into Decoration.
func TestCaptureDecorationFiltersUnlistedNames(t *testing.T) {
	fake := writeFakeTmux(t, `printf '@crew_name atlas\n@unrelated_option value\n'`)
	c := tmux.NewClient(fake)
	got, err := c.CaptureDecoration(context.Background(), "@4", []string{"@crew_name"}, false)
	if err != nil {
		t.Fatalf("CaptureDecoration: %v", err)
	}
	want := map[string]string{"@crew_name": "atlas"}
	if len(got) != len(want) || got["@crew_name"] != want["@crew_name"] {
		t.Errorf("CaptureDecoration = %v, want %v", got, want)
	}
}

func TestServerStartTimeRejectsGarbage(t *testing.T) {
	fake := writeFakeTmux(t, `echo not-a-number`)
	c := tmux.NewClient(fake)
	if _, err := c.ServerStartTime(context.Background()); err == nil {
		t.Error("expected parse error for non-numeric start_time")
	}
}

func TestPaneProcessSplitsPidAndDefaultShell(t *testing.T) {
	tests := []struct {
		name, output, wantShell string
	}{
		{"with shell", "4242 /run/current-system/sw/bin/fish", "/run/current-system/sw/bin/fish"},
		{"empty shell", "4242 ", ""},
		{"no separator", "4242", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := writeFakeTmux(t, fmt.Sprintf(`echo '%s'`, tt.output))
			c := tmux.NewClient(fake)
			pid, shell, err := c.PaneProcess(context.Background(), "%3")
			if err != nil {
				t.Fatal(err)
			}
			if pid != 4242 || shell != tt.wantShell {
				t.Errorf("PaneProcess = (%d, %q), want (4242, %q)", pid, shell, tt.wantShell)
			}
		})
	}
}

func TestPaneProcessRejectsGarbagePid(t *testing.T) {
	fake := writeFakeTmux(t, `echo 'not-a-pid /bin/sh'`)
	c := tmux.NewClient(fake)
	if _, _, err := c.PaneProcess(context.Background(), "%3"); err == nil {
		t.Error("expected parse error for non-numeric pane_pid")
	}
}

func TestSetPaneOptionIssuesQuietPaneScopedArgs(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	fake := writeFakeTmux(t, fmt.Sprintf(`printf '%%s\n' "$@" > %s`, argsFile))
	c := tmux.NewClient(fake)

	if err := c.SetPaneOption(context.Background(), "%3", "@remux_relaunch", "claude --resume abc-123"); err != nil {
		t.Fatalf("SetPaneOption: %v", err)
	}

	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "set-option\n-pq\n-t\n%3\n@remux_relaunch\nclaude --resume abc-123\n"
	if string(got) != want {
		t.Errorf("tmux args =\n%q\nwant\n%q", got, want)
	}
}

func TestPaneOptionIssuesQuietPaneScopedArgs(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	fake := writeFakeTmux(t, fmt.Sprintf(`printf '%%s\n' "$@" > %s; echo " 1 "`, argsFile))
	c := tmux.NewClient(fake)

	got, err := c.PaneOption(context.Background(), "%3", "@remux_relaunch_pinned")
	if err != nil {
		t.Fatalf("PaneOption: %v", err)
	}
	if got != "1" {
		t.Errorf("value = %q, want %q", got, "1")
	}

	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "show-options\n-pqv\n-t\n%3\n@remux_relaunch_pinned\n"
	if string(args) != want {
		t.Errorf("tmux args =\n%q\nwant\n%q", args, want)
	}
}

func TestGlobalOptionIssuesQuietGlobalArgs(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	fake := writeFakeTmux(t, fmt.Sprintf(`printf '%%s\n' "$@" > %s; echo " 1780811351000 "`, argsFile))
	c := tmux.NewClient(fake)

	got, err := c.GlobalOption(context.Background(), "@remux_auto_restored")
	if err != nil {
		t.Fatalf("GlobalOption: %v", err)
	}
	if got != "1780811351000" {
		t.Errorf("value = %q, want %q", got, "1780811351000")
	}

	args, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "show-options\n-gqv\n@remux_auto_restored\n"
	if string(args) != want {
		t.Errorf("tmux args =\n%q\nwant\n%q", args, want)
	}
}

func TestSetGlobalOptionIssuesQuietGlobalArgs(t *testing.T) {
	argsFile := filepath.Join(t.TempDir(), "args")
	fake := writeFakeTmux(t, fmt.Sprintf(`printf '%%s\n' "$@" > %s`, argsFile))
	c := tmux.NewClient(fake)

	if err := c.SetGlobalOption(context.Background(), "@remux_auto_restored", "1780811351000"); err != nil {
		t.Fatalf("SetGlobalOption: %v", err)
	}

	got, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	want := "set-option\n-gq\n@remux_auto_restored\n1780811351000\n"
	if string(got) != want {
		t.Errorf("tmux args =\n%q\nwant\n%q", got, want)
	}
}

// writeFakeTmux drops a tiny shell script in t.TempDir whose body is `body`
// and returns its path so tests can use it as the Client binary.
//
// The shebang is /bin/sh, not /usr/bin/env: the nix build sandbox has no
// /usr/bin/env, so that form cannot exec there. Keep bodies POSIX.
func writeFakeTmux(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-tmux")
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSocketPath(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		want string
	}{
		{
			name: "TMUX set wins over everything",
			env:  []string{"TMUX_TMPDIR=/ignored", "TMUX=/run/user/1000/tmux-1000/default,660951,87"},
			want: "/run/user/1000/tmux-1000/default",
		},
		{
			name: "TMUX without the pid,session suffix",
			env:  []string{"TMUX=/run/user/1000/tmux-1000/norgb"},
			want: "/run/user/1000/tmux-1000/norgb",
		},
		{
			name: "TMUX unset falls back to TMUX_TMPDIR",
			env:  []string{"TMUX_TMPDIR=/run/user/1000"},
			want: fmt.Sprintf("/run/user/1000/tmux-%d/default", os.Getuid()),
		},
		{
			name: "neither set falls back to /tmp",
			env:  []string{"HOME=/home/x"},
			want: fmt.Sprintf("/tmp/tmux-%d/default", os.Getuid()),
		},
		{
			name: "empty TMUX is treated as unset",
			env:  []string{"TMUX=", "TMUX_TMPDIR=/run/user/1000"},
			want: fmt.Sprintf("/run/user/1000/tmux-%d/default", os.Getuid()),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tmux.SocketPath(tt.env); got != tt.want {
				t.Errorf("SocketPath() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRunGlobalFlagsPrecedeSubcommand(t *testing.T) {
	c := tmux.NewClient("echo").SetUTF8(true).SetSocket("/tmp/s")
	out, err := c.Run(context.Background(), []string{"list-sessions"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out); got != "-u -S /tmp/s list-sessions" {
		t.Errorf("args = %q", got)
	}
	out, _ = tmux.NewClient("echo").Run(context.Background(), []string{"x"})
	if strings.TrimSpace(out) != "x" {
		t.Errorf("default Run must add no args, got %q", out)
	}
}

func TestSetTimeoutCancels(t *testing.T) {
	fake := writeFakeTmux(t, "exec sleep 5")
	c := tmux.NewClient(fake).SetTimeout(100 * time.Millisecond)
	start := time.Now()
	if _, err := c.Run(context.Background(), []string{"x"}); err == nil {
		t.Fatal("expected timeout error")
	}
	if time.Since(start) > 3*time.Second {
		t.Error("timeout did not cancel")
	}
}

func TestListPanesSingleShotExtras(t *testing.T) {
	const fs = tmux.FieldSep
	fake := writeFakeTmux(t, `case "$*" in *show-options*) echo "unexpected show-options" >&2; exit 1;; esac
printf 's`+fs+`1`+fs+`0`+fs+`/c`+fs+`zsh`+fs+`9`+fs+`7`+fs+`%%1`+fs+fs+`0`+fs+fs+`1`+fs+`t`+fs+`5`+fs+`busy\n'
echo "$*" >"$0.args"`)
	c := tmux.NewClient(fake).SetExtraFormats(nil, nil, []string{"@claude_status"})
	rows, err := c.ListPanes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Extra["@claude_status"] != "busy" || rows[0].ServerPID != 5 {
		t.Errorf("rows = %+v", rows)
	}
	args, _ := os.ReadFile(fake + ".args")
	if !strings.Contains(string(args), "#{@claude_status}") {
		t.Errorf("format lacks extra: %s", args)
	}
}
