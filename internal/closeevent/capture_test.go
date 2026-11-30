package closeevent_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/noamsto/tmux-remux/internal/closeevent"
	"github.com/noamsto/tmux-remux/internal/snapshot"
	"github.com/noamsto/tmux-remux/internal/store"
	"github.com/noamsto/tmux-remux/pkg/tmux"
)

func TestCaptureSessionInsertsRow(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "session-closed", SessionID: "$1", Host: "h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Error("expected event id > 0")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	if len(all) != 1 || all[0].Kind != "session-closed" {
		t.Errorf("expected one session-closed event, got %v", all)
	}

	var m map[string]any
	if err := json.Unmarshal([]byte(all[0].ManifestJSON), &m); err != nil {
		t.Errorf("manifest must be valid json: %v", err)
	}
}

func TestCaptureStoresProvidedPostCloseIndex(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", WindowID: "@5", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected event id > 0")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	cm, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if cm.WindowID != "@5" {
		t.Errorf("WindowID = %q, want @5", cm.WindowID)
	}
	if len(cm.Index.Windows) != 1 || cm.Index.Windows[0].ID != "@1" {
		t.Errorf("stored index = %+v, want the provided post-close window @1", cm.Index)
	}
}

func TestCaptureSkipsMovedWindow(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// window-unlinked fires on move-window: @5 still exists in the post-close
	// index under a different session, so nothing was closed.
	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", WindowID: "@5", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s2", Index: 3, ID: "@5"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != 0 {
		t.Errorf("expected skip (id=0) for a still-live window, got id=%d", id)
	}
}

func TestCaptureSkipsLivePane(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", PaneID: "%3", Host: "h",
		Index: closeevent.IndexPost{
			Panes: []tmux.PaneRow{{ID: "%3"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != 0 {
		t.Errorf("expected skip (id=0) for a still-live pane, got id=%d", id)
	}
}

func TestCascadeDedup_WindowSkipsAfterSession(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "session-closed", SessionID: "$1", Host: "h",
	}); err != nil {
		t.Fatal(err)
	}

	// Within the dedup window, window-unlinked of the same session should be skipped.
	id2, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", SessionID: "$1", WindowID: "@5", Host: "h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id2 != 0 {
		t.Errorf("expected dedup (id2=0), got id2=%d", id2)
	}
}

// seedSnapshot stores a snapshot of one window (@1) holding two panes.
func seedSnapshot(ctx context.Context, t *testing.T, db *store.Store) {
	t.Helper()
	m := snapshot.Manifest{V: 1, Host: "h", SavedAt: 100, Sessions: []snapshot.Session{{
		Name: "s1",
		Windows: []snapshot.Window{{
			Index: 1, ID: "@1",
			Panes: []snapshot.Pane{
				{Index: 0, ID: "%1", Command: "fish"},
				{Index: 1, ID: "%2", Command: "nvim"},
			},
		}},
	}}}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertEvent(ctx, store.Event{
		Ts: 100, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(b),
	}); err != nil {
		t.Fatal(err)
	}
}

// prefix+x fires after-kill-pane, a command hook carrying no hook_pane. The
// dead pane has to be identified by diffing the survivors against the snapshot.
func TestCaptureResolvesIDLessPaneFromSnapshot(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshot(ctx, t, db)

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the killed pane to be recorded")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.PaneID != "%2" || man.WindowID != "@1" {
		t.Errorf("resolved pane=%q window=%q, want %%2 in @1", man.PaneID, man.WindowID)
	}
}

// The after-kill-pane hook carries no pane id at all: resolveKilledPane must
// recover it from the snapshot diff, and resolveAtCapture must then embed
// that same recovered pane, not the surviving sibling (%1).
func TestCaptureEmbedsResolvedPaneForIDLessPane(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshot(ctx, t, db)

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the killed pane to be recorded")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.PaneID != "%2" || man.WindowID != "@1" {
		t.Errorf("resolved pane=%q window=%q, want %%2 in @1", man.PaneID, man.WindowID)
	}
	if man.Resolved == nil {
		t.Fatal("expected Resolved to be set")
	}
	if man.Resolved.Item.Pane == nil || man.Resolved.Item.Pane.ID != "%2" {
		t.Errorf("resolved pane = %+v, want %%2 (the closed pane, not the surviving %%1)", man.Resolved.Item.Pane)
	}
}

