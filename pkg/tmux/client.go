// Package tmux wraps shelling out to the tmux CLI.
package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ErrNoServer is returned by Run (and surfaced via ListSessions/Windows/Panes
// as a nil result with no error) when tmux reports that no server is running
// on the target socket. Two phrasings exist in tmux 3.x:
//
//   - "no server running on /path"        socket file exists but no server
//   - "error connecting to /path (...)"  socket file does not exist
//
// Callers that want to handle "no server" as an error rather than empty state
// can match with errors.Is.
var ErrNoServer = errors.New("tmux: no server running")

// Client invokes a tmux-compatible binary. Defaults to the "tmux" command
// when binary is empty.
type Client struct {
	binary             string
	decorationOpts     []string
	paneDecorationOpts []string
	timeout            time.Duration
	utf8               bool
	socket             string
	extraSessions      []string
	extraWindows       []string
	extraPanes         []string
}

// NewClient returns a Client that invokes binary; if empty, "tmux" is used.
// decorationOpts is the allow-list of window options captured into
// WindowRow.Decoration via CaptureDecoration (names are typically
// @-prefixed user options, e.g. "@crew_color", but may be any tmux option).
func NewClient(binary string, decorationOpts ...string) *Client {
	if binary == "" {
		binary = "tmux"
	}
	return &Client{binary: binary, decorationOpts: decorationOpts}
}

// SetPaneDecorationOptions sets the allow-list of pane options captured into
// PaneRow.Decoration via CaptureDecoration. Chainable.
func (c *Client) SetPaneDecorationOptions(names []string) *Client {
	c.paneDecorationOpts = names
	return c
}

// SetTimeout bounds every tmux invocation made by Run; zero (the default)
// leaves only the caller's context in force. Chainable.
func (c *Client) SetTimeout(d time.Duration) *Client {
	c.timeout = d
	return c
}

// SetUTF8 makes Run pass -u, forcing tmux to treat its output as UTF-8:
// outside a UTF-8 locale tmux rewrites control characters in -F output to
// "_", corrupting FieldSep. Off by default. Chainable.
func (c *Client) SetUTF8(on bool) *Client {
	c.utf8 = on
	return c
}

// SetSocket makes Run pass -S path, targeting an explicit tmux socket; empty
// (the default) uses tmux's own resolution. Chainable.
func (c *Client) SetSocket(path string) *Client {
	c.socket = path
	return c
}

// SetExtraFormats sets extra option or format names (e.g. "@claude_status",
// "@crew_role") read in the single list-sessions / list-windows / list-panes
// call and returned in each row's Extra map, instead of one show-options exec
// per target. Names are tmux format variables or @-prefixed user options.
// Values must not contain FieldSep or newlines. A session extra resolves
// through the session's current window (see ListSessions' note on
// @bridge_host). Chainable.
func (c *Client) SetExtraFormats(sessions, windows, panes []string) *Client {
	c.extraSessions, c.extraWindows, c.extraPanes = sessions, windows, panes
	return c
}

// formatWithExtras appends #{name} fields for each extra to base.
func formatWithExtras(base string, extras []string) string {
	var b strings.Builder
	b.WriteString(base)
	for _, n := range extras {
		b.WriteString(FieldSep + "#{" + n + "}")
	}
	return b.String()
}

// Run executes the binary with the given args and returns stdout. Non-zero
// exit with a "no server" stderr is mapped to ErrNoServer; other failures are
// wrapped with stderr.
//
// When TMUX is not set in the calling environment, Run synthesizes a TMUX
// value pointing at the default socket. tmux 3.x rewrites control bytes
// (0x01-0x1f) in -F format output to "_" when invoked outside a client,
// which silently corrupts the \x1f field separator used by ParseSessions and
// friends. Setting TMUX to any non-empty value with a real socket path makes
// tmux preserve those bytes. See parse.go FieldSep.
func (c *Client) Run(ctx context.Context, args []string) (string, error) {
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	var global []string
	if c.utf8 {
		global = append(global, "-u")
	}
	if c.socket != "" {
		global = append(global, "-S", c.socket)
	}
	args = append(global, args...)
	cmd := exec.CommandContext(ctx, c.binary, args...) //nolint:gosec // binary and args are trusted callers
	cmd.Env = withSynthesizedTmuxEnv(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String()
		if isNoServerStderr(msg) {
			return "", ErrNoServer
		}
		return "", fmt.Errorf("%s %v: %w (stderr: %s)", c.binary, args, err, msg)
	}
	return stdout.String(), nil
}

func isNoServerStderr(s string) bool {
	return strings.Contains(s, "no server running on ") ||
		strings.Contains(s, "error connecting to ")
}

// SocketPath returns the tmux socket path implied by env: the first
// comma-separated field of TMUX when set — every hook-invoked process has it
// — otherwise tmux's own default-socket rule, $TMUX_TMPDIR/tmux-<uid>/default
// with /tmp as the TMUX_TMPDIR fallback.
func SocketPath(env []string) string {
	tmpdir := ""
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, "TMUX="); ok && v != "" {
			socket, _, _ := strings.Cut(v, ",")
			if socket != "" {
				return socket
			}
		}
		if v, ok := strings.CutPrefix(e, "TMUX_TMPDIR="); ok {
			tmpdir = v
		}
	}
	if tmpdir == "" {
		tmpdir = "/tmp"
	}
	return fmt.Sprintf("%s/tmux-%d/default", tmpdir, os.Getuid())
}

