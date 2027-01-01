package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestHdsWsRepoRegistrationAndGating(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))

	// hdsWsRepo is registered alongside all 6 existing styles.
	for _, s := range []string{hdsWsFilter, hdsWsChips, hdsWsCards, hdsWsDeck, hdsWsDropdown, hdsWsTree, hdsWsRepo} {
		if !hdsWsStyleOK(s) {
			t.Fatalf("hdsWsStyleOK(%q) = false, want true", s)
		}
	}
	if hdsWsStyleOK("unknown-style") {
		t.Fatal("hdsWsStyleOK(unknown-style) = true, want false")
	}

	a, _ := tlApp(2, 0)
	a.hds.foldedRead = true
	store := herdr.NewStore(&herdr.Backend{HostID: herdr.LocalHostID})
	ws := herdr.Workspace{ID: "w2", Label: "feat/x", Folder: "/repo-wt/feat-x", GitRepo: true, WorktreeOf: "/repo"}
	sel := hdsSel{
		Host:  &herdr.Host{ID: herdr.LocalHostID},
		Store: store,
		State: herdr.State{Connected: true, Live: true, HerdrOnline: true, Available: herdr.AvailYes, Snapshot: herdr.Snapshot{Workspaces: []herdr.Workspace{ws}}},
	}

	// Strictly gated: none of the 6 existing styles trigger repo mode or dialogs.
	for _, other := range []string{hdsWsFilter, hdsWsChips, hdsWsCards, hdsWsDeck, hdsWsDropdown, hdsWsTree} {
		a.hdsSetWsStyle(other)
		if a.hdsRepoOn() {
			t.Fatalf("style %q: hdsRepoOn() = true, want false", other)
		}
		a.hdsOpenRepoWorktree(sel, &ws, "", "", "")
		if a.hds.repoWt.open {
			t.Fatalf("style %q: hdsOpenRepoWorktree opened dialog when hdsRepoOn() is false", other)
		}
		a.hdsOpenRepoRemove(sel, ws)
		if a.hds.repoRm.open {
			t.Fatalf("style %q: hdsOpenRepoRemove opened dialog when hdsRepoOn() is false", other)
		}
	}

	// Enabling hdsWsRepo persists via alma.herdr.workspaceStyle and activates hdsRepoOn().
	a.hdsSetWsStyle(hdsWsRepo)
	if !a.hdsRepoOn() {
		t.Fatal("hdsRepoOn() = false after hdsSetWsStyle(hdsWsRepo)")
	}
	var saved string
	artPrefGet(hdsWsStylePref, &saved)
	if saved != hdsWsRepo {
		t.Fatalf("saved pref %q = %q, want %q", hdsWsStylePref, saved, hdsWsRepo)
	}
}

type hdsRepoRig struct {
	a   *App
	tt  *ui.Tester
	sel hdsSel
}

func newHdsRepoRig(t *testing.T, snap herdr.Snapshot, gitStatus map[string]herdr.RepoGitStatus, dark bool) *hdsRepoRig {
	t.Helper()
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	store := herdr.NewStore(&herdr.Backend{HostID: herdr.LocalHostID})
	r := &hdsRepoRig{}
	r.a, _ = tlApp(4, 0)
	r.a.hds.foldedRead = true
	r.a.hds.wsStyle = hdsWsRepo
	if gitStatus != nil {
		r.a.hds.repo.status = map[string]*hdsRepoHostStatus{
			herdr.LocalHostID: {
				byWs: gitStatus,
				at:   time.Now(),
				sig:  hdsRepoStatusSig(snap),
			},
		}
	}
	p := theme.Light()
	if dark {
		p = theme.Dark()
	}
	r.sel = hdsSel{
		Host:     &herdr.Host{ID: herdr.LocalHostID},
		Store:    store,
		Activity: herdr.NewActivity(store, nil),
		State: herdr.State{
			Connected:   true,
			Live:        true,
			HerdrOnline: true,
			Available:   herdr.AvailYes,
			Snapshot:    snap,
			Seq:         1,
		},
	}
	r.tt = ui.NewTester(func(c *ui.Context) {
		r.a.ux3Begin()
		ui.Column(c).Size(280, 720).Background(p.Sidebar).Children(func() {
			r.a.hdsNav(c, p, r.sel)
			r.a.hdsCtxMenuView(c, p, r.sel)
			r.a.hdsRepoWtDialog(c, p, r.sel)
			r.a.hdsRepoRmDialog(c, p, r.sel)
		})
	}, 280, 720)
	r.tt.SetScale(2)
	r.tt.SetDark(dark)
	r.settle()
	return r
}

func (r *hdsRepoRig) settle() {
	for range 6 {
		r.tt.Frame()
	}
	r.tt.Advance(time.Second)
	r.tt.Frame()
}