func TestCaptureDropsIDLessPaneWhenAmbiguous(t *testing.T) {
	ctx := context.Background()
	cases := map[string]closeevent.IndexPost{
		// Window gone too: window-unlinked owns this close, and the pane alone
		// can't be restored into a window that no longer exists.
		"window died with the pane": {},
		// Two panes missing at once — a stale snapshot or a bulk teardown.
		// Picking either one would restore the wrong pane.
		"more than one pane missing": {
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
		},
	}
	for name, post := range cases {
		t.Run(name, func(t *testing.T) {
			db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			seedSnapshot(ctx, t, db)

			id, err := closeevent.Capture(ctx, db, closeevent.Args{
				Kind: "pane-died", Host: "h", Index: post,
			})
			if err != nil {
				t.Fatal(err)
			}
			if id != 0 {
				t.Errorf("recorded event %d, want none", id)
			}
		})
	}
}

// seedSnapshotAt stores a one-window (@1) snapshot at ts holding exactly the
// given panes. Its sibling seedSnapshot is the fixed two-pane case.
func seedSnapshotAt(ctx context.Context, t *testing.T, db *store.Store, ts int64, panes ...snapshot.Pane) {
	t.Helper()
	m := snapshot.Manifest{V: 1, Host: "h", SavedAt: ts, Sessions: []snapshot.Session{{
		Name:    "s1",
		Windows: []snapshot.Window{{Index: 1, ID: "@1", Panes: panes}},
	}}}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertEvent(ctx, store.Event{
		Ts: ts, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(b),
	}); err != nil {
		t.Fatal(err)
	}
}

// A background save can acquire the writer lock after kill-pane and before the
// after-kill-pane hook fires, inserting a snapshot that already shows the
// victim gone. Resolution must fall back to the pre-close snapshot instead of
// reading the newest one and finding nothing missing.
func TestCaptureResolvesIDLessPanePastPostKillSnapshot(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshot(ctx, t, db)
	// The post-kill save: %2 is already gone.
	seedSnapshotAt(ctx, t, db, 200, snapshot.Pane{Index: 0, ID: "%1", Command: "fish"})

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("no event recorded though exactly one pane (%2) vanished")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.PaneID != "%2" || man.WindowID != "@1" {
		t.Errorf("resolved pane=%q window=%q, want %%2 in @1", man.PaneID, man.WindowID)
	}
	if man.Resolved == nil || man.Resolved.Item.Pane == nil || man.Resolved.Item.Pane.ID != "%2" {
		t.Errorf("embedded entity = %+v, want %%2 (the pre-close snapshot)", man.Resolved)
	}
}

// A post-kill save that shows no missing pane must not make the scan fall
// through to an older snapshot whose one missing pane is unrelated: a nonzero
// count of two or more is ambiguous and ends the scan.
func TestCaptureDropsIDLessPaneRatherThanReachOlderOneMissing(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Oldest first: %4 is already gone from the live index but was never
	// attributed. Newer pre-close snapshot shows %3 and %4 both missing; newest
	// (post-kill) shows none missing.
	seedSnapshotAt(ctx, t, db, 100, snapshot.Pane{Index: 0, ID: "%1"}, snapshot.Pane{Index: 1, ID: "%4"})
	seedSnapshotAt(ctx, t, db, 200, snapshot.Pane{Index: 0, ID: "%1"}, snapshot.Pane{Index: 1, ID: "%3"}, snapshot.Pane{Index: 2, ID: "%4"})
	seedSnapshotAt(ctx, t, db, 300, snapshot.Pane{Index: 0, ID: "%1"})

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != 0 {
		t.Errorf("recorded event %d, want none: the pre-close snapshot was ambiguous (%%3 and %%4 missing)", id)
	}
}

