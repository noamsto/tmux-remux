package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/noamsto/tmux-remux/pkg/tmux"
)

// hookyardEnginePresets maps a hookyard envelope engine to a relaunchPresets key.
var hookyardEnginePresets = map[string]string{
	"codex":       "codex",
	"claude-code": "claude",
}

// HookyardCmd is the default command: hookyard runs the binary with no argv and
// the normalized event envelope on stdin.
type HookyardCmd struct{}

func (HookyardCmd) Run() error {
	if err := rejectTerminalStdin(os.Stdin); err != nil {
		return err
	}
	ctx, cancel := signalCtx()
	defer cancel()
	return runHookyardHandler(ctx, tmux.NewClient(""), os.Stdin, os.Getenv("TMUX_PANE"), currentProcessOwner)
}

// rejectTerminalStdin stops a bare interactive `tmux-remux` from blocking on a
// read that no hook will ever feed.
func rejectTerminalStdin(f *os.File) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeCharDevice != 0 {
		return errors.New("no subcommand given: pass one (see --help); with no subcommand tmux-remux reads a hookyard event from stdin")
	}
	return nil
}

// runHookyardHandler stamps the pane from a hookyard envelope. Like
// runRelaunchStamp it never fails a hook: an unreadable envelope or an engine
// without a preset is dropped.
func runHookyardHandler(ctx context.Context, setter paneOptionSetter, r io.Reader, pane string, owner func(int, string) (int, int64)) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil //nolint:nilerr // a start hook must never fail
	}
	var env struct {
		Engine string `json:"engine"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return nil //nolint:nilerr // a start hook must never fail
	}
	agent, ok := hookyardEnginePresets[env.Engine]
	if !ok {
		return nil
	}
	return runRelaunchStamp(ctx, setter, bytes.NewReader(data), relaunchStampOpts{agent: agent, pane: pane, owner: owner})
}