// withSynthesizedTmuxEnv returns env unchanged when TMUX is already set,
// otherwise appends a synthesized TMUX=<socket>,0,0 entry. The pid/session-id
// components are dummies — tmux only checks that TMUX is non-empty and that
// the socket path resolves to a running server.
func withSynthesizedTmuxEnv(env []string) []string {
	for _, e := range env {
		if strings.HasPrefix(e, "TMUX=") {
			return env
		}
	}
	return append(env, fmt.Sprintf("TMUX=%s,0,0", SocketPath(env)))
}

const (
	sessionFormat    = "#{session_name}" + FieldSep + "#{session_last_attached}" + FieldSep + "#{session_created}" + FieldSep + "#{session_windows}" + FieldSep + "#{session_attached}" + FieldSep + "#{session_activity}"
	baseWindowFormat = "#{session_name}" + FieldSep + "#{window_index}" + FieldSep + "#{window_name}" + FieldSep + "#{window_layout}" + FieldSep + "#{window_id}" + FieldSep + "#{E:automatic-rename}" + FieldSep + "#{window_active}" + FieldSep + "#{window_panes}" + FieldSep + "#{window_activity}" + FieldSep + "#{pane_current_path}"
	paneFormat       = "#{session_name}" + FieldSep + "#{window_index}" + FieldSep + "#{pane_index}" + FieldSep + "#{pane_current_path}" + FieldSep + "#{pane_current_command}" + FieldSep + "#{pane_pid}" + FieldSep + "#{pane_last_used}" + FieldSep + "#{pane_id}" + FieldSep + "#{@remux_relaunch}" + FieldSep + "#{pane_floating_flag}" + FieldSep + "#{@remux_relaunch_owner}" + FieldSep + "#{pane_active}" + FieldSep + "#{pane_title}" + FieldSep + "#{pid}"
)

// bridgeWindowOptions are captured by ListWindows in addition to the caller's
// decoration allow-list. A placed bridge-mirror window stamps its identity
// window-scoped (og-remote-open --into, tmux-og #985), and snapshot
// classification reads it per window. show-options -w sees only the
// window-scoped value, so a dedicated mirror's session-scoped @bridge_host
// never leaks onto the session's windows.
var bridgeWindowOptions = []string{"@bridge_host", "@bridge_session", "@bridge_placed"}

// WindowFormat returns the list-windows -F format. Decoration is captured
// separately via CaptureDecoration, not embedded in this format.
func (c *Client) WindowFormat() string {
	return formatWithExtras(baseWindowFormat, c.extraWindows)
}

