# tmux-remux

Fast, smart tmux state persistence. A Go replacement for [`tmux-resurrect`](https://github.com/tmux-plugins/tmux-resurrect) and [`tmux-continuum`](https://github.com/tmux-plugins/tmux-continuum), backed by SQLite and content-addressed scrollback files.

> **Status:** 0.x (pre-1.0) — tagged releases are published, but config and CLI behavior may still change, and minor releases may contain breaking changes until 1.0. Personal tool — used and shaped by my workflow. Bug reports welcome; feature requests will be answered with "PR welcome." Tagged releases are on the [releases page](https://github.com/noamsto/tmux-remux/releases).

![Kill the pane an agent is working in, undo it, and the agent resumes](demo/undo.gif)

## What it does

- **Periodic save** — snapshots every tmux session, window, pane (cwd, command, layout, scrollback) every 60s and on every structural change.
- **Smart restore** — on tmux start, applies a filter that drops stale sessions, idle plain-shell panes, and duplicates of sessions already running. No more "all my closed splits from last week reappear."
- **Undo** — `prefix + u` instantly re-opens the last pane, window, or session you closed by accident (e.g. `Ctrl+D` cascade).
- **History** — every snapshot and close event lives in a SQLite store you can query, browse interactively, and prune.
- **One static binary** — no plugin manager, no shell scripts, no cron. A systemd (Linux) or launchd (macOS) user timer + tmux hooks do the work.

## Why not tmux-resurrect / tmux-continuum?

| | resurrect + continuum | tmux-remux |
|---|---|---|
| Maintenance | Stalled (last meaningful commit ~2020) | Active |
| Save speed (40 panes) | ~3-5s, sequential `tmux display-message` per pane | ~70ms, three batched `tmux -F` queries + parallel `capture-pane` |
| Auto-restore filter | None — restores everything | Smart filter (skip-running, idle-shell, stale age) |
| History | Single overwriting save file | SQLite with N rolling snapshots + close events |
| Undo for accidental `Ctrl+D` | No | `prefix + u` |
| Storage | Plain text + bash glue | SQLite + content-addressed compressed scrollback (refcount-deduped) |
| Implementation | ~1500 lines of bash | ~3500 lines of Go (with tests) |

If you love your existing resurrect+continuum setup, this won't change your life. If you've been keeping `@continuum-restore 'off'` because auto-restore is too noisy to trust — that's the problem `tmux-remux` exists to fix.

## Install

### Nix flake (recommended)

```nix
{
  inputs.tmux-remux.url = "github:noamsto/tmux-remux";

  outputs = { self, nixpkgs, tmux-remux, ... }: {
    # … reference tmux-remux.packages.${system}.default in home-manager
    # or your environment.systemPackages, e.g.:
    # home.packages = [ tmux-remux.packages.${pkgs.system}.default ];
  };
}
```

Or run directly: `nix run github:noamsto/tmux-remux -- version`.

### From source

```bash
git clone https://github.com/noamsto/tmux-remux
cd tmux-remux
go build -o tmux-remux ./cmd/tmux-remux
```

Requires Go 1.23+. No CGO needed (pure-Go SQLite via `modernc.org/sqlite`).

### TPM (tmux plugin manager)

```tmux
set -g @plugin 'noamsto/tmux-remux'
```

Then `prefix + I` to fetch and load it. The plugin script (`tmux-remux.tmux`)
resolves a `tmux-remux` binary in this order: an existing copy on `PATH`, a
previously-downloaded copy cached in the plugin's own `bin/` directory, or a
fresh download of the matching prebuilt release archive (verified against its
published `checksums.txt`) for your OS/arch. It then wires the same hooks and
binds as [`examples/tmux.conf`](examples/tmux.conf).

Options (set before `run '~/.tmux/plugins/tpm/tpm'`):

| Option | Default | Meaning |
|---|---|---|
| `@tmux_remux_version` | `latest` | Pin a specific release tag instead of always fetching the newest. |
| `@tmux_remux_auto_restore` | `on` | Set to `off` to skip `restore --auto` on tmux start (undo/save/picker binds still work). Runs once per tmux server, so reloading your config doesn't re-apply the boot snapshot; plain `tmux-remux restore` always restores. |

The systemd/launchd save timer (see below) is not managed by the plugin — the
tmux hooks above cover structural saves (new session, new window, detach,
close); the periodic 60s snapshot timer is still a separate, optional manual
step.

## Quick start

Wire tmux-remux into a running server with one line:

```sh
tmux-remux triggers | tmux source-file -
```

To make it permanent, append the output to your config once:

```sh
tmux-remux triggers --bin="$(command -v tmux-remux)" >> ~/.config/tmux/tmux.conf
```

Either way you get:

- 8 tmux hooks for save + close-event capture
- `prefix + u` (undo pop), `prefix + U` (close-event picker popup), `prefix + R` (snapshot picker popup), `prefix + Ctrl-s` (save now)
- `run-shell -b 'tmux-remux restore --auto'` for auto-restore on tmux start — once per tmux server, so a config reload (`tmux source-file`) doesn't re-apply the boot snapshot; plain `tmux-remux restore` is unaffected

[`examples/tmux.conf`](examples/tmux.conf) is that same fragment, checked in so you can read it before running it. It is **generated** — a test asserts it matches `tmux-remux triggers --tmux-version=3.8`, so edit `internal/triggers` rather than the file.

### tmux version differences

`triggers` detects tmux via `tmux -V` and renders accordingly. Override with `--tmux-version=3.8` when generating a config for a different machine.

- **tmux 3.8+** — periodic saves run inside the server via a monitor hook (`set-hook -B`), so **no external timer is needed** and you can skip the rest of this section. The watched format lives in `@remux_save_tick` (default `'%M'`, i.e. once a minute).
- **tmux < 3.8** — no monitor hooks, so periodic saves need an external timer. Set one up below.

### Linux (systemd)

```ini
# ~/.config/systemd/user/tmux-remux-save.service
[Unit]
Description=Save tmux-remux snapshot

[Service]
Type=oneshot
ExecStart=%h/.local/bin/tmux-remux save --reason=timer

# ~/.config/systemd/user/tmux-remux-save.timer
[Unit]
Description=Periodic tmux-remux save

[Timer]
OnBootSec=2min
OnUnitActiveSec=60s
Unit=tmux-remux-save.service

[Install]
WantedBy=timers.target
```

```bash
systemctl --user daemon-reload
systemctl --user enable --now tmux-remux-save.timer
```

### macOS (launchd)

Copy [`examples/tmux-remux-save.plist`](examples/tmux-remux-save.plist) into `~/Library/LaunchAgents/`, edit the `tmux-remux` path (launchd needs an absolute path — no `~`/`$HOME` expansion), then load it:

```bash
cp examples/tmux-remux-save.plist ~/Library/LaunchAgents/io.github.noamsto.tmux-remux-save.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/io.github.noamsto.tmux-remux-save.plist
```

`StartInterval=60` fires the save every 60s. The plist sets a `PATH` covering Homebrew (Apple Silicon and Intel) because launchd starts with a minimal environment and `tmux-remux` shells out to `tmux`. To unload: `launchctl bootout gui/$(id -u)/io.github.noamsto.tmux-remux-save`.

That's it. `tmux-remux save --reason=manual` to test, `tmux-remux list` to see what was captured.

## Subcommands

| Command | Purpose |
|---|---|
| `tmux-remux save` | Snapshot the running server now (idempotent — skipped if nothing changed) |
| `tmux-remux restore --auto` | Restore the newest snapshot from before the current server started (so saves made by the freshly started server never shadow the pre-shutdown state), filtered by smart filter |
| `tmux-remux undo --pop` | Restore the most recent close event (pane / window / session). With nothing to undo, or in a bridge mirror session (not snapshotted), it shows an informational message instead of failing |
| `tmux-remux pick --kind=close` | Interactive picker over close events |
| `tmux-remux pick --kind=snapshot` | Interactive picker over snapshot history (default) |
| `tmux-remux capture-event KIND` | Record a close event (called from tmux hooks; not for direct use) |
| `tmux-remux list` | List events, human-readable |
| `tmux-remux list --json` | List events as newline-delimited JSON (for external pickers) |
| `tmux-remux prune` | Apply retention limits (default: keep the 20 newest snapshots plus the newest snapshot per UTC day for the last 7 days; 50 close events) |
| `tmux-remux gc` | Reap orphan scrollback files (refcount = 0) |
| `tmux-remux relaunch-stamp` | Stamp `@remux_relaunch` from an agent start hook so restore reopens the session (internal; wired via the Claude plugin or hookyard) |
| `tmux-remux remove-legacy-hook` | Remove the Codex hook block the old installer wrote to `~/.codex/config.toml` (see "Agent resume-on-restore") |
| `tmux-remux triggers` | Print the tmux.conf fragment that wires tmux-remux, rendered for the detected tmux version (used by `tmux-remux.tmux`) |
| `tmux-remux version` | Print version |

### `pick`

Open an interactive picker over snapshot or close events. The picker is a Bubble Tea TUI that shows each snapshot's full session → window → pane tree before you restore it, and exposes the smart-restore filter as live footer toggles in `--kind=snapshot`.

![Both pickers: browse snapshots, then close a pane and see what it had on screen before bringing it back](demo/pick.gif)

- `--kind=snapshot` (default) — snapshots on the left, the selected snapshot's tree in the middle, the selected pane's captured scrollback on the right. The preview needs 120 columns; narrower than that it drops to two panes, and since the binds open the picker in a popup at 90% width, a terminal under ~134 columns never shows it. Toggle `s` to skip idle shells, `d` to skip sessions already running (shown collapsed with a `(running)` tag), `a` to dim snapshots older than 24h. `↑`/`↓` walk the tree; `Alt+h`/`Alt+j`/`Alt+k`/`Alt+l` (plus `PgUp`/`PgDn`) pan the preview scrollback without moving the cursor.
- `--kind=close` — a flat list of closes, newest first, under two headings: this session, then everything else. Each row is one close (or a collapsed run of identical ones, tagged `×N`) rendered as columns: a marker, what was closed, the directory it was in, its name, where `↵` would put it back, and its age, so a `Ctrl+D` cascade takes one line rather than ten. There is nothing to expand — `↑`/`↓` and `↵` are the whole story, with `Alt+h`/`Alt+j`/`Alt+k`/`Alt+l` panning the preview's scrollback; the filter toggles stay out of the footer here: a close is restored whole, so `s`/`d`/`a` and the kept/skipped counter belong to the snapshot picker alone. The right-hand column previews what the row under the cursor would reopen: the captured scrollback of every pane the close took down. It follows the cursor with no Tab. The two columns sit side by side from ~163 columns up (the list's own width tops out at 100 and every further cell goes to the preview); below that the preview moves underneath the full-width list rather than being squeezed, and under 80 columns it drops away entirely. The closed panes are read out of the snapshot the close was diffed against, which is where their scrollback comes from. Used by `prefix + U`.
- A snapshot saved within `min_save_interval` of the previous one is stored without scrollback on purpose (it keeps a restore storm's hook-per-window saves cheap), and the snapshot picker's preview reads `(scrollback skipped — saved within min_save_interval)` for its panes. A close resolved against one of those does not say the same, because resolving it already looked back past the downgraded snapshot for an earlier capture of the same pane; when that finds nothing too, the per-pane block reads `(nothing captured for this pane before it closed)` — usually a pane that was opened and closed between two saves.
- The close list marks each row's scope with a Nerd Font codicon (`nf-cod-terminal`, `nf-cod-window`, `nf-cod-multiple_windows`, `nf-cod-layers`). On a terminal whose font has none of them, `set -g @remux_ascii_glyphs on` swaps in the geometric stand-ins `▪ ◫ ▣ ◇` instead.
- The close list can render extra columns sourced from tmux window options another tool set — an issue id, a PR number, whatever that tool stamps. Declare them with `@remux_columns`, a comma-separated list of `option:role:max` triples; roles are `id` (compact identity, left-anchored), `badge` (short marker), and `text` (the flexible title column, which ignores `max`). For example, `set -g @remux_columns '@issue_id:id:10,@pr_number:badge:6,@issue_title:text:0'`. Declaring a column adds its option to the snapshot allow-list automatically, so no separate capture config is needed. A malformed entry is skipped rather than blanking the picker. Unset by default — tmux-remux doesn't assume any particular option schema.
- Windows a plugin opens and closes on its own clutter the close list with closes you never made. Name them with `@remux_ignore_windows`, a comma-separated list of window names — for example, `set -g @remux_ignore_windows '[fingers],scratch-*'`. An entry is a glob only when it contains `*` or `?`; otherwise it matches literally, so a name with brackets works as written. Their closes are still recorded, just kept out of the list and counted in its hidden-count line. Unset by default.
- Window and pane decoration — the options snapshotted and replayed on restore, cosmetic ones included (`pane-border-style` and friends) — are configurable the same way: `@remux_decoration_options` (window-scoped, comma-separated option names, default `@crew_name,@crew_color,pane-border-style,pane-active-border-style,pane-border-format,pane-border-status`) and `@remux_pane_decoration_options` (pane-scoped, default `@crew_role,@crew_role_color,@crew_state,pane-border-style,pane-active-border-style,pane-border-format`). Every allow-listed option, on both lists, is captured only when it's set locally on that window or pane — never when it's only inherited from a session or global default — so restore never pins an inherited theme value onto a window or pane that never had it set directly. This is a behavior change from earlier versions: a `@remux_columns`-declared option set only at session or global scope (not on the window itself) used to render in the close list via format-string expansion and will now stop rendering there, since capture no longer follows inheritance. The picker's own column renderer (`internal/picker/view.go`, `w.Decoration[col.Option]`) is unaffected by the widened default allow-list — it only ever reads the keys `@remux_columns` declares.

Tab switches focus between panes in the snapshot picker. `?` shows the full keymap. `enter` restores; `esc` cancels. The mouse works too: the wheel scrolls whatever pane is under the pointer — the list's cursor, the tree, or the preview's scrollback — and a left-click selects a list row or tree node.

## Smart restore filter

Configurable via env vars (TODO: also via flags). Defaults:

| Filter | Default | Effect |
|---|---|---|
| `restoreMaxSnapshotAge` | 30 days | Skip whole snapshot if older (host probably reinstalled) |
| `restoreMaxSessionAge` | 14 days | Skip session if `last_attached` older than threshold |
| `restoreSkipIdleShells` | on | Skip pane if command ∈ {bash, fish, zsh, sh} AND no children |
| `restoreSkipIdleWindows` | on | Skip window if every pane filtered out |
| `skipRunningSessions` | on | Skip session if a session with that name is already running |

Allow-list of commands to re-launch on restore: `nvim`, `vim`, `htop`, `btop`, `lazygit`, `lazydocker`, `k9s`, `kubectl`, `ssh`, `mosh`, `less`, `tail`, `watch`, etc. Anything not on the list restores as a fresh shell in the saved cwd.

**Per-pane relaunch override.** A pane may set the `@remux_relaunch` user option to a full shell command (e.g. `set -p @remux_relaunch "claude --resume <uuid>"`); on restore that command is exec'd verbatim, bypassing the allow-list. This lets a tool restore a pane's exact state (a resumed session, a specific REPL) that the bare command name can't capture. The owning tool is responsible for quoting the value.

A tool that manages `@remux_relaunch` itself can also set `@remux_relaunch_pinned` to `1` on the same pane: while it is set, `relaunch-stamp` (both stamp and `--clear`) is a no-op there, so hooks from another tool can't overwrite or clear the stamp. The owning tool must clear both options on normal exit, and should clear `@remux_relaunch_owner` when it sets the pin, so a leftover owner record from an earlier hook can't judge its stamp. The pin itself is not captured or restored; the stamp is captured and restored under the owner-less rules below, and the restored command is expected to re-stamp and re-pin.

**Stored overrides and staleness.** The value is captured into every snapshot and close event (kept per the `prune` retention above), so `restore`, `pick`, and `undo` can replay it long after it was set. A stamp written by `relaunch-stamp` is **owner-bound**: alongside it the command records `@remux_relaunch_owner` (`<pid> <start-time> <stamp>`), naming the process that owns the stamp. If the pane's own process isn't a shell (the agent was run directly, via `exec`, or behind Codex's node wrapper) the owner is that process; if it is a shell, the owner is the first non-shell process between that shell and the hook — the agent, even under a nested shell (`bash`, `nix shell`). Every capture drops the stamp once its owner is gone, was replaced by a reused pid (the start time catches that), or no longer runs under the pane. So `nvim` run after Codex exits or crashes (Codex's integration has no `SessionEnd` hook, so its stamp is never cleared) no longer replays `codex resume …`, and neither does a prompt with background jobs or prompt workers (e.g. powerlevel10k's `gitstatusd`). The stamp copy in the record binds it to that exact stamp, so a value set later by another writer isn't judged by a stale owner. Stamps with no owner record (hand-set with `tmux set -p @remux_relaunch …`, written by an older tmux-remux, or whose owner couldn't be resolved) are kept at capture and fall back to an **idle shell prompt** rule: `restore`, `pick`, and `undo` skip the override when the pane's command was a shell (`bash`, `fish`, `zsh`, `sh`, or your resolved `default-shell`) with no child processes, which is what a pane looks like once the program that stamped it exited without clearing the stamp. A pane with a live child keeps its override, including one tmux-remux restored (it runs the command under `<shell> -c`, so tmux shows the shell's name while the program is its child) and an agent behind a wrapper script. The idle-shell rule is always on and separate from `restoreSkipIdleShells`; since that default filter already drops idle panes from `restore`, it mostly guards `pick` and `undo`. **Limits:** for owner-less stamps the idle-shell rule can't tell *which* program is running. A stale stamp is still replayed if the pane went on to run something else (e.g. `nvim` after the agent exited or crashed), or if the prompt has background jobs or prompt workers. A child count that can't be read also counts as busy. Owner-bound stamps fail open while a non-shell process that outlives the agent owns the stamp: the pane process itself (the agent ran inside nvim's `:terminal` with nvim as the pane process, or a wrapper `exec`s another program after the agent), or a long-lived non-shell launcher between the pane's shell and the agent (nvim started from the prompt, `nix develop`). Inspect what's stored with `tmux-remux list --json`. Child processes are counted from `/proc` on Linux and the process table on macOS; macOS snapshots taken before this release recorded none, so a restored or wrapped agent captured in one may restore as a shell once.

> **Coding agents:** to install tmux-remux yourself and mark your own pane for exact relaunch, follow [`docs/agent-install.md`](docs/agent-install.md) (Linux + macOS).

### Agent resume-on-restore

tmux-remux can stamp `@remux_relaunch` automatically for agent CLIs, so a pane
running Claude Code or Codex restores as its exact prior session:

- **Claude Code** — install the bundled Claude Code plugin (`claude-plugin/`,
  see its README): a `SessionStart` hook stamps `claude --resume <id>`, a
  `SessionEnd` hook clears it. Remote Control reconnects for free on resume.
- **Codex** — wired through [hookyard](https://github.com/noamsto/hookyard)
  using the `hookyard.json` manifest in this repo; running `tmux-remux` with no
  arguments is the handler hookyard invokes.
  - Nix: import `inputs.tmux-remux.homeModules.default` next to hookyard's
    home-manager module and enable `programs.hookyard`. The module registers
    the manifest with the store path of the package (disable with
    `programs.tmux-remux.hookyard.enable = false`).
  - Without Nix: download the `hookyard` binary from
    <https://github.com/noamsto/hookyard/releases>. The source `hookyard.json`
    is in a checkout or TPM clone (for example
    `~/.tmux/plugins/tmux-remux/hookyard.json`), or at
    `https://raw.githubusercontent.com/noamsto/tmux-remux/<tag>/hookyard.json`.
    Write a copy that points at your real binary to a durable path, then
    install it:

    ```fish
    mkdir -p ~/.config/tmux-remux
    sed "s|/usr/local/bin/tmux-remux|$(command -v tmux-remux)|" ~/.tmux/plugins/tmux-remux/hookyard.json > ~/.config/tmux-remux/hookyard.json
    hookyard install --manifest ~/.config/tmux-remux/hookyard.json
    ```

    If `command -v tmux-remux` prints nothing, substitute the binary's actual
    path (for example the plugin's `bin/tmux-remux`). `hookyard install` takes
    the full list of manifests every time: pass
    `--manifest <each other manifest you use> --manifest ~/.config/tmux-remux/hookyard.json`,
    because omitting a manifest removes its hooks.

  - Legacy cleanup: if the old installer wrote a hook into
    `~/.codex/config.toml`, run `tmux-remux remove-legacy-hook` once (before or
    after installing, to avoid the hook firing twice). It deletes exactly the
    block the old installer wrote and leaves any other config untouched; if the
    block was edited by hand it refuses and changes nothing.
  - Trust: after install Codex asks you to trust the new hook. Run `codex` →
    `/hooks` → trust it (Codex requires manual trust; it cannot be pre-seeded).
  - Note Codex's hook fires only after the first turn, so a brand-new Codex
    pane snapshotted before its first turn restores as a shell.
    Codex has no `SessionEnd` hook; its stamp is dropped at the next capture
    once the Codex process has exited, unless a long-lived launcher sits between
    it and the pane's shell (see "Stored overrides and staleness").

Claude Code stays on the plugin above: hookyard's Claude route is a Nix overlay
you wire yourself, and the plugin also clears the stamp at `SessionEnd`.

Both share one binary core (`relaunch-stamp`). The stamp is exec'd verbatim on
restore via the `@remux_relaunch` override; see "Stored overrides and
staleness" above for when a stored stamp is skipped.

## Storage

```
$XDG_DATA_HOME/tmux-remux/
├── state.db                                  SQLite event store (events, scrollbacks, meta)
├── state.db-wal                              SQLite WAL file
├── state.db-shm                              SQLite shared memory
├── state.log                                 Operational decisions and errors (rotated at 1 MB)
└── scrollbacks/
    └── <sha256[:2]>/<sha256>.zst             Content-addressed, zstd-compressed pane scrollbacks
```

`$XDG_DATA_HOME` defaults to `~/.local/share`. Storage lives outside `/nix/store` and survives Nix garbage collection / generation rollback.

Scrollback files are content-addressed and refcounted — identical scrollbacks across snapshots are stored once. Files orphan-reaped weekly by `tmux-remux gc`.

Concurrent writers are serialized by an advisory `flock` on `$XDG_RUNTIME_DIR/tmux-remux/write.lock` plus SQLite WAL.

## Privacy and security

**Local-only by design.** Tmux scrollback regularly contains:

- File paths and command history (low sensitivity)
- Error messages with stack traces and internal hostnames (medium)
- Secrets pasted into prompts, env vars echoed by buggy programs, or output of `env` / `printenv` (high)

Don't sync `$XDG_DATA_HOME/tmux-remux/` to cloud storage, don't commit it, don't share snapshots. If you need cross-host portability of session structure (without the scrollback bytes), set `captureScrollback = false` and rely on cwd + command relaunch.

**Stored relaunch commands.** `@remux_relaunch` values are persisted in `state.db` with the snapshot/close-event retention above, and exec'd verbatim (via the default shell) on restore and undo. Anything able to write `state.db` can make restore run commands — the same trust boundary as the store itself, and setting the option already requires tmux access. Capture drops stamps whose owning process is gone, and restore and undo skip owner-less overrides captured on an idle shell prompt, but not every stale one — see "Stored overrides and staleness" above; inspect what's stored with `tmux-remux list --json`.

## Architecture

- `cmd/tmux-remux/main.go` — cobra CLI with the 11 subcommands above
- `internal/store` — SQLite layer (atomic transactional migrations, prepared queries)
- `internal/scrollback` — content-addressed file store with zstd compression and refcount-driven GC
- `pkg/tmux` — wrapper around `exec.Command("tmux", …)` and parsers for `-F` output
- `internal/snapshot` — manifest types, parallel `capture-pane`, fingerprint-based throttle
- `internal/filter` — smart-restore filter as pure functions
- `internal/restore` — plan builder + apply (best-effort tmux command sequence)
- `internal/closeevent` — pane/window/session close hooks with cascade dedup
- `internal/lockfile` — advisory `flock` to serialize concurrent writers
- `internal/picker` — Bubble Tea TUI for `tmux-remux pick` (master/detail tree preview + filter toggles)
- `internal/config` — XDG-resolved paths and threshold defaults

Full design at [`docs/specs/2026-04-26-tmux-state-design.md`](docs/specs/2026-04-26-tmux-state-design.md).

## Status and roadmap

`main` is the development line. Tagged releases, and what each one contains, are
on the [releases page](https://github.com/noamsto/tmux-remux/releases).

**Planned:**
- Per-unit restore (restore *just* this pane / window / session from a snapshot)
- nvim cooperation (companion Lua module that writes `mksession` files on `VimLeave`)
- Cross-host cwd remap rules

**Out of scope (likely forever):**
- Cloud sync — wrong threat model (see "Privacy and security")

## Contributing

This is a personal tool I publish in case it's useful. Bug reports with reproduction steps are welcome. Feature requests are unlikely to be implemented unless I hit them in my own workflow — fork freely.

### Releasing

Tags, the changelog and the GitHub release are cut by
[release-please](https://github.com/googleapis/release-please) from conventional
commits on `main`; goreleaser then attaches the archives. To build the archives
locally: `goreleaser release --snapshot --clean` (goreleaser ships in
`nix develop`).

## Acknowledgements

- [`tmux-resurrect`](https://github.com/tmux-plugins/tmux-resurrect) and [`tmux-continuum`](https://github.com/tmux-plugins/tmux-continuum) for blazing the trail. The smart filter exists because they didn't.
- [`modernc.org/sqlite`](https://gitlab.com/cznic/sqlite) for pure-Go SQLite that cross-compiles trivially.
- [`klauspost/compress`](https://github.com/klauspost/compress) for fast pure-Go zstd.

## License

MIT — see [`LICENSE`](LICENSE).