// Two unresolved deaths between saves: the hook cannot tell which pane it is
// for, so it must record neither rather than attribute the wrong one.
func TestCaptureDropsIDLessPaneWhenTwoDeathsAreUnrecorded(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// %2 and %3 both died; a save landed between the deaths and another after
	// both. Neither death is recorded yet.
	seedSnapshotAt(ctx, t, db, 100, snapshot.Pane{Index: 0, ID: "%1"}, snapshot.Pane{Index: 1, ID: "%2"}, snapshot.Pane{Index: 2, ID: "%3"})
	seedSnapshotAt(ctx, t, db, 200, snapshot.Pane{Index: 0, ID: "%1"}, snapshot.Pane{Index: 1, ID: "%3"})
	seedSnapshotAt(ctx, t, db, 300, snapshot.Pane{Index: 0, ID: "%1"})

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != 0 {
		t.Errorf("recorded event %d, want none: %%2 and %%3 are both unresolved", id)
	}
}

// An earlier recorded death is not a competing candidate: only unresolved
// deaths block an id-less kill.
func TestCaptureResolvesIDLessPaneWithAnEarlierRecordedDeath(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshotAt(ctx, t, db, 100, snapshot.Pane{Index: 0, ID: "%1"}, snapshot.Pane{Index: 1, ID: "%2"}, snapshot.Pane{Index: 2, ID: "%3"})
	// %3 died earlier, and its event is already stored.
	seedSnapshotAt(ctx, t, db, 200, snapshot.Pane{Index: 0, ID: "%1"}, snapshot.Pane{Index: 1, ID: "%2"})
	live := closeevent.IndexPost{
		Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
		Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
	}
	if _, err := closeevent.Capture(ctx, db, closeevent.Args{Kind: "pane-died", PaneID: "%3", Host: "h", Index: live}); err != nil {
		t.Fatal(err)
	}
	// %2 is killed now; a save landed after it.
	seedSnapshotAt(ctx, t, db, 300, snapshot.Pane{Index: 0, ID: "%1"})

	id, err := closeevent.Capture(ctx, db, closeevent.Args{Kind: "pane-died", Host: "h", Index: live})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected %%2 to be recorded")
	}
	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.PaneID != "%2" {
		t.Errorf("resolved pane = %q, want %%2 (%%3 is already recorded)", man.PaneID)
	}
}

// tmux resets pane ids on restart, so a snapshot from a previous incarnation
// sharing the current window id must not be attributed. Without the
// ServerStarted guard its stale %%9 would look like the just-killed pane.
func TestCaptureIgnoresPreviousIncarnationSnapshot(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pre := snapshot.Manifest{V: 1, Host: "h", SavedAt: 100, Sessions: []snapshot.Session{{
		Name:    "s1",
		Windows: []snapshot.Window{{Index: 1, ID: "@9", Panes: []snapshot.Pane{{Index: 0, ID: "%9"}}}},
	}}}
	b, err := json.Marshal(pre)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertEvent(ctx, store.Event{Ts: 100, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(b)}); err != nil {
		t.Fatal(err)
	}
	// Current incarnation began at 200: only %%8 exists now, and it is alive.
	cur := snapshot.Manifest{V: 1, Host: "h", SavedAt: 300, Sessions: []snapshot.Session{{
		Name:    "s1",
		Windows: []snapshot.Window{{Index: 1, ID: "@9", Panes: []snapshot.Pane{{Index: 0, ID: "%8"}}}},
	}}}
	b, err = json.Marshal(cur)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertEvent(ctx, store.Event{Ts: 300, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(b)}); err != nil {
		t.Fatal(err)
	}

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", Host: "h", ServerStarted: 200,
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@9"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%8"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != 0 {
		t.Errorf("recorded event %d, want none: %%9 belongs to a previous incarnation", id)
	}
}

// A newer post-kill snapshot must not stop an id-known pane from embedding its
// pre-close entity — the same race as the id-less after-kill-pane hook.
func TestCaptureEmbedsPaneFromPreCloseSnapshot(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshot(ctx, t, db)
	seedSnapshotAt(ctx, t, db, 200, snapshot.Pane{Index: 0, ID: "%1", Command: "fish"})

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", PaneID: "%2", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the closed pane to be recorded")
	}
	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.Resolved == nil || man.Resolved.Item.Pane == nil || man.Resolved.Item.Pane.ID != "%2" {
		t.Errorf("embedded entity = %+v, want %%2 from the pre-close snapshot", man.Resolved)
	}
}