func (r *hdsRepoRig) order(want ...string) []string {
	var out []string
	for _, s := range r.tt.Texts() {
		if slices.Contains(want, s) && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func TestHdsRepoHierarchyVirtualParentAndFolding(t *testing.T) {
	snap := herdr.Snapshot{
		Workspaces: []herdr.Workspace{
			{ID: "w1", Label: "alma", Folder: "/Users/me/code/alma", GitRepo: true},
			{ID: "w2", Label: "feat/auth", Folder: "/Users/me/.herdr/worktrees/alma/feat-auth", GitRepo: true, WorktreeOf: "/Users/me/code/alma"},
			{ID: "w3", Label: "fix/ui", Folder: "/Users/me/.herdr/worktrees/alma/fix-ui", GitRepo: true, WorktreeOf: "/Users/me/code/alma"},
			// Virtual repo parent: worktree is open without main checkout open.
			{ID: "w4", Label: "spike", Folder: "/Users/me/.herdr/worktrees/herdr-app/spike", GitRepo: true, WorktreeOf: "/Users/me/code/herdr-app"},
			// Standalone non-git workspace.
			{ID: "w5", Label: "notes", Folder: "/Users/me/notes"},
		},
		Tabs: []herdr.Tab{
			{ID: "t1", WorkspaceID: "w1", Label: "Release checklist", AgentStatus: herdr.StatusIdle},
			{ID: "t2", WorkspaceID: "w2", Label: "OAuth callback", AgentStatus: herdr.StatusWorking},
			{ID: "t3", WorkspaceID: "w3", Label: "Fix padding", AgentStatus: herdr.StatusIdle},
			{ID: "t4", WorkspaceID: "w4", Label: "Try new sidebar", AgentStatus: herdr.StatusIdle},
			{ID: "t5", WorkspaceID: "w5", Label: "Weekly notes", AgentStatus: herdr.StatusIdle},
		},
		Panes: []herdr.Pane{
			{ID: "hc:t1", TabID: "t1", WorkspaceID: "w1", Cwd: "/Users/me/code/alma", Agent: "codex", AgentStatus: herdr.StatusIdle, Title: "Release checklist"},
			{ID: "hc:t2", TabID: "t2", WorkspaceID: "w2", Cwd: "/Users/me/.herdr/worktrees/alma/feat-auth", Agent: "claude", AgentStatus: herdr.StatusWorking, Title: "OAuth callback"},
			{ID: "hc:t3", TabID: "t3", WorkspaceID: "w3", Cwd: "/Users/me/.herdr/worktrees/alma/fix-ui", Agent: "codex", AgentStatus: herdr.StatusIdle, Title: "Fix padding"},
			{ID: "hc:t4", TabID: "t4", WorkspaceID: "w4", Cwd: "/Users/me/.herdr/worktrees/herdr-app/spike", Agent: "codex", AgentStatus: herdr.StatusIdle, Title: "Try new sidebar"},
			{ID: "hc:t5", TabID: "t5", WorkspaceID: "w5", Cwd: "/Users/me/notes", Agent: "codex", AgentStatus: herdr.StatusIdle, Title: "Weekly notes"},
		},
	}
	gitInfo := map[string]herdr.RepoGitStatus{
		"w1": {WorkspaceID: "w1", RepoName: "alma", MainPath: "/Users/me/code/alma", Branch: "main", Ahead: 2, GitRepo: true},
		"w2": {WorkspaceID: "w2", RepoName: "alma", MainPath: "/Users/me/code/alma", Branch: "feat/auth", Ahead: 1, Behind: 3, Linked: true, GitRepo: true},
		"w3": {WorkspaceID: "w3", RepoName: "alma", MainPath: "/Users/me/code/alma", Branch: "fix/ui", Linked: true, GitRepo: true},
		"w4": {WorkspaceID: "w4", RepoName: "herdr-app", MainPath: "/Users/me/code/herdr-app", Branch: "spike", Linked: true, GitRepo: true},
	}

	r := newHdsRepoRig(t, snap, gitInfo, false)

	// Verify Repo -> Main conversations -> Worktrees -> Virtual repo -> Standalone order.
	wantOrder := []string{
		"alma", "Release checklist", "feat/auth", "OAuth callback", "fix/ui", "Fix padding",
		"herdr-app", "Open main checkout", "spike", "Try new sidebar",
		"notes", "Weekly notes",
	}
	if got := r.order(wantOrder...); !slices.Equal(got, wantOrder) {
		t.Fatalf("repo hierarchy order =\n%q\nwant\n%q", got, wantOrder)
	}
	// Verify git tails are rendered and ├─ / └─ connectors are omitted.
	for _, want := range []string{"↑2", "↑1", "↓3"} {
		if !r.tt.HasText(want) {
			t.Errorf("missing expected text %q in %q", want, r.tt.Texts())
		}
	}
	for _, unwanted := range []string{"├─", "└─"} {
		if r.tt.HasText(unwanted) {
			t.Errorf("unexpected tree connector %q in %q", unwanted, r.tt.Texts())
		}
	}
	// No workspace filter bar should appear in Repositories style.
	if r.tt.HasText("All workspaces") {
		t.Error("workspace filter bar appeared in Repositories style")
	}

	// Folding repo "alma" hides its main conversations and worktrees and persists fold state.
	if err := r.tt.Click("alma"); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if r.tt.HasText("Release checklist") || r.tt.HasText("feat/auth") || r.tt.HasText("Fix padding") {
		t.Fatalf("folded alma still shows children: %q", r.tt.Texts())
	}
	if !r.tt.HasText("3") {
		t.Errorf("folded alma should show total count 3, got texts: %q", r.tt.Texts())
	}
	var kept []string
	artPrefGet(hdsRepoFoldPref, &kept)
	if len(kept) != 1 || !strings.Contains(kept[0], "alma") {
		t.Errorf("persisted fold pref = %q, want alma entry", kept)
	}

	// Navigating to a conversation inside a folded repo auto-expands it.
	r.a.navigate(herdr.PaneRoute(herdr.LocalHostID, "hc:t5"))
	r.settle()
	if r.tt.HasText("Fix padding") {
		t.Error("navigating to unrelated workspace expanded alma")
	}
	r.a.navigate(herdr.PaneRoute(herdr.LocalHostID, "hc:t3"))
	r.settle()
	if !r.tt.HasText("Fix padding") {
		t.Fatalf("navigating to t3 did not expand folded alma: %q", r.tt.Texts())
	}
}

func TestHdsRepoMultiMachineGrouping(t *testing.T) {
	snap := herdr.Snapshot{
		Workspaces: []herdr.Workspace{
			{ID: "w1", Label: "alma", Folder: "/Users/me/alma", GitRepo: true},
			{ID: "w2", Label: "backend", Folder: "/srv/backend", GitRepo: true, Machine: "devbox"},
		},
		Tabs: []herdr.Tab{
			{ID: "t1", WorkspaceID: "w1", Label: "Local chat", AgentStatus: herdr.StatusIdle},
			{ID: "t2", WorkspaceID: "w2", Label: "Remote chat", AgentStatus: herdr.StatusIdle},
		},
		Panes: []herdr.Pane{
			{ID: "hc:t1", TabID: "t1", WorkspaceID: "w1", Cwd: "/Users/me/alma", Agent: "codex", Title: "Local chat"},
			{ID: "hc:t2", TabID: "t2", WorkspaceID: "w2", Cwd: "/srv/backend", Agent: "codex", Title: "Remote chat"},
		},
	}
	r := newHdsRepoRig(t, snap, nil, true)
	want := []string{"This computer", "alma", "Local chat", "devbox", "backend", "Remote chat"}
	if got := r.order(want...); !slices.Equal(got, want) {
		t.Fatalf("multi-machine order =\n%q\nwant\n%q", got, want)
	}
}

func TestHdsRepoWorktreeDialog4SourcesAndFilter(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))

	var mu sync.Mutex
	var createReqs []herdr.WorktreeCreateRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/api/herdr/worktrees/sources":
			fetchErr := ""
			if req.URL.Query().Get("fetch") == "1" {
				fetchErr = "could not reach origin"
			}
			_ = json.NewEncoder(w).Encode(herdr.WorktreeSources{
				Repo:          "alma",
				Main:          "/Users/me/code/alma",
				Top:           "/Users/me/code/alma",
				Linked:        false,
				WorktreesRoot: "/Users/me/.herdr/worktrees",
				Worktrees: []herdr.WorktreeCheckout{
					{Path: "/Users/me/code/alma", Branch: "main", Main: true, Here: true, Workspace: "w1", At: time.Now().Unix() - 120},
					{Path: "/Users/me/.herdr/worktrees/alma/feat-ui", Branch: "feat/ui", Workspace: "", At: time.Now().Unix() - 3600},
				},
				Local: []herdr.LocalBranch{
					{Name: "main", At: time.Now().Unix() - 120, CheckedOutPath: "/Users/me/code/alma", Workspace: "w1"},
					{Name: "feat/local-only", At: time.Now().Unix() - 600},
				},
				Remote: []herdr.RemoteBranch{
					{Full: "origin/feat/remote-a", Remote: "origin", Short: "feat/remote-a", At: time.Now().Unix() - 300},
					{Full: "origin/fix/bug-42", Remote: "origin", Short: "fix/bug-42", At: time.Now().Unix() - 900, CheckedOutPath: "/Users/me/code/alma", Workspace: "w1"},
				},
				FetchError: fetchErr,
			})
		case "/api/herdr/worktrees/create":
			var body herdr.WorktreeCreateRequest
			_ = json.NewDecoder(req.Body).Decode(&body)
			mu.Lock()
			createReqs = append(createReqs, body)
			mu.Unlock()
			if body.Source == herdr.WorktreeSourceNew && body.Branch == "main" {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": "branch_exists", "message": "branch exists"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(herdr.WorktreeCreateResult{
				OK:        true,
				Path:      "/Users/me/code/alma",
				Branch:    body.Branch,
				Workspace: "w1",
				Existing:  true,
			})
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()

	// Pure filter helper tests.
	if got := hdsRepoFilterLocal([]herdr.LocalBranch{{Name: "main"}, {Name: "feat/auth"}}, "AUTH"); len(got) != 1 || got[0].Name != "feat/auth" {
		t.Fatalf("hdsRepoFilterLocal = %+v", got)
	}
	if got := hdsRepoFilterRemote([]herdr.RemoteBranch{{Full: "origin/feat/a", Short: "feat/a"}, {Full: "origin/fix/b", Short: "fix/b"}}, "fix"); len(got) != 1 || got[0].Short != "fix/b" {
		t.Fatalf("hdsRepoFilterRemote = %+v", got)
	}
	if got := hdsRepoFilterOpen([]herdr.WorktreeCheckout{{Branch: "main", Path: "/a/alma"}, {Branch: "feat/x", Path: "/wt/x"}}, "/wt/"); len(got) != 1 || got[0].Branch != "feat/x" {
		t.Fatalf("hdsRepoFilterOpen = %+v", got)
	}

	ws := herdr.Workspace{ID: "w1", Label: "alma", Folder: "/Users/me/code/alma", GitRepo: true}
	snap := herdr.Snapshot{Workspaces: []herdr.Workspace{ws}}
	store := herdr.NewStore(&herdr.Backend{HostID: herdr.LocalHostID, Base: srv.URL, HTTP: srv.Client()})
	a, _ := tlApp(2, 0)
	a.hds.foldedRead = true
	a.hds.wsStyle = hdsWsRepo
	sel := hdsSel{
		Host:     &herdr.Host{ID: herdr.LocalHostID},
		Store:    store,
		Activity: herdr.NewActivity(store, nil),
		State:    herdr.State{Connected: true, Live: true, HerdrOnline: true, Available: herdr.AvailYes, Snapshot: snap},
	}

	// Open defaulting to Remote when source == "".
	a.hdsOpenRepoWorktree(sel, &ws, "", "", "")
	if a.hds.repoWt.source != herdr.WorktreeSourceRemote {
		t.Fatalf("default source = %q, want %q", a.hds.repoWt.source, herdr.WorktreeSourceRemote)
	}

	// Wait for fast load + async fetch to finish.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if a.hds.repoWt.data != nil && !a.hds.repoWt.fetching {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.hds.repoWt.data == nil {
		t.Fatal("worktree sources did not load")
	}
	if a.hds.repoWt.fetchErr != "could not reach origin" {
		t.Fatalf("fetchErr = %q, want non-fatal fetch error", a.hds.repoWt.fetchErr)
	}

	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Size(640, 560).Children(func() {
			a.hdsRepoWtDialog(c, p, sel)
		})
	}, 640, 560)
	settle := func() {
		for range 5 {
			tt.Frame()
		}
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
	}
	settle()

	// Remote tab renders remote branches, open badge, and non-fatal fetch error banner.
	for _, want := range []string{"New worktree of alma", "New", "Local", "Remote", "Open", "origin/feat/remote-a", "origin/fix/bug-42", "open"} {
		if !tt.HasText(want) {
			t.Errorf("Remote tab missing %q in %q", want, tt.Texts())
		}
	}
	if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, "could not reach origin") }) {
		t.Errorf("Remote tab missing non-fatal fetch error banner in %q", tt.Texts())
	}

	// Preserve per-tab queries while switching tabs.
	a.hds.repoWt.query[herdr.WorktreeSourceRemote] = "bug"
	a.hds.repoWt.selectSource(herdr.WorktreeSourceLocal)
	settle()
	if !tt.HasText("feat/local-only") {
		t.Errorf("Local tab missing feat/local-only in %q", tt.Texts())
	}
	a.hds.repoWt.selectSource(herdr.WorktreeSourceOpen)
	settle()
	if !tt.HasText("main checkout") || !tt.HasText("feat/ui") {
		t.Errorf("Open tab missing expected entries in %q", tt.Texts())
	}
	a.hds.repoWt.selectSource(herdr.WorktreeSourceRemote)
	if a.hds.repoWt.query[herdr.WorktreeSourceRemote] != "bug" {
		t.Fatalf("remote query was lost on tab switch: %q", a.hds.repoWt.query[herdr.WorktreeSourceRemote])
	}

	// Switching to New and trying an existing branch shows branch_exists error without closing.
	a.hds.repoWt.selectSource(herdr.WorktreeSourceNew)
	a.hds.repoWt.query[herdr.WorktreeSourceNew] = "main"
	a.hdsRepoWtRun(sel, herdr.WorktreeCreateRequest{Workspace: ws.ID, Source: herdr.WorktreeSourceNew, Branch: "main"})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !a.hds.repoWt.busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !a.hds.repoWt.open {
		t.Fatal("dialog closed on branch_exists error")
	}
	if !strings.Contains(a.hds.repoWt.err, "main") {
		t.Fatalf("branch_exists error = %q, want mention of main", a.hds.repoWt.err)
	}

	// Stale workspace ID on Open tab (closed after sources loaded) must fall through to CreateWorktree.
	a.hds.repoWt.data.Worktrees = []herdr.WorktreeCheckout{
		{Path: "/Users/me/.herdr/worktrees/alma/stale", Branch: "feat/stale", Workspace: "w-closed"},
	}
	a.hds.repoWt.selectSource(herdr.WorktreeSourceOpen)
	a.hds.repoWt.query[herdr.WorktreeSourceOpen] = ""
	a.hds.repoWt.at = 0
	settle()
	mu.Lock()
	beforeCount := len(createReqs)
	mu.Unlock()
	if err := tt.Click("feat/stale"); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(createReqs)
		mu.Unlock()
		if n > beforeCount && !a.hds.repoWt.busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if len(createReqs) <= beforeCount || createReqs[len(createReqs)-1].Source != herdr.WorktreeSourceOpen || createReqs[len(createReqs)-1].Path != "/Users/me/.herdr/worktrees/alma/stale" {
		mu.Unlock()
		t.Fatalf("stale Open workspace should fall through to CreateWorktree, got %+v", createReqs)
	}
	mu.Unlock()
}