// ListSessions runs `tmux list-sessions -F …` and parses the result.
// Returns (nil, nil) when no tmux server is running; propagates other errors.
func (c *Client) ListSessions(ctx context.Context) ([]SessionRow, error) {
	out, err := c.Run(ctx, []string{"list-sessions", "-F", formatWithExtras(sessionFormat, c.extraSessions)})
	if errors.Is(err, ErrNoServer) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := ParseSessionsExtra(out, c.extraSessions)
	if err != nil {
		return nil, err
	}
	// The session-scoped @bridge_host is read with show-options, never a -F
	// format: a format evaluated at a session resolves the session's current
	// window first, so a placed mirror window (#985 --into) would leak its
	// window-scoped host as the session's and a shared session would read as a
	// dedicated mirror. show-options without -w never sees a window option.
	for i := range rows {
		host, err := c.sessionBridgeHost(ctx, rows[i].Name)
		if errors.Is(err, ErrNoServer) {
			return nil, nil // server gone mid-read
		}
		if err != nil {
			continue // session closed between the list and this read
		}
		rows[i].BridgeHost = host
	}
	return rows, nil
}

// sessionBridgeHost reads session's own @bridge_host with show-options -q,
// which never resolves through the session's current window. An unset option
// is an empty value, not an error.
func (c *Client) sessionBridgeHost(ctx context.Context, session string) (string, error) {
	out, err := c.Run(ctx, []string{"show-options", "-qv", "-t", session, "@bridge_host"})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// ListWindows runs `tmux list-windows -a -F …` and parses the result, then
// captures each window's decoration via CaptureDecoration keyed by window id.
// Returns (nil, nil) when no tmux server is running; propagates other errors.
func (c *Client) ListWindows(ctx context.Context) ([]WindowRow, error) {
	out, err := c.Run(ctx, []string{"list-windows", "-a", "-F", c.WindowFormat()})
	if errors.Is(err, ErrNoServer) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := ParseWindowsExtra(out, c.extraWindows)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		names := make([]string, 0, len(c.decorationOpts)+len(bridgeWindowOptions))
		names = append(names, c.decorationOpts...)
		names = append(names, bridgeWindowOptions...)
		dec, err := c.CaptureDecoration(ctx, rows[i].ID, names, false)
		if errors.Is(err, ErrNoServer) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		// The bridge markers are identity, not decoration: keep them out of
		// Decoration so restore never re-applies them as window options.
		rows[i].BridgeHost = dec["@bridge_host"]
		rows[i].BridgeSession = dec["@bridge_session"]
		_, rows[i].BridgePlaced = dec["@bridge_placed"]
		for _, name := range bridgeWindowOptions {
			delete(dec, name)
		}
		if len(dec) == 0 {
			dec = nil
		}
		rows[i].Decoration = dec
	}
	return rows, nil
}

// ListPanes runs `tmux list-panes -a -F …` and parses the result, then
// captures each pane's decoration via CaptureDecoration keyed by pane id.
// Returns (nil, nil) when no tmux server is running; propagates other errors.
func (c *Client) ListPanes(ctx context.Context) ([]PaneRow, error) {
	out, err := c.Run(ctx, []string{"list-panes", "-a", "-F", formatWithExtras(paneFormat, c.extraPanes)})
	if errors.Is(err, ErrNoServer) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := ParsePanesExtra(out, c.extraPanes)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		dec, err := c.CaptureDecoration(ctx, rows[i].ID, c.paneDecorationOpts, true)
		if errors.Is(err, ErrNoServer) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		rows[i].Decoration = dec
	}
	return rows, nil
}