// The same content-based prior selection fixes window-unlinked embedding when a
// post-close save lands first.
func TestCaptureEmbedsWindowFromPreCloseSnapshot(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pre := snapshot.Manifest{V: 1, Host: "h", SavedAt: 100, Sessions: []snapshot.Session{{
		Name: "s1",
		Windows: []snapshot.Window{
			{Index: 1, ID: "@1", Panes: []snapshot.Pane{{Index: 0, ID: "%1"}}},
			{Index: 2, ID: "@2", Panes: []snapshot.Pane{{Index: 0, ID: "%2"}}},
		},
	}}}
	b, err := json.Marshal(pre)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InsertEvent(ctx, store.Event{Ts: 100, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(b)}); err != nil {
		t.Fatal(err)
	}
	// Post-close save with @2 already gone.
	seedSnapshotAt(ctx, t, db, 200, snapshot.Pane{Index: 0, ID: "%1"})

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", WindowID: "@2", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the closed window to be recorded")
	}
	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.Resolved == nil || man.Resolved.Item.Window == nil || man.Resolved.Item.Window.ID != "@2" {
		t.Errorf("embedded entity = %+v, want window @2 from the pre-close snapshot", man.Resolved)
	}
}

func TestCaptureStoresSessionName(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", WindowID: "@5", SessionID: "$1",
		SessionName: "lazytmux", Host: "h",
	}); err != nil {
		t.Fatal(err)
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	if len(all) != 1 {
		t.Fatalf("expected one event, got %d", len(all))
	}
	cm, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if cm.SessionName != "lazytmux" {
		t.Errorf("SessionName = %q, want %q", cm.SessionName, "lazytmux")
	}
}

// A pre-change event has no stored name; parsing must leave it empty rather
// than fail, so the snapshot-diff fallback can take over.
func TestParseManifestWithoutSessionNameLeavesItEmpty(t *testing.T) {
	cm, err := closeevent.ParseManifest(`{"session_id":"$1","window_id":"@5"}`)
	if err != nil {
		t.Fatal(err)
	}
	if cm.SessionName != "" {
		t.Errorf("SessionName = %q, want empty", cm.SessionName)
	}
}

func TestCaptureEmbedsResolvedPaneFromLatestSnapshot(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshot(ctx, t, db)

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", PaneID: "%2", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the closed pane to be recorded")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.Resolved == nil {
		t.Fatal("expected Resolved to be set")
	}
	if man.Resolved.Item.Pane == nil || man.Resolved.Item.Pane.ID != "%2" {
		t.Errorf("resolved pane = %+v, want %%2", man.Resolved.Item.Pane)
	}
	if man.Resolved.Item.SessionName != "s1" || man.Resolved.Item.WindowIndex != 1 {
		t.Errorf("resolved session/window = %s/%d, want s1/1", man.Resolved.Item.SessionName, man.Resolved.Item.WindowIndex)
	}
}

// The whole point of embedding: once every snapshot row is gone, a read can no
// longer diff prior-vs-post, but the event still resolves from what it saved
// at capture time.
func TestResolveFallsBackToEmbeddedWhenNoSnapshotSurvives(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshot(ctx, t, db)

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", PaneID: "%2", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the closed pane to be recorded")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}

	item, savedAt, ok := closeevent.Resolve(snapshot.Manifest{}, man, "pane-died")
	if !ok {
		t.Fatal("expected Resolve to succeed from the embedded entity")
	}
	if item.Pane == nil || item.Pane.ID != "%2" {
		t.Errorf("resolved pane = %+v, want %%2", item.Pane)
	}
	if savedAt != 100 {
		t.Errorf("savedAt = %d, want 100 (the pruned snapshot's SavedAt)", savedAt)
	}
}