func TestHdsRepoRemoveDialogStateMachine(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))

	var mu sync.Mutex
	var gotRemovePayload map[string]any
	var gotDeleteBranch herdr.DeleteBranchRequest
	removeCalled := false
	deleteBranchCalled := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/api/herdr/worktrees/remove-info":
			_ = json.NewEncoder(w).Encode(herdr.WorktreeRemoveInfo{
				Repo:               "alma",
				Main:               "/Users/me/code/alma",
				Top:                "/Users/me/.herdr/worktrees/alma/feat-unmerged",
				Linked:             true,
				Branch:             "feat/unmerged",
				Dirty:              true,
				UnpushedSubmodules: []string{"sub-mod"},
			})
		case "/api/herdr/worktrees/remove":
			var body map[string]any
			_ = json.NewDecoder(req.Body).Decode(&body)
			mu.Lock()
			gotRemovePayload = body
			removeCalled = true
			mu.Unlock()
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"code":    "branch_unmerged",
					"message": "error: the branch 'feat/unmerged' is not fully merged",
				},
				"worktree_removed": true,
				"path":             "/Users/me/.herdr/worktrees/alma/feat-unmerged",
				"branch":           "feat/unmerged",
				"main":             "/Users/me/code/alma",
			})
		case "/api/herdr/worktrees/delete-branch":
			var body herdr.DeleteBranchRequest
			_ = json.NewDecoder(req.Body).Decode(&body)
			mu.Lock()
			gotDeleteBranch = body
			deleteBranchCalled = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "branch": body.Branch})
		default:
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()

	ws := herdr.Workspace{ID: "w2", Label: "feat/unmerged", Folder: "/Users/me/.herdr/worktrees/alma/feat-unmerged", GitRepo: true, WorktreeOf: "/Users/me/code/alma"}
	store := herdr.NewStore(&herdr.Backend{HostID: herdr.LocalHostID, Base: srv.URL, HTTP: srv.Client()})
	a, _ := tlApp(2, 0)
	a.hds.foldedRead = true
	a.hds.wsStyle = hdsWsRepo
	sel := hdsSel{
		Host:  &herdr.Host{ID: herdr.LocalHostID},
		Store: store,
		State: herdr.State{Connected: true, Live: true, HerdrOnline: true, Available: herdr.AvailYes, Snapshot: herdr.Snapshot{Workspaces: []herdr.Workspace{ws}}},
	}

	a.hdsOpenRepoRemove(sel, ws)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !a.hds.repoRm.loading {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !a.hds.repoRm.deleteBranch {
		t.Fatal("deleteBranch should default to true for non-detached branch")
	}

	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Size(520, 420).Children(func() {
			a.hdsRepoRmDialog(c, p, sel)
		})
	}, 520, 420)
	settle := func() {
		for range 5 {
			tt.Frame()
		}
		tt.Advance(300 * time.Millisecond)
		tt.Frame()
	}
	settle()

	// Step 1 renders checkbox, dirty warning, and submodule unpushed warning.
	for _, want := range []string{"Delete local branch feat/unmerged", "uncommitted changes", "sub-mod"} {
		if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, want) }) {
			t.Errorf("Step 1 remove dialog missing %q in %q", want, tt.Texts())
		}
	}

	// Execute Step 1 -> backend removes worktree and returns branch_unmerged.
	a.hdsRepoRmExecute(sel)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !a.hds.repoRm.busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if !removeCalled {
		mu.Unlock()
		t.Fatal("expected POST /api/herdr/worktrees/remove")
	}
	if gotRemovePayload["delete_branch"] != true || gotRemovePayload["archive_agy"] != true || gotRemovePayload["force"] != true {
		mu.Unlock()
		t.Fatalf("unexpected remove payload: %+v", gotRemovePayload)
	}
	mu.Unlock()

	if !a.hds.repoRm.open || a.hds.repoRm.branchRefused != "feat/unmerged" {
		t.Fatalf("expected Step 2 branchRefused state, got open=%v refused=%q", a.hds.repoRm.open, a.hds.repoRm.branchRefused)
	}
	settle()

	// Step 2 renders git's stderr, force-delete prompt, Delete anyway, and Keep branch.
	for _, want := range []string{"not fully merged", "Delete local branch feat/unmerged anyway?", "Delete anyway", "Keep branch"} {
		if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, want) }) {
			t.Errorf("Step 2 remove dialog missing %q in %q", want, tt.Texts())
		}
	}

	// Confirm Step 2 (-D) -> calls /api/herdr/worktrees/delete-branch with force=true and closes dialog.
	a.hdsRepoRmForceDeleteBranch(sel)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !a.hds.repoRm.busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if !deleteBranchCalled || !gotDeleteBranch.Force || gotDeleteBranch.Branch != "feat/unmerged" || gotDeleteBranch.Main != "/Users/me/code/alma" {
		mu.Unlock()
		t.Fatalf("unexpected delete-branch request: called=%v req=%+v", deleteBranchCalled, gotDeleteBranch)
	}
	mu.Unlock()
	if a.hds.repoRm.open {
		t.Fatal("dialog should close after force branch deletion succeeds")
	}

	// Also verify detached HEAD from server sets deleteBranch == false.
	srvDetached := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(herdr.WorktreeRemoveInfo{
			Repo:   "alma",
			Main:   "/Users/me/code/alma",
			Top:    "/Users/me/.herdr/worktrees/alma/detached",
			Linked: true,
			Branch: "",
		})
	}))
	defer srvDetached.Close()
	selDetached := sel
	selDetached.Store = herdr.NewStore(&herdr.Backend{HostID: herdr.LocalHostID, Base: srvDetached.URL, HTTP: srvDetached.Client()})
	a.hdsOpenRepoRemove(selDetached, ws)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !a.hds.repoRm.loading {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.hds.repoRm.deleteBranch {
		t.Fatal("detached HEAD should default deleteBranch to false")
	}

	// Detached HEAD 409 "detached" refusal arms forceNext so retry sends force=true.
	a.hds.repoRm.applyRemoveError(&herdr.WorktreeActionError{Code: "detached", Message: "detached commits"})
	if !a.hds.repoRm.forceNext {
		t.Fatal("applyRemoveError(detached) should set forceNext = true")
	}
	a.hds.repoRm.info.Dirty = false
	a.hds.repoRm.info.UnpushedSubmodules = nil
	mu.Lock()
	gotRemovePayload = nil
	mu.Unlock()
	a.hdsRepoRmExecute(sel)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !a.hds.repoRm.busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if gotRemovePayload["force"] != true {
		mu.Unlock()
		t.Fatalf("retry after detached refusal did not send force=true: %+v", gotRemovePayload)
	}
	mu.Unlock()
}