// CaptureDecoration captures the locally-set values of names on target (a
// window or pane id) with a single `tmux show-options [-w|-p] -t target`
// call (no option name, no -v), listing every option explicitly set at that
// scope as "name value" lines — show-options -w/-p (no -g) never returns an
// inherited global/theme default. The output is parsed with
// ParseOptionLines and filtered down to names, returning a map keyed by
// option name (nil when none matched, matching WindowRow.Decoration/
// PaneRow.Decoration's nil-when-none-set convention).
//
// Empty names short-circuits to zero tmux invocations. A Run error that is
// ErrNoServer is propagated (the server is genuinely gone); any other Run
// error (e.g. the window/pane closed mid-capture) is treated as "nothing
// captured", err=nil — a closed target must never fail the whole
// ListWindows/ListPanes call.
func (c *Client) CaptureDecoration(ctx context.Context, target string, names []string, pane bool) (map[string]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	scope := "-w"
	if pane {
		scope = "-p"
	}
	out, err := c.Run(ctx, []string{"show-options", scope, "-t", target})
	if errors.Is(err, ErrNoServer) {
		return nil, err
	}
	if err != nil {
		return nil, nil //nolint:nilerr // best-effort read: a missing target has no options
	}
	all := ParseOptionLines(out)
	var dec map[string]string
	for _, name := range names {
		v, ok := all[name]
		if !ok {
			continue
		}
		if dec == nil {
			dec = map[string]string{}
		}
		dec[name] = v
	}
	return dec, nil
}

// CapturePane returns the scrollback contents of a pane as raw bytes.
// target format: <session>:<window_index>.<pane_index>
func (c *Client) CapturePane(ctx context.Context, target string) ([]byte, error) {
	out, err := c.Run(ctx, []string{"capture-pane", "-pJ", "-t", target, "-S", "-"})
	if err != nil {
		return nil, fmt.Errorf("capture-pane %q: %w", target, err)
	}
	return []byte(out), nil
}

// ServerStartTime returns the running server's start time in Unix
// milliseconds, via the server-scoped #{start_time} format (epoch seconds).
// Restore uses it to anchor snapshot selection to "before this server
// existed", so snapshots written by the current server's own save hooks can
// never be selected (the save/restore race at server birth).
func (c *Client) ServerStartTime(ctx context.Context) (int64, error) {
	out, err := c.Run(ctx, []string{"display-message", "-p", "#{start_time}"})
	if err != nil {
		return 0, err
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse start_time %q: %w", strings.TrimSpace(out), err)
	}
	return secs * 1000, nil
}

// PaneProcess returns pane's process id and tmux's default-shell, in one
// display-message round trip.
func (c *Client) PaneProcess(ctx context.Context, pane string) (pid int, defaultShell string, err error) {
	// Space-separated, not FieldSep: tmux 3.4 rewrites \x1f to "_" in output
	// when not run from a client, which is how a hook invokes this.
	out, err := c.Run(ctx, []string{"display-message", "-p", "-t", pane, "#{pane_pid} #{default-shell}"})
	if err != nil {
		return 0, "", err
	}
	out = strings.TrimSpace(out)
	pidStr, defaultShell, _ := strings.Cut(out, " ")
	pid, err = strconv.Atoi(pidStr)
	if err != nil {
		return 0, "", fmt.Errorf("parse pane_pid %q: %w", pidStr, err)
	}
	return pid, defaultShell, nil
}

// PaneOption reads a pane-scoped option with show-options -pqv. An unset
// option is an empty value, not an error.
func (c *Client) PaneOption(ctx context.Context, pane, name string) (string, error) {
	out, err := c.Run(ctx, []string{"show-options", "-pqv", "-t", pane, name})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// SetPaneOption sets a pane-scoped option (tmux set-option -p). The -q flag
// keeps it quiet: a pane that vanished between a hook firing and this call must
// not surface an error to the caller. Pass value="" to unset.
func (c *Client) SetPaneOption(ctx context.Context, pane, name, value string) error {
	_, err := c.Run(ctx, []string{"set-option", "-pq", "-t", pane, name, value})
	return err
}

// GlobalOption reads a global user option with show-options -gqv. An unset
// option is an empty value, not an error.
//
// A global option is server runtime state: `set-option -g` never writes the
// user's config, so a fresh server starts with none of them. That is what makes
// one usable as a "this server already did X" marker.
func (c *Client) GlobalOption(ctx context.Context, name string) (string, error) {
	out, err := c.Run(ctx, []string{"show-options", "-gqv", name})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// SetGlobalOption sets a global user option (tmux set-option -g). The -q flag
// keeps it quiet, matching SetPaneOption.
func (c *Client) SetGlobalOption(ctx context.Context, name, value string) error {
	_, err := c.Run(ctx, []string{"set-option", "-gq", name, value})
	return err
}