// An older snapshot can survive pruning without containing the entity (it was
// born and closed in a later gap); Resolve must still fall back to the
// embedded copy rather than reporting unresolvable.
func TestResolveFallsBackToEmbeddedWhenOlderSnapshotLacksEntity(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshot(ctx, t, db)

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", PaneID: "%2", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the closed pane to be recorded")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}

	older := snapshot.Manifest{V: 1, Host: "h", SavedAt: 50, Sessions: []snapshot.Session{{
		Name: "other",
		Windows: []snapshot.Window{{
			Index: 1, ID: "@9",
			Panes: []snapshot.Pane{{Index: 0, ID: "%9"}},
		}},
	}}}

	item, savedAt, ok := closeevent.Resolve(older, man, "pane-died")
	if !ok {
		t.Fatal("expected Resolve to fall back to the embedded entity")
	}
	if item.Pane == nil || item.Pane.ID != "%2" {
		t.Errorf("resolved pane = %+v, want %%2 (the embedded entity, not the older survivor)", item.Pane)
	}
	if savedAt != 100 {
		t.Errorf("savedAt = %d, want 100 (the embedded SavedAt, not the older snapshot's 50)", savedAt)
	}
}

// The pane never appears in any snapshot the store holds, so nothing can be
// embedded — the close must still be recorded rather than dropped.
func TestCaptureRecordsUnresolvableCloseWithNilResolved(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", PaneID: "%9", Host: "h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the close to be recorded even though it can't be resolved")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.Resolved != nil {
		t.Errorf("Resolved = %+v, want nil", man.Resolved)
	}
}

// findClosedSession isn't id-aware and can guess wrong once other sessions
// close; embedding that guess would freeze it in permanently, so
// session-closed is excluded outright.
func TestCaptureSessionClosedHasNoEmbeddedEntity(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshot(ctx, t, db)

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "session-closed", SessionID: "$1", Host: "h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the session close to be recorded")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.Resolved != nil {
		t.Errorf("Resolved = %+v, want nil for session-closed", man.Resolved)
	}
}

// Without a window id, findClosedWindow's id branch never runs and it falls
// through to the positional session:index fallback, which can return a
// surviving window under renumber-windows. Not safe to embed.
func TestCaptureIDLessWindowUnlinkedHasNoEmbeddedEntity(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedSnapshot(ctx, t, db)

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", SessionID: "$1", Host: "h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the window close to be recorded")
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.Resolved != nil {
		t.Errorf("Resolved = %+v, want nil for an id-less window-unlinked", man.Resolved)
	}
}

// The scrollback link must survive the source snapshot disappearing: it's
// keyed to the close event, not the snapshot event.
func TestCaptureLinksResolvedPaneScrollback(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const sha = "deadbeef"
	// Must happen before Capture: LinkEventScrollback's scrollback_sha foreign
	// key requires the row to exist, or the link silently fails and this test
	// would pass for the wrong reason.
	if err := db.UpsertScrollback(ctx, sha, 1024, 100); err != nil {
		t.Fatal(err)
	}

	m := snapshot.Manifest{V: 1, Host: "h", SavedAt: 100, Sessions: []snapshot.Session{{
		Name: "s1",
		Windows: []snapshot.Window{{
			Index: 1, ID: "@1",
			Panes: []snapshot.Pane{
				{Index: 0, ID: "%1", Command: "fish"},
				{Index: 1, ID: "%2", Command: "nvim", ScrollbackSHA: sha},
			},
		}},
	}}}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	snapID, err := db.InsertEvent(ctx, store.Event{
		Ts: 100, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(b),
	})
	if err != nil {
		t.Fatal(err)
	}

	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", PaneID: "%2", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "s1", Index: 1, ID: "@1"}},
			Panes:   []tmux.PaneRow{{Session: "s1", WindowIndex: 1, PaneIndex: 0, ID: "%1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the closed pane to be recorded")
	}

	if _, err := db.DB().ExecContext(ctx, `DELETE FROM events WHERE id = ?`, snapID); err != nil {
		t.Fatal(err)
	}

	var refcount int
	row := db.DB().QueryRowContext(ctx, `SELECT refcount FROM scrollbacks WHERE sha256 = ?`, sha)
	if err := row.Scan(&refcount); err != nil {
		t.Fatal(err)
	}
	if refcount != 1 {
		t.Errorf("refcount = %d, want 1", refcount)
	}
}

