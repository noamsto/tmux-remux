package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const legacyMarker = "# tmux-remux-managed: codex resume-on-restore SessionStart hook"

// legacyBlock is the text the removed hook installer appended.
func legacyBlock(binary string) string {
	return fmt.Sprintf(`
%s
[[hooks.SessionStart]]
matcher = "startup|resume"

[[hooks.SessionStart.hooks]]
type = "command"
command = %q
timeout = 30
`, legacyMarker, binary+" relaunch-stamp --agent codex")
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
	return path
}

func removeLegacy(t *testing.T, path string) string {
	t.Helper()
	var out bytes.Buffer
	if err := runRemoveLegacyHook(path, &out); err != nil {
		t.Fatalf("runRemoveLegacyHook: %v", err)
	}
	return out.String()
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRemoveLegacyHookRemovesExactBlock(t *testing.T) {
	const before, after = "model = \"gpt\"\n", "[tui]\ntheme = \"x\"\n"
	for _, binary := range []string{"/usr/bin/tmux-remux", `/nix/store/a "b"/bin/tmux-remux`} {
		path := writeConfig(t, before+legacyBlock(binary)+after)
		out := removeLegacy(t, path)
		if got := readFile(t, path); got != before+after {
			t.Errorf("binary %q: got %q, want %q", binary, got, before+after)
		}
		if !strings.Contains(out, "removed") {
			t.Errorf("output %q should report removal", out)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o640 {
			t.Errorf("mode = %v, want 0640", fi.Mode().Perm())
		}
	}
}

func TestRemoveLegacyHookKeepsCommentedTail(t *testing.T) {
	const before, after = "model = \"gpt\"\n", "\n# c\n[tui]\ntheme = \"x\"\n"
	path := writeConfig(t, before+legacyBlock("/x")+after)
	removeLegacy(t, path)
	if got := readFile(t, path); got != before+after {
		t.Errorf("got %q, want %q", got, before+after)
	}
}

func TestRemoveLegacyHookBlockOnlyFile(t *testing.T) {
	path := writeConfig(t, legacyBlock("/x"))
	removeLegacy(t, path)
	if got := readFile(t, path); got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestRemoveLegacyHookNoMarker(t *testing.T) {
	const content = "model = \"gpt\"\n"
	path := writeConfig(t, content)
	if out := removeLegacy(t, path); !strings.Contains(out, "nothing to remove") {
		t.Errorf("output %q", out)
	}
	if got := readFile(t, path); got != content {
		t.Errorf("file changed: %q", got)
	}
}

func TestRemoveLegacyHookEditedBlockErrors(t *testing.T) {
	content := "a = 1\n" + strings.Replace(legacyBlock("/x"), "timeout = 30", "timeout = 60", 1)
	path := writeConfig(t, content)
	var out bytes.Buffer
	if err := runRemoveLegacyHook(path, &out); err == nil {
		t.Fatal("want error for edited block")
	}
	if got := readFile(t, path); got != content {
		t.Errorf("file changed: %q", got)
	}
}

func TestRemoveLegacyHookAbsentFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.toml")
	if out := removeLegacy(t, path); !strings.Contains(out, "nothing to remove") {
		t.Errorf("output %q", out)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("file must not be created")
	}
}

func TestRemoveLegacyHookRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.toml")
	content := "a = 1\n" + legacyBlock("/x")
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := runRemoveLegacyHook(link, &bytes.Buffer{}); err == nil {
		t.Fatal("want error for symlink")
	}
	if got := readFile(t, target); got != content {
		t.Errorf("target changed: %q", got)
	}
}

func TestRemoveLegacyHookIdempotent(t *testing.T) {
	path := writeConfig(t, "a = 1\n"+legacyBlock("/x"))
	removeLegacy(t, path)
	first := readFile(t, path)
	if out := removeLegacy(t, path); !strings.Contains(out, "nothing to remove") {
		t.Errorf("second run output %q", out)
	}
	if got := readFile(t, path); got != first {
		t.Errorf("second run changed file: %q", got)
	}
}

func TestRemoveLegacyHookRefusesLaterSessionStartConfig(t *testing.T) {
	const userTail = "[tui]\ntheme = \"x\"\n\n[[hooks.SessionStart.hooks]]\ntype = \"command\"\ncommand = \"user-hook\"\n"
	const userGroup = "[[hooks.SessionStart]]\nmatcher = \"clear\"\n\n"
	for name, content := range map[string]string{
		"later hooks after other table": "a = 1\n" + legacyBlock("/x") + userTail,
		"earlier user group":            "a = 1\n" + userGroup + legacyBlock("/x") + userTail,
		"quoted array header":           "a = 1\n" + legacyBlock("/x") + "[[hooks.\"SessionStart\".hooks]]\ncommand = \"c\"\n",
		"quoted sub-table":              "a = 1\n" + legacyBlock("/x") + "[hooks.\"SessionStart\".hooks.env]\nA = \"1\"\n",
		"sub-table after other table":   "a = 1\n" + legacyBlock("/x") + "[tui]\n[hooks.SessionStart.hooks.env]\nA=\"1\"\n",
		"escaped key after other table": "a = 1\n" + legacyBlock("/x") + "[tui]\n[hooks.\"Session\\u0053tart\".hooks.env]\nA=\"1\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, content)
			if err := runRemoveLegacyHook(path, &bytes.Buffer{}); err == nil {
				t.Fatal("want error when later config targets the removed hook")
			}
			if got := readFile(t, path); got != content {
				t.Errorf("file changed: %q", got)
			}
		})
	}
}

func TestRemoveLegacyHookKeepsUnrelatedLaterTables(t *testing.T) {
	const before, tail = "a = 1\n", "\n[tui]\ntheme = \"x\"\n\n[mcp_servers.a]\ncommand = \"b\"\n"
	path := writeConfig(t, before+legacyBlock("/x")+tail)
	removeLegacy(t, path)
	if got := readFile(t, path); got != before+tail {
		t.Errorf("got %q, want %q", got, before+tail)
	}
}

func TestRemoveLegacyHookRefusesAttachedTail(t *testing.T) {
	for name, tail := range map[string]string{
		"trailing key":             "statusMessage = \"stamping\"\n",
		"sibling hooks":            "[[hooks.SessionStart.hooks]]\ntype = \"command\"\n",
		"blank then sibling hooks": "\n[[hooks.SessionStart.hooks]]\ntype = \"command\"\n",
		"comment then key":         "# c\nstatusMessage = \"s\"\n",
		"blank then key":           "\nmodel = \"o3\"\n",
		"sub-table":                "[hooks.SessionStart.hooks.env]\nA = \"1\"\n",
		"quoted spaced header":     "[[ \"hooks\".SessionStart.hooks ]]\n",
	} {
		t.Run(name, func(t *testing.T) {
			content := "a = 1\n" + legacyBlock("/x") + tail
			path := writeConfig(t, content)
			var out bytes.Buffer
			if err := runRemoveLegacyHook(path, &out); err == nil {
				t.Fatal("want error when the block has trailing content")
			}
			if got := readFile(t, path); got != content {
				t.Errorf("file changed: %q", got)
			}
		})
	}
}