// TestHdsRepoFilterMenuZhHerdrOnly verifies the exact Herdr-only + Chinese +
// Tree starting configuration: the Filter icon opens the Group and sort
// submenu with all 7 workspace styles (including 仓库 / Repositories), and
// picking 仓库 switches to the Repository-Worktree hierarchy with a header
// and Open repository… button while preserving upstream behavior for Tree.
func TestHdsRepoFilterMenuZhHerdrOnly(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	prevLang := i18n.Language()
	i18n.SetLanguage("zh")
	t.Cleanup(func() { i18n.SetLanguage(prevLang) })

	snap := herdr.Snapshot{
		Workspaces: []herdr.Workspace{
			{ID: "w1", Label: "dip-agent", Folder: "/Users/admin/project/dw/dip-agent", GitRepo: true},
			{ID: "w2", Label: "feature-606-galaxy-go-sdk", Folder: "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk", GitRepo: true, WorktreeOf: "/Users/admin/project/dw/dip-agent"},
			{ID: "w3", Label: "index-platform-backend", Folder: "/Users/admin/project/dw/index-platform-backend", GitRepo: true},
			{ID: "w4", Label: "dip-next", Folder: "/Users/admin/project/dw/dip-next", GitRepo: true},
		},
		Tabs: []herdr.Tab{
			{ID: "t1", WorkspaceID: "w1", Label: "Q4 OKR Self-Evaluation", AgentStatus: herdr.StatusIdle},
			{ID: "t2", WorkspaceID: "w2", Label: "Diff perf", AgentStatus: herdr.StatusIdle},
			{ID: "t3", WorkspaceID: "w3", Label: "admin@DW-F", AgentStatus: herdr.StatusIdle},
			{ID: "t4", WorkspaceID: "w4", Label: "admin@DW-F", AgentStatus: herdr.StatusIdle},
		},
		Panes: []herdr.Pane{
			{ID: "hc:t1", TabID: "t1", WorkspaceID: "w1", Cwd: "/Users/admin/project/dw/dip-agent", Agent: "agy", Title: "Q4 OKR Self-Evaluation"},
			{ID: "hc:t2", TabID: "t2", WorkspaceID: "w2", Cwd: "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk", Agent: "agy", Title: "Diff perf"},
			{ID: "hc:t3", TabID: "t3", WorkspaceID: "w3", Cwd: "/Users/admin/project/dw/index-platform-backend", Agent: "codex", Title: "admin@DW-F"},
			{ID: "hc:t4", TabID: "t4", WorkspaceID: "w4", Cwd: "/Users/admin/project/dw/dip-next", Agent: "codex", Title: "admin@DW-F"},
		},
	}

	store := herdr.NewStore(&herdr.Backend{HostID: herdr.LocalHostID})
	a, _ := tlApp(2, 0)
	a.hds.foldedRead = true
	a.hds.wsStyle = hdsWsTree
	a.hds.reg = herdr.NewRegistry("", nil, hdsPrefs{})
	a.settingsTree = map[string]any{"general": map[string]any{"almaEnabled": false, "herdrEnabled": true}}
	a.navigate("/agents")
	a.hds.repo.status = map[string]*hdsRepoHostStatus{
		herdr.LocalHostID: {
			byWs: map[string]herdr.RepoGitStatus{
				"w1": {WorkspaceID: "w1", RepoName: "dip-agent", MainPath: "/Users/admin/project/dw/dip-agent", Branch: "release-606", GitRepo: true},
				"w2": {WorkspaceID: "w2", RepoName: "dip-agent", MainPath: "/Users/admin/project/dw/dip-agent", Branch: "feature-606-galaxy-go-sdk", Linked: true, GitRepo: true},
				"w3": {WorkspaceID: "w3", RepoName: "index-platform-backend", MainPath: "/Users/admin/project/dw/index-platform-backend", Branch: "release-608", Ahead: 77, Behind: 13, GitRepo: true},
				"w4": {WorkspaceID: "w4", RepoName: "dip-next", MainPath: "/Users/admin/project/dw/dip-next", Branch: "master", Behind: 411, GitRepo: true},
			},
			at:  time.Now(),
			sig: hdsRepoStatusSig(snap),
		},
	}

	sel := hdsSel{
		Reg:      a.hds.reg,
		Host:     &herdr.Host{ID: herdr.LocalHostID},
		Store:    store,
		Activity: herdr.NewActivity(store, nil),
		State:    herdr.State{Connected: true, Live: true, HerdrOnline: true, Available: herdr.AvailYes, Snapshot: snap, Seq: 1},
	}

	p := theme.Light()
	tt := ui.NewTester(func(c *ui.Context) {
		a.ux3Begin()
		ui.Box(c).Size(1246, 800).Background(p.Background).Children(func() {
			ui.Column(c.Key("sb")).Absolute().Left(8).Top(8).Bottom(8).Width(256).Background(p.Card).Border(1, p.CardEdge).Children(func() {
				ui.Box(c).Height(39).Shrink(0)
				a.hdsToggle(c, p, 0)
				a.hdsNav(c, p, sel)
				a.hdsSettingsFooter(c, p, sel)
			})
		})
	}, 1246, 800)
	settle := func() {
		for range 6 {
			tt.Frame()
		}
		tt.Advance(500 * time.Millisecond)
		tt.Frame()
	}
	settle()

	// Tree mode must not render the Repo / Worktree toggle header.
	if tt.HasText("打开仓库…") || tt.HasText("仓库 / Worktree") {
		t.Fatalf("Tree mode unexpectedly rendered Repo toggle header: %q", tt.Texts())
	}

	// Filter button opens Group and sort submenu with all 7 workspace styles.
	if err := tt.Click("筛选"); err != nil {
		t.Fatalf("click 筛选: %v (texts=%q)", err, tt.Texts())
	}
	settle()
	r, ok := tt.Find("分组与排序")
	if !ok {
		t.Fatalf("missing 分组与排序 in Filter menu: %q", tt.Texts())
	}
	tt.Move(r.X+r.W/2, r.Y+r.H/2)
	settle()
	for _, lbl := range []string{"工作区样式", "筛选图标", "标签", "卡片", "牌堆", "下拉框", "树状", "仓库 / Worktree"} {
		if !tt.HasText(lbl) {
			t.Fatalf("missing style item %q in submenu: %q", lbl, tt.Texts())
		}
	}

	// Pick 仓库 / Worktree -> switches to hdsWsRepo, persists pref, renders Repo header & hierarchy.
	if err := tt.Click("仓库 / Worktree"); err != nil {
		t.Fatalf("click 仓库 / Worktree: %v", err)
	}
	settle()
	if !a.hdsRepoOn() {
		t.Fatalf("expected hdsRepoOn() == true, got wsStyle=%q", a.hds.wsStyle)
	}
	var saved string
	artPrefGet(hdsWsStylePref, &saved)
	if saved != hdsWsRepo {
		t.Fatalf("saved pref = %q, want %q", saved, hdsWsRepo)
	}
	for _, want := range []string{"仓库 / Worktree", "dip-agent", "release-606", "feature-606-galaxy-go-sdk", "↑77", "↓13", "↓411"} {
		if !tt.HasText(want) {
			t.Errorf("Repo view missing %q in %q", want, tt.Texts())
		}
	}
	for _, unwanted := range []string{"├─", "└─"} {
		if tt.HasText(unwanted) {
			t.Errorf("Repo view still renders connector %q in %q", unwanted, tt.Texts())
		}
	}
	// In Repo mode, the Filter menu offers 打开仓库….
	if err := tt.Click("筛选"); err != nil {
		t.Fatalf("click 筛选 in repo mode: %v", err)
	}
	settle()
	if !tt.HasText("打开仓库…") {
		t.Errorf("Repo filter menu missing 打开仓库… in %q", tt.Texts())
	}
	// And hdsRepoToggleHead renders the Open repository… + button when sel.Store != nil.
	ttHead := ui.NewTester(func(c *ui.Context) {
		ui.Row(c).Size(240, 32).Children(func() {
			a.hdsRepoToggleHead(c, p, sel)
		})
	}, 240, 32)
	ttHead.Frame()
	if !ttHead.HasText("打开仓库…") {
		t.Errorf("hdsRepoToggleHead missing 打开仓库… button in %q", ttHead.Texts())
	}
}