// Whether a session is a bridge mirror is read from live tmux, not from the
// last snapshot. The two disagree exactly when it matters: a snapshot written
// by a build that never recorded the field leaves Bridged empty while the
// mirror has been excluded from Sessions all along, and every close inside it
// gets recorded as restorable. That was the state of a real store: two live
// mirrors, `"bridged": null`, and 376 recorded mirror closes.
func TestCaptureDropsBridgedOnTheLiveAnswerNotTheSnapshot(t *testing.T) {
	ctx := context.Background()

	// A snapshot that excludes the mirror but says nothing about why.
	silent := snapshot.Manifest{V: 1, Host: "h", SavedAt: 100, Sessions: []snapshot.Session{
		{Name: "mono", Windows: []snapshot.Window{{Index: 1, ID: "@1", Panes: []snapshot.Pane{{Index: 1, ID: "%1"}}}}},
	}}

	t.Run("live tmux says mirror, snapshot does not", func(t *testing.T) {
		db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		body, err := json.Marshal(silent)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.InsertEvent(ctx, store.Event{Ts: 100, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(body)}); err != nil {
			t.Fatal(err)
		}
		id, err := closeevent.Capture(ctx, db, closeevent.Args{
			Kind: "window-unlinked", SessionID: "$3", SessionName: "halo-houston",
			WindowID: "@31", Host: "h", Bridged: map[string]bool{"halo-houston": true},
		})
		if err != nil {
			t.Fatal(err)
		}
		if id != 0 {
			t.Errorf("Capture stored event %d, want it dropped at the source", id)
		}
	})

	// And the converse: a stale Bridged entry must not suppress a real close.
	// The bridge is gone, the session is an ordinary one now, and losing a
	// window in it is as undoable as anywhere else.
	t.Run("snapshot says mirror, live tmux does not", func(t *testing.T) {
		db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		stale := silent
		stale.Bridged = []string{"halo-houston"}
		stale.Sessions = []snapshot.Session{{
			Name:    "halo-houston",
			Windows: []snapshot.Window{{Index: 31, ID: "@31", Panes: []snapshot.Pane{{Index: 1, ID: "%1"}}}},
		}}
		body, err := json.Marshal(stale)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.InsertEvent(ctx, store.Event{Ts: 100, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(body)}); err != nil {
			t.Fatal(err)
		}
		id, err := closeevent.Capture(ctx, db, closeevent.Args{
			Kind: "window-unlinked", SessionID: "$3", SessionName: "halo-houston",
			WindowID: "@31", Host: "h",
		})
		if err != nil {
			t.Fatal(err)
		}
		if id == 0 {
			t.Error("Capture dropped a close in a session that is no longer a mirror")
		}
	})
}

