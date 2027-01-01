//go:build e2e

package app

// End-to-end rendered + real-interaction verification for the optional
// "Repo / Worktree" (hdsWsRepo) workspace style, worktree dialogs, and strict
// isolation from Alma's existing 6 workspace styles.

import (
	"bytes"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
)

func saveRepoE2EShot(t *testing.T, tt *ui.Tester, filename string) {
	t.Helper()
	dir := os.Getenv("ALMA_E2E_SHOT_DIR")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, tt.Image()); err != nil {
		t.Fatalf("encode %s: %v", filename, err)
	}
	out := filepath.Join(dir, filename)
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write %s: %v", out, err)
	}
	t.Logf("saved e2e shot: %s", out)
}

func hdRepoE2EFakeServer(t *testing.T) (*httptest.Server, *sync.Mutex, *bool) {
	t.Helper()
	var mu sync.Mutex
	removeCalled := false
	now := time.Now()
	nowMs := now.UnixMilli()

	snapshot := map[string]any{
		"workspaces": []any{
			map[string]any{"workspace_id": "w1", "label": "dip-agent", "folder": "/Users/admin/project/dw/dip-agent", "git_repo": true, "tab_count": 2},
			map[string]any{"workspace_id": "w2", "label": "feature-606-galaxy-go-sdk", "folder": "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk", "git_repo": true, "worktree_of": "/Users/admin/project/dw/dip-agent", "tab_count": 2},
			map[string]any{"workspace_id": "w3", "label": "feature-cgo-sample", "folder": "/Users/admin/.herdr/worktrees/dip-agent/feature-cgo-sample", "git_repo": true, "worktree_of": "/Users/admin/project/dw/dip-agent", "tab_count": 1},
			map[string]any{"workspace_id": "w4", "label": "feature-606-cgo-check", "folder": "/Users/admin/.herdr/worktrees/dip-agent/feature-606-cgo-check", "git_repo": true, "worktree_of": "/Users/admin/project/dw/dip-agent", "tab_count": 2},
			map[string]any{"workspace_id": "w5", "label": "index-platform-backend", "folder": "/Users/admin/project/dw/index-platform-backend", "git_repo": true, "tab_count": 1},
			map[string]any{"workspace_id": "w6", "label": "spike-ui", "folder": "/Users/admin/.herdr/worktrees/herdr-app/spike-ui", "git_repo": true, "worktree_of": "/Users/admin/project/opensource/fork/herdr-app", "tab_count": 1},
		},
		"tabs": []any{
			map[string]any{"tab_id": "t1", "workspace_id": "w1", "number": 1, "label": "Q4 OKR Self-Evaluation", "agent_status": "idle"},
			map[string]any{"tab_id": "t2", "workspace_id": "w1", "number": 2, "label": "admin@DW-FQY7", "agent_status": ""},
			map[string]any{"tab_id": "t3", "workspace_id": "w2", "number": 1, "label": "Optimize Diff Logic", "agent_status": "idle"},
			map[string]any{"tab_id": "t4", "workspace_id": "w2", "number": 2, "label": "admin@DW-FQY7", "agent_status": ""},
			map[string]any{"tab_id": "t5", "workspace_id": "w3", "number": 1, "label": "admin@DW-FQY7", "agent_status": ""},
			map[string]any{"tab_id": "t6", "workspace_id": "w4", "number": 1, "label": "PipelineDump Fix", "agent_status": "idle"},
			map[string]any{"tab_id": "t7", "workspace_id": "w4", "number": 2, "label": "git log --stat", "agent_status": ""},
			map[string]any{"tab_id": "t8", "workspace_id": "w5", "number": 1, "label": "admin@DW-FQY7", "agent_status": ""},
			map[string]any{"tab_id": "t9", "workspace_id": "w6", "number": 1, "label": "Worktree dialog spec", "agent_status": "idle"},
		},
		"panes": []any{
			map[string]any{"pane_id": "p1", "workspace_id": "w1", "tab_id": "t1", "cwd": "/Users/admin/project/dw/dip-agent", "agent": "agy", "agent_status": "idle", "sleeping": true, "terminal_title_stripped": "Q4 OKR Self-Evaluation", "last_active": nowMs - 86400_000, "agent_session": map[string]any{"agent": "agy", "kind": "id", "value": "s1"}},
			map[string]any{"pane_id": "p2", "workspace_id": "w1", "tab_id": "t2", "cwd": "/Users/admin/project/dw/dip-agent", "agent": "", "terminal_title_stripped": "admin@DW-FQY7", "last_active": nowMs - 600_000},
			map[string]any{"pane_id": "p3", "workspace_id": "w2", "tab_id": "t3", "cwd": "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk", "agent": "agy", "agent_status": "idle", "sleeping": true, "terminal_title_stripped": "Optimize Diff Logic", "last_active": nowMs - 172800_000, "agent_session": map[string]any{"agent": "agy", "kind": "id", "value": "s3"}},
			map[string]any{"pane_id": "p4", "workspace_id": "w2", "tab_id": "t4", "cwd": "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk", "agent": "", "terminal_title_stripped": "admin@DW-FQY7", "last_active": nowMs - 120_000},
			map[string]any{"pane_id": "p5", "workspace_id": "w3", "tab_id": "t5", "cwd": "/Users/admin/.herdr/worktrees/dip-agent/feature-cgo-sample", "agent": "", "terminal_title_stripped": "admin@DW-FQY7", "last_active": nowMs - 900_000},
			map[string]any{"pane_id": "p6", "workspace_id": "w4", "tab_id": "t6", "cwd": "/Users/admin/.herdr/worktrees/dip-agent/feature-606-cgo-check", "agent": "agy", "agent_status": "idle", "sleeping": true, "terminal_title_stripped": "PipelineDump Fix", "last_active": nowMs - 259200_000, "agent_session": map[string]any{"agent": "agy", "kind": "id", "value": "s6"}},
			map[string]any{"pane_id": "p7", "workspace_id": "w4", "tab_id": "t7", "cwd": "/Users/admin/.herdr/worktrees/dip-agent/feature-606-cgo-check", "agent": "", "terminal_title_stripped": "git log --stat", "last_active": nowMs - 300_000},
			map[string]any{"pane_id": "p8", "workspace_id": "w5", "tab_id": "t8", "cwd": "/Users/admin/project/dw/index-platform-backend", "agent": "", "terminal_title_stripped": "admin@DW-FQY7", "last_active": nowMs - 1200_000},
			map[string]any{"pane_id": "p9", "workspace_id": "w6", "tab_id": "t9", "cwd": "/Users/admin/.herdr/worktrees/herdr-app/spike-ui", "agent": "claude", "agent_status": "idle", "terminal_title_stripped": "Worktree dialog spec", "last_active": nowMs - 1800_000, "agent_session": map[string]any{"agent": "claude", "kind": "session", "value": "s9"}},
		},
	}

	js := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/herdr/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/info"):
			js(w, map[string]any{"online": true})
		case strings.HasSuffix(r.URL.Path, "/mutes"):
			js(w, map[string]any{"workspaces": []any{}, "tabs": []any{}})
		case strings.HasSuffix(r.URL.Path, "/worktrees/repo-status"):
			js(w, map[string]any{
				"statuses": map[string]any{
					"w1": map[string]any{"repo_name": "dip-agent", "main_path": "/Users/admin/project/dw/dip-agent", "top_path": "/Users/admin/project/dw/dip-agent", "linked": false, "git_branch": "release-606", "git_ahead": 0, "git_behind": 0},
					"w2": map[string]any{"repo_name": "dip-agent", "main_path": "/Users/admin/project/dw/dip-agent", "top_path": "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk", "linked": true, "git_branch": "feature-606-galaxy-go-sdk", "git_ahead": 2, "git_behind": 0},
					"w3": map[string]any{"repo_name": "dip-agent", "main_path": "/Users/admin/project/dw/dip-agent", "top_path": "/Users/admin/.herdr/worktrees/dip-agent/feature-cgo-sample", "linked": true, "git_branch": "feature-cgo-sample", "git_ahead": 0, "git_behind": 1},
					"w4": map[string]any{"repo_name": "dip-agent", "main_path": "/Users/admin/project/dw/dip-agent", "top_path": "/Users/admin/.herdr/worktrees/dip-agent/feature-606-cgo-check", "linked": true, "git_branch": "feature-606-cgo-check", "git_ahead": 0, "git_behind": 0},
					"w5": map[string]any{"repo_name": "index-platform-backend", "main_path": "/Users/admin/project/dw/index-platform-backend", "top_path": "/Users/admin/project/dw/index-platform-backend", "linked": false, "git_branch": "release-608", "git_ahead": 77, "git_behind": 13},
					"w6": map[string]any{"repo_name": "herdr-app", "main_path": "/Users/admin/project/opensource/fork/herdr-app", "top_path": "/Users/admin/.herdr/worktrees/herdr-app/spike-ui", "linked": true, "git_branch": "spike-ui", "git_ahead": 1, "git_behind": 0},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/worktrees/sources"):
			js(w, herdr.WorktreeSources{
				Repo:          "dip-agent",
				Main:          "/Users/admin/project/dw/dip-agent",
				Top:           "/Users/admin/project/dw/dip-agent",
				Linked:        false,
				WorktreesRoot: "/Users/admin/.herdr/worktrees",
				Worktrees: []herdr.WorktreeCheckout{
					{Path: "/Users/admin/project/dw/dip-agent", Branch: "release-606", Main: true, Here: true, Workspace: "w1", At: now.Unix() - 1800},
					{Path: "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk", Branch: "feature-606-galaxy-go-sdk", Workspace: "w2", At: now.Unix() - 3600},
					{Path: "/Users/admin/.herdr/worktrees/dip-agent/feature-608-memory-index", Branch: "feature-608-memory-index", Workspace: "", At: now.Unix() - 7200},
				},
				Local: []herdr.LocalBranch{
					{Name: "release-606", At: now.Unix() - 1800, CheckedOutPath: "/Users/admin/project/dw/dip-agent", Workspace: "w1"},
					{Name: "feature-606-galaxy-go-sdk", At: now.Unix() - 3600, CheckedOutPath: "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk", Workspace: "w2"},
					{Name: "fix/local-draft", At: now.Unix() - 5400},
				},
				Remote: []herdr.RemoteBranch{
					{Full: "origin/feature-608-memory-index", Remote: "origin", Short: "feature-608-memory-index", At: now.Unix() - 1200},
					{Full: "origin/feature-606-galaxy-go-sdk", Remote: "origin", Short: "feature-606-galaxy-go-sdk", At: now.Unix() - 3600, LocalExists: true, CheckedOutPath: "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk", Workspace: "w2"},
					{Full: "origin/release-607", Remote: "origin", Short: "release-607", At: now.Unix() - 14400},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/worktrees/remove-info"):
			js(w, herdr.WorktreeRemoveInfo{
				Repo:               "dip-agent",
				Main:               "/Users/admin/project/dw/dip-agent",
				Top:                "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk",
				Linked:             true,
				Branch:             "feature-606-galaxy-go-sdk",
				Dirty:              true,
				Locked:             false,
				UnpushedSubmodules: []string{},
			})
		case strings.HasSuffix(r.URL.Path, "/worktrees/remove"):
			mu.Lock()
			removeCalled = true
			mu.Unlock()
			w.WriteHeader(http.StatusConflict)
			js(w, map[string]any{
				"error": map[string]any{
					"code":    "branch_unmerged",
					"message": "error: the branch 'feature-606-galaxy-go-sdk' is not fully merged.\nIf you are sure you want to delete it, run 'git branch -D feature-606-galaxy-go-sdk'.",
				},
				"worktree_removed": true,
				"path":             "/Users/admin/.herdr/worktrees/dip-agent/feature-606-galaxy-go-sdk",
				"branch":           "feature-606-galaxy-go-sdk",
				"main":             "/Users/admin/project/dw/dip-agent",
			})
		case strings.HasSuffix(r.URL.Path, "/chat"):
			id := r.URL.Query().Get("pane")
			js(w, map[string]any{"page": map[string]any{"start": 0, "end": 1, "items": []any{map[string]any{
				"id": "a-" + id, "kind": "assistant", "text": "Chat of " + id + ".", "images": []any{}, "queued": false,
				"time": now.Add(-time.Minute).UTC().Format(time.RFC3339Nano),
			}}}})
		case strings.HasSuffix(r.URL.Path, "/rpc"):
			js(w, map[string]any{"result": map[string]any{}})
		default:
			js(w, map[string]any{})
		}
	})
	mux.HandleFunc("/ws/herdr", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for _, m := range []map[string]any{
			{"type": "herdr", "online": true},
			{"type": "snapshot", "snapshot": snapshot},
		} {
			b, _ := json.Marshal(m)
			_ = c.Write(r.Context(), websocket.MessageText, b)
		}
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("/ws/herdr/chat", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
		}
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &mu, &removeCalled
}

func TestE2EHdsRepoWorktreeFlows(t *testing.T) {
	t.Setenv("ALMA_NATIVE_PREFS", filepath.Join(t.TempDir(), "ui-prefs.json"))
	prevLang := i18n.Language()
	i18n.SetLanguage("zh")
	t.Cleanup(func() { i18n.SetLanguage(prevLang) })

	srv, mu, removeCalled := hdRepoE2EFakeServer(t)
	p := &pump{ch: make(chan func(), 4096)}
	a := New()
	a.post = p.post
	a.themeSetting = "dark"
	a.settingsTree = map[string]any{
		"general": map[string]any{
			"almaEnabled":  false,
			"herdrEnabled": true,
		},
	}
	a.hds.foldedRead = true
	a.hds.wsStyle = hdsWsTree

	view := func(c *ui.Context) {
		pl := a.palette(c)
		a.w3Begin(pl, nil)
		cgDocRoot(ui.Box(c).Fill().Background(pl.Background)).Children(func() {
			a.hdE2EPage(c, pl, "hdrepo-main")
			a.hdsSidebar(c, pl, 1)
			a.sbChrome(c, pl)
		})
		a.palShortcuts(c)
		a.toaster(c, pl)
	}
	a.sbInit()
	a.hdsConnect(srv.URL)
	a.navigate("/agents")

	tt := ui.NewTester(view, 1240, 800)
	tt.SetScale(2)
	tt.SetDark(true)
	t.Cleanup(a.Close)

	e := &artE2E{a: a, tt: tt, p: p}
	e.wait(t, "herdr live", func() bool {
		sel := a.hdsSelected()
		return sel.Store != nil && sel.State.Live && len(sel.State.Snapshot.Panes) == 9
	})
	a.hdsOpenPane(herdr.LocalHostID, "p1")
	e.wait(t, "p1 open", func() bool { return tt.HasText("Q4 OKR Self-Evaluation") })
	e.idle(400 * time.Millisecond)

	// (a) Style menu (01-style-menu.png): click ≡ -> hover 分组与排序 -> verify 仓库 / Worktree -> click it.
	if err := tt.Click("筛选"); err != nil {
		t.Fatalf("click 筛选: %v (texts=%q)", err, tt.Texts())
	}
	e.idle(350 * time.Millisecond)
	grp, ok := tt.Find("分组与排序")
	if !ok {
		t.Fatalf("missing 分组与排序: %q", tt.Texts())
	}
	tt.Move(grp.X+grp.W/2, grp.Y+grp.H/2)
	e.idle(450 * time.Millisecond)
	if !tt.HasText("仓库 / Worktree") {
		t.Fatalf("missing 仓库 / Worktree in style submenu: %q", tt.Texts())
	}
	saveRepoE2EShot(t, tt, "01-style-menu.png")

	if err := tt.Click("仓库 / Worktree"); err != nil {
		t.Fatalf("click 仓库 / Worktree: %v", err)
	}
	e.wait(t, "repo git status loaded", func() bool {
		return a.hdsRepoOn() && tt.HasText("release-606") && tt.HasText("↑77") && tt.HasText("↓13")
	})
	tt.Move(900, 10)
	e.idle(450 * time.Millisecond)

	sidebarFind := func(label string) (ui.Rect, bool) {
		for _, r := range tt.FindAll(label) {
			if r.X < 280 {
				return r, true
			}
		}
		return ui.Rect{}, false
	}
	sidebarCount := func(label string) int {
		n := 0
		for _, r := range tt.FindAll(label) {
			if r.X < 280 {
				n++
			}
		}
		return n
	}

	// (b) Repo-Worktree sidebar (02-repo-sidebar.png).
	for _, want := range []string{"仓库 / Worktree", "打开仓库…", "dip-agent", "release-606", "feature-606-galaxy-go-sdk", "↑2", "feature-cgo-sample", "↓1", "feature-606-cgo-check", "git log --stat", "index-platform-backend", "↑77", "↓13", "herdr-app", "打开主检出"} {
		if !tt.HasText(want) {
			t.Errorf("Repo sidebar missing %q in %q", want, tt.Texts())
		}
	}
	for _, unwanted := range []string{"├─", "└─"} {
		if tt.HasText(unwanted) {
			t.Errorf("Repo sidebar still renders %q in %q", unwanted, tt.Texts())
		}
	}
	// Terminal icon renders on shell tabs in the sidebar (5 shell tabs: p2, p4, p5, p7, p8).
	if got := sidebarCount("终端"); got != 5 {
		t.Fatalf("expected 5 sidebar terminal marks in Repo style, got %d", got)
	}
	saveRepoE2EShot(t, tt, "02-repo-sidebar.png")

	// (c) 4-source New worktree… dialog (03-new-worktree-dialog.png).
	dipRect, ok := sidebarFind("dip-agent")
	if !ok {
		t.Fatalf("missing sidebar dip-agent row: %q", tt.Texts())
	}
	tt.RightClickAt(dipRect.X+dipRect.W/2, dipRect.Y+dipRect.H/2)
	e.idle(350 * time.Millisecond)
	if !tt.HasText("新对话") || !tt.HasText("新建 Worktree…") {
		t.Fatalf("missing 新对话 / 新建 Worktree… in repo context menu: %q", tt.Texts())
	}
	if err := tt.Click("新建 Worktree…"); err != nil {
		t.Fatalf("click 新建 Worktree…: %v", err)
	}
	e.wait(t, "4-source dialog loaded on Remote", func() bool {
		return a.hds.repoWt.open && a.hds.repoWt.data != nil && !a.hds.repoWt.fetching && tt.HasText("origin/feature-608-memory-index")
	})
	if a.hds.repoWt.source != herdr.WorktreeSourceRemote {
		t.Fatalf("expected default Remote tab, got %q", a.hds.repoWt.source)
	}
	e.idle(300 * time.Millisecond)

	// Switch across all 4 tabs and verify each tab renders cleanly.
	for _, tab := range []struct {
		label string
		want  string
	}{
		{"新建", "创建"},
		{"本地", "fix/local-draft"},
		{"已检出", "主检出"},
		{"远程", "origin/feature-608-memory-index"},
	} {
		if err := tt.Click(tab.label); err != nil {
			t.Fatalf("click tab %q: %v", tab.label, err)
		}
		e.idle(250 * time.Millisecond)
		if !tt.HasText(tab.want) {
			t.Fatalf("tab %q missing %q in %q", tab.label, tab.want, tt.Texts())
		}
	}

	// Type filter query on Remote tab and capture screenshot.
	tt.Type("608")
	e.idle(250 * time.Millisecond)
	if !tt.HasText("origin/feature-608-memory-index") || tt.HasText("origin/release-607") {
		t.Fatalf("Remote filter '608' did not narrow list: %q", tt.Texts())
	}
	saveRepoE2EShot(t, tt, "03-new-worktree-dialog.png")

	// Close 4-source dialog cleanly with Esc.
	tt.Key(0, ui.KeyEscape)
	e.idle(350 * time.Millisecond)
	if a.hds.repoWt.open {
		t.Fatal("Esc did not close 4-source worktree dialog")
	}

	// (d) Enhanced Remove worktree… dialog (04-remove-worktree-dialog.png & 05-remove-force-branch.png).
	wtRect, ok := sidebarFind("feature-606-galaxy-go-sdk")
	if !ok {
		t.Fatalf("missing sidebar linked worktree row: %q", tt.Texts())
	}
	tt.RightClickAt(wtRect.X+wtRect.W/2, wtRect.Y+wtRect.H/2)
	e.idle(350 * time.Millisecond)
	if !tt.HasText("移除 Worktree…") {
		t.Fatalf("missing 移除 Worktree… in worktree context menu: %q", tt.Texts())
	}
	if err := tt.Click("移除 Worktree…"); err != nil {
		t.Fatalf("click 移除 Worktree…: %v", err)
	}
	e.wait(t, "remove-info loaded", func() bool {
		return a.hds.repoRm.open && !a.hds.repoRm.loading && tt.HasText("同时删除本地分支 feature-606-galaxy-go-sdk")
	})
	if !a.hds.repoRm.deleteBranch {
		t.Fatal("Delete local branch checkbox should default to ON")
	}
	if !slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.Contains(s, "未提交") }) {
		t.Fatalf("missing dirty warning in remove dialog: %q", tt.Texts())
	}
	e.idle(300 * time.Millisecond)
	saveRepoE2EShot(t, tt, "04-remove-worktree-dialog.png")

	// Click Remove worktree -> triggers 409 branch_unmerged -> 2-step force-delete (-D) prompt.
	if err := tt.Click("移除 Worktree"); err != nil {
		t.Fatalf("click 移除 Worktree: %v", err)
	}
	e.wait(t, "branch_unmerged 2-step prompt", func() bool {
		return a.hds.repoRm.branchRefused == "feature-606-galaxy-go-sdk" && tt.HasText("强制删除") && tt.HasText("保留分支")
	})
	mu.Lock()
	called := *removeCalled
	mu.Unlock()
	if !called {
		t.Fatal("expected POST /api/herdr/worktrees/remove to be called")
	}
	e.idle(300 * time.Millisecond)
	saveRepoE2EShot(t, tt, "05-remove-force-branch.png")

	// Cancel Step 2 cleanly with 保留分支 (Keep branch).
	if err := tt.Click("保留分支"); err != nil {
		t.Fatalf("click 保留分支: %v", err)
	}
	e.idle(350 * time.Millisecond)
	if a.hds.repoRm.open {
		t.Fatal("保留分支 did not close enhanced remove dialog")
	}

	// (e) Style isolation (06-tree-isolation.png): switch back to Tree via real clicks.
	if err := tt.Click("筛选"); err != nil {
		t.Fatalf("click 筛选 to switch back: %v", err)
	}
	e.idle(350 * time.Millisecond)
	grp, ok = tt.Find("分组与排序")
	if !ok {
		t.Fatalf("missing 分组与排序 on switch-back: %q", tt.Texts())
	}
	tt.Move(grp.X+grp.W/2, grp.Y+grp.H/2)
	e.idle(450 * time.Millisecond)
	if err := tt.Click("树状"); err != nil {
		t.Fatalf("click 树状: %v", err)
	}
	tt.Move(900, 10)
	e.idle(450 * time.Millisecond)
	if a.hdsRepoOn() || a.hds.wsStyle != hdsWsTree {
		t.Fatalf("expected Tree style after switch-back, got %q", a.hds.wsStyle)
	}
	if tt.HasText("仓库 / Worktree") || tt.HasText("打开仓库…") {
		t.Fatalf("Repo controls leaked into Tree style: %q", tt.Texts())
	}
	if got := sidebarCount("终端"); got != 0 {
		t.Fatalf("Terminal icons leaked into Tree sidebar: got %d", got)
	}
	saveRepoE2EShot(t, tt, "06-tree-isolation.png")
}