// TestHdsRepoTerminalTabIcon verifies that non-agent shell/terminal tabs render
// a terminal icon ONLY when hdsRepoOn() is active, and remain unchanged in
// Alma's other 6 workspace styles.
func TestHdsRepoTerminalTabIcon(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	prevLang := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(prevLang) })

	snap := herdr.Snapshot{
		Workspaces: []herdr.Workspace{
			{ID: "w1", Label: "dip-agent", Folder: "/Users/me/code/dip-agent", GitRepo: true},
			{ID: "w2", Label: "feat/sdk", Folder: "/Users/me/.herdr/worktrees/dip-agent/feat-sdk", GitRepo: true, WorktreeOf: "/Users/me/code/dip-agent"},
		},
		Tabs: []herdr.Tab{
			{ID: "t1", WorkspaceID: "w1", Label: "Agent chat", AgentStatus: herdr.StatusIdle},
			{ID: "t2", WorkspaceID: "w1", Label: "main-shell"},
			{ID: "t3", WorkspaceID: "w2", Label: "git log --stat"},
		},
		Panes: []herdr.Pane{
			{ID: "hc:t1", TabID: "t1", WorkspaceID: "w1", Cwd: "/Users/me/code/dip-agent", Agent: "agy", Title: "Agent chat"},
			{ID: "hc:t2", TabID: "t2", WorkspaceID: "w1", Cwd: "/Users/me/code/dip-agent", Agent: "", Title: "main-shell"},
			{ID: "hc:t3", TabID: "t3", WorkspaceID: "w2", Cwd: "/Users/me/.herdr/worktrees/dip-agent/feat-sdk", Agent: "", Title: "git log --stat"},
		},
	}

	// In hdsWsRepo, both main-repo and worktree terminal tabs render the Terminal mark.
	r := newHdsRepoRig(t, snap, nil, true)
	termRects := r.tt.FindAll("Terminal")
	if len(termRects) != 2 {
		t.Fatalf("hdsWsRepo: expected 2 Terminal marks (main + worktree shell tabs), got %d (%v) in %q", len(termRects), termRects, r.tt.Texts())
	}

	// In other styles (Tree and Filter), terminal tabs keep their exact original rendering (no Terminal icon).
	for _, style := range []string{hdsWsTree, hdsWsFilter} {
		r.a.hds.wsStyle = style
		r.settle()
		if got := r.tt.FindAll("Terminal"); len(got) != 0 {
			t.Fatalf("style %q: unexpected Terminal marks %v in %q", style, got, r.tt.Texts())
		}
	}
}