// TestCaptureResolvesWithinItsOwnServer pins the second half of the
// 2026-09-15 incident: a close event must resolve against its own server's
// latest snapshot, never a newer one written by a different tmux server.
// Lane b's snapshot is newer and empty; unscoped, resolveAtCapture would read
// it as lane a's latest, find no pane ids in it, and embed nothing.
func TestCaptureResolvesWithinItsOwnServer(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "t.db")

	a, err := store.Open(ctx, dbPath, "/sock/a")
	if err != nil {
		t.Fatalf("Open lane a: %v", err)
	}
	defer a.Close()
	b, err := store.Open(ctx, dbPath, "/sock/b")
	if err != nil {
		t.Fatalf("Open lane b: %v", err)
	}
	defer b.Close()

	aManifest := snapshot.Manifest{
		V: 1, Host: "h", SavedAt: 1000,
		Sessions: []snapshot.Session{{
			Name: "alpha",
			Windows: []snapshot.Window{{
				Index: 1, Name: "w1", ID: "@1",
				Panes: []snapshot.Pane{{Index: 1, ID: "%1", Cwd: "/x", Command: "nvim"}},
			}},
		}},
	}
	aJSON, err := json.Marshal(aManifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.InsertEvent(ctx, store.Event{
		Ts: 1000, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(aJSON),
	}); err != nil {
		t.Fatalf("insert a snapshot: %v", err)
	}

	bJSON, err := json.Marshal(snapshot.Manifest{V: 1, Host: "h", SavedAt: 5000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.InsertEvent(ctx, store.Event{
		Ts: 5000, Kind: "snapshot", Scope: "server", Host: "h", ManifestJSON: string(bJSON),
	}); err != nil {
		t.Fatalf("insert b snapshot: %v", err)
	}

	// Close %1 on lane a. Post-close, window @1 survives with no panes.
	id, err := closeevent.Capture(ctx, a, closeevent.Args{
		Kind: "pane-died", PaneID: "%1", Host: "h",
		Index: closeevent.IndexPost{
			Windows: []tmux.WindowRow{{Session: "alpha", Index: 1, ID: "@1"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 {
		t.Fatal("expected the closed pane to be recorded")
	}

	all, err := a.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	man, err := closeevent.ParseManifest(all[0].ManifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	if man.Resolved == nil {
		t.Fatal("expected Resolved to be set from lane a's own snapshot")
	}
	if man.Resolved.Item.Pane == nil || man.Resolved.Item.Pane.ID != "%1" {
		t.Errorf("resolved pane = %+v, want %%1", man.Resolved.Item.Pane)
	}
	if man.Resolved.Item.SessionName != "alpha" {
		t.Errorf("resolved session = %q, want alpha (lane b's snapshot has no sessions)", man.Resolved.Item.SessionName)
	}
}

// tmux closes a window from the inside out: the last pane's process exits and
// pane-exited fires, then the window unlinks. The cascade check only looks
// backwards, so it never sees the outer event coming — the pane row is already
// stored. The window close has to retract it, or one close the reader made
// once shows up as two rows restoring the same thing.
func TestCaptureWindowCloseRetractsItsLastPane(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	pane, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", SessionID: "$1", WindowID: "@4", PaneID: "%9", Host: "h",
	})
	if err != nil || pane == 0 {
		t.Fatalf("pane close not stored: id=%d err=%v", pane, err)
	}
	if _, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", SessionID: "$1", WindowID: "@4", Host: "h",
	}); err != nil {
		t.Fatal(err)
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	if len(all) != 1 || all[0].Kind != "window-unlinked" {
		kinds := make([]string, len(all))
		for i, e := range all {
			kinds[i] = e.Kind
		}
		t.Errorf("events = %v, want only the window close to survive", kinds)
	}
}

// A pane closed on its own — no window event follows — is the real close and
// must survive. Retraction keys on the window id, so a pane of a *different*
// window is not swept up by an unrelated window closing beside it.
func TestCaptureKeepsPaneOfADifferentWindow(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", SessionID: "$1", WindowID: "@7", PaneID: "%9", Host: "h",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", SessionID: "$1", WindowID: "@4", Host: "h",
	}); err != nil {
		t.Fatal(err)
	}

	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	if len(all) != 2 {
		t.Errorf("events = %d, want both: the pane belongs to another window", len(all))
	}
}

// The pane-exited hook's session is unrelated to the pane that exited (tmux
// resolves #{session_name} against some other live session), so the pane's
// own session has to come from the window it lived in.
func TestCaptureAttributesPaneToItsWindowsSession(t *testing.T) {
	ctx := context.Background()
	index := closeevent.IndexPost{Windows: []tmux.WindowRow{
		{Session: "work", Index: 1, ID: "@582"},
		{Session: "remote-mirror", Index: 1, ID: "@600"},
	}}

	t.Run("mirror window is dropped despite a non-mirror hook session", func(t *testing.T) {
		db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		id, err := closeevent.Capture(ctx, db, closeevent.Args{
			Kind: "pane-died", SessionName: "local-sess", WindowID: "@600", PaneID: "%9", Host: "h",
			Index:   index,
			Bridged: map[string]bool{"remote-mirror": true},
		})
		if err != nil {
			t.Fatal(err)
		}
		if id != 0 {
			t.Errorf("Capture stored event %d for a mirror pane, want it dropped", id)
		}
	})

	t.Run("ordinary window files under the owning session", func(t *testing.T) {
		db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		id, err := closeevent.Capture(ctx, db, closeevent.Args{
			Kind: "pane-died", SessionID: "$7", SessionName: "other", WindowID: "@582", PaneID: "%9", Host: "h",
			Index: index,
		})
		if err != nil || id == 0 {
			t.Fatalf("pane close not stored: id=%d err=%v", id, err)
		}
		all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
		m, err := closeevent.ParseManifest(all[0].ManifestJSON)
		if err != nil {
			t.Fatal(err)
		}
		if m.SessionName != "work" || m.SessionID != "" {
			t.Errorf("SessionName/SessionID = %q/%q, want \"work\" and the untrusted hook id blanked", m.SessionName, m.SessionID)
		}
	})

	t.Run("window id live under two sessions is left alone", func(t *testing.T) {
		db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		id, err := closeevent.Capture(ctx, db, closeevent.Args{
			Kind: "pane-died", SessionID: "$7", SessionName: "other", WindowID: "@5", PaneID: "%9", Host: "h",
			Index: closeevent.IndexPost{Windows: []tmux.WindowRow{
				{Session: "a", ID: "@5"}, {Session: "b", ID: "@5"},
			}},
		})
		if err != nil || id == 0 {
			t.Fatalf("pane close not stored: id=%d err=%v", id, err)
		}
		all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
		m, _ := closeevent.ParseManifest(all[0].ManifestJSON)
		if m.SessionName != "other" {
			t.Errorf("SessionName = %q, want hook value \"other\" kept", m.SessionName)
		}
	})

	t.Run("placed mirror window is dropped", func(t *testing.T) {
		db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		id, err := closeevent.Capture(ctx, db, closeevent.Args{
			Kind: "pane-died", SessionName: "other", WindowID: "@8", PaneID: "%9", Host: "h",
			Index: closeevent.IndexPost{Windows: []tmux.WindowRow{
				{Session: "work", ID: "@8", BridgeHost: "remote", BridgePlaced: true},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if id != 0 {
			t.Errorf("Capture stored event %d for a placed mirror window, want it dropped", id)
		}
	})
}

// A mirror window's last pane exits before the window unlinks, so its
// pane-died row is stored (under whatever session the hook named) by the time
// the bridged window-unlinked arrives and must be retracted with it.
func TestCaptureBridgedWindowCloseRetractsMisfiledPane(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", SessionID: "$1", SessionName: "local-sess", WindowID: "@582", PaneID: "%9", Host: "h",
	}); err != nil || id == 0 {
		t.Fatalf("pane close not stored: id=%d err=%v", id, err)
	}
	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", SessionID: "$3", SessionName: "remote-mirror", WindowID: "@582", Host: "h",
		Bridged: map[string]bool{"remote-mirror": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != 0 {
		t.Errorf("bridged window close stored as event %d, want dropped", id)
	}
	all, _ := db.ListEvents(ctx, store.ListOpts{ExcludeKinds: []string{"snapshot"}, Limit: 10})
	if len(all) != 0 {
		t.Errorf("events = %v, want the misfiled pane row retracted", all)
	}
}

// A window's last pane exits after the window is already gone from the live
// index, so the pane row is filed under the hook's unrelated session. The
// window-unlinked that follows names the true session; the row must still go.
func TestCaptureWindowCloseRetractsPaneFiledUnderHookSession(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", SessionID: "$9", SessionName: "other", WindowID: "@7", PaneID: "%9", Host: "h",
	}); err != nil || id == 0 {
		t.Fatalf("pane close not stored: id=%d err=%v", id, err)
	}
	if _, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", SessionID: "$1", SessionName: "work", WindowID: "@7", Host: "h",
	}); err != nil {
		t.Fatal(err)
	}
	panes, _ := db.ListEvents(ctx, store.ListOpts{Kinds: []string{"pane-died"}, Limit: 10})
	if len(panes) != 0 {
		t.Errorf("pane rows = %v, want the one subsumed by the window close retracted", panes)
	}
}

// The two hooks run as separate processes, so the window close can land first.
// The pane row that follows carries the hook's unrelated session and must still
// be recognised as subsumed by the window row.
func TestCapturePaneAfterWindowCloseUnderHookSessionIsDropped(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"), "/tmp/tmux-test/default")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "window-unlinked", SessionID: "$1", SessionName: "work", WindowID: "@7", Host: "h",
	}); err != nil || id == 0 {
		t.Fatalf("window close not stored: id=%d err=%v", id, err)
	}
	id, err := closeevent.Capture(ctx, db, closeevent.Args{
		Kind: "pane-died", SessionID: "$9", SessionName: "other", WindowID: "@7", PaneID: "%9", Host: "h",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != 0 {
		t.Errorf("pane close stored as event %d, want dropped as subsumed by the window close", id)
	}
}
