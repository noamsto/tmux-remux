package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// legacyHookMarker opens the block the removed hook installer appended to
// ~/.codex/config.toml.
const legacyHookMarker = "# tmux-remux-managed: codex resume-on-restore SessionStart hook"

// legacyHookBlock matches that block exactly; the command is a Go %q string.
var legacyHookBlock = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(legacyHookMarker) + `
\[\[hooks\.SessionStart\]\]
matcher = "startup\|resume"

\[\[hooks\.SessionStart\.hooks\]\]
type = "command"
command = "(?:[^"\\\n]|\\.)* relaunch-stamp --agent codex"
timeout = 30
`)

// RemoveLegacyHookCmd removes the Codex hook block written by the removed
// hook installer, now superseded by the hookyard manifest.
type RemoveLegacyHookCmd struct {
	Config string `help:"Codex config file (default ~/.codex/config.toml)"`
}

func (c RemoveLegacyHookCmd) Run() error {
	path := c.Config
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(home, ".codex", "config.toml")
	}
	return runRemoveLegacyHook(path, os.Stdout)
}

func runRemoveLegacyHook(path string, w io.Writer) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		_, _ = fmt.Fprintf(w, "nothing to remove: %s does not exist\n", path)
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; refusing to edit it (pass the real file with --config)", path)
	}
	data, err := os.ReadFile(path) // #nosec G304 — user-supplied config path
	if err != nil {
		return err
	}
	text := string(data)
	if !strings.Contains(text, legacyHookMarker) {
		_, _ = fmt.Fprintf(w, "nothing to remove: no tmux-remux hook block in %s\n", path)
		return nil
	}
	locs := legacyHookBlock.FindAllStringIndex(text, -1)
	if len(locs) != 1 || strings.Count(text, legacyHookMarker) != 1 {
		return fmt.Errorf("%s has a tmux-remux marker but not the exact block the hook installer wrote; remove it by hand", path)
	}
	start, end := locs[0][0], locs[0][1]
	if !endsCleanly(text[end:]) {
		return fmt.Errorf("%s has extra content attached to the tmux-remux hook block; remove it by hand", path)
	}
	// The block was appended with one leading blank line.
	if start > 0 && text[start-1] == '\n' && (start == 1 || text[start-2] == '\n') {
		start--
	}
	if err := writeFileAtomic(path, []byte(text[:start]+text[end:]), fi.Mode().Perm()); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(w, "removed legacy tmux-remux hook block from %s\n", path)
	return nil
}

// endsCleanly reports whether deleting the block is safe given what follows.
// Blank lines and comments do not end a TOML table, so the first meaningful
// line must be EOF or a header: a key would join the previous table. Beyond
// that, any later hooks.SessionStart.* header attaches to the most recent
// [[hooks.SessionStart]] element, which is the removed block, so deleting it
// would move that config elsewhere. Every remaining header is therefore
// checked, and one containing a backslash is refused because escaped keys
// cannot be judged by string comparison.
func endsCleanly(rest string) bool {
	seenHeader := false
	for line := range strings.Lines(rest) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, "[") {
			if !seenHeader {
				return false
			}
			continue
		}
		seenHeader = true
		header := strings.NewReplacer("[", "", "]", "", `"`, "", "'", "", " ", "", "\t", "").Replace(line)
		if strings.Contains(header, "SessionStart") || strings.Contains(line, `\`) {
			return false
		}
	}
	return true
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
