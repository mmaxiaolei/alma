package herdr

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/router"
	"github.com/yetone/alma/server-go/internal/routetest"
)

func TestWorktreeSlugAndRepoBaseName(t *testing.T) {
	// Slug parity with herdr-app/defaults/mods/worktree/main.js.
	for in, want := range map[string]string{
		"feat/foo":       "feat-foo",
		"fix/a b/c":      "fix-a-b-c",
		"release_1.2-rc": "release_1.2-rc",
		"  --hello--  ":  "hello",
		"特性/分支":          "特性-分支",
		"///":            "branch-1d37d324", // FNV-1a 32-bit of "///" (matches JS)
	} {
		if got := worktreeSlug(in); got != want {
			t.Errorf("worktreeSlug(%q) = %q, want %q", in, got, want)
		}
	}
	// NFC normalization: "e\u0301" (NFD) -> "\u00e9" (NFC).
	if got := worktreeSlug("cafe\u0301"); got != "caf\u00e9" {
		t.Errorf("worktreeSlug NFC = %q, want %q", got, "caf\u00e9")
	}
	// "." and ".." fall back to hash.
	if got := worktreeSlug(".."); !strings.HasPrefix(got, "branch-") {
		t.Errorf("worktreeSlug(..) = %q, want branch-*", got)
	}

	// repoBaseName parity with herdr-app/defaults/mods/spaces/main.js.
	for in, want := range map[string]string{
		"/code/alma/.git":      "alma",
		"/code/alma.git":       "alma",
		"/code/project/.bare":  "project",
		`C:\code\alma\.git`:    "alma",
		"/code/bare-repo/.git": "bare-repo",
	} {
		if got := repoBaseName(in); got != want {
			t.Errorf("repoBaseName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveWorktreesRootPrecedence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix paths")
	}
	home := t.TempDir()
	r := &CallRouter{Home: func() string { return home }}

	// 3. Default: ~/.herdr/worktrees
	t.Setenv("ALMA_WORKTREES_DIR", "")
	got, err := r.resolveWorktreesRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.ToSlash(filepath.Join(home, ".herdr", "worktrees")); got != want {
		t.Fatalf("default = %q, want %q", got, want)
	}

	// 2. ALMA_WORKTREES_DIR overrides default.
	envDir := filepath.Join(home, "env-wt")
	t.Setenv("ALMA_WORKTREES_DIR", envDir)
	got, err = r.resolveWorktreesRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.ToSlash(envDir) {
		t.Fatalf("env = %q, want %q", got, envDir)
	}

	// 1. ~/.config/herdr-app/settings.json worktrees.directory wins over ALMA_WORKTREES_DIR.
	cfgDir := filepath.Join(home, ".config", "herdr-app")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"worktrees":{"directory":"~/custom-wt"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = r.resolveWorktreesRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.ToSlash(filepath.Join(home, "custom-wt")); got != want {
		t.Fatalf("settings.json = %q, want %q", got, want)
	}
}

type repoWtRig struct {
	t      *testing.T
	root   string
	home   string
	origin string
	repo   string
	wt     string
	nonGit string
	reg    *router.Registry
	router *CallRouter
	calls  []string
	snap   *jsonx.Object
}

func (g *repoWtRig) git(dir string, args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_ALLOW_PROTOCOL=file")
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return string(out)
}

func newRepoWtRig(t *testing.T) *repoWtRig {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &repoWtRig{
		t:      t,
		root:   root,
		home:   filepath.Join(root, "home"),
		origin: filepath.Join(root, "origin.git"),
		repo:   filepath.Join(root, "alma"),
		wt:     filepath.Join(root, "alma-fix"),
		nonGit: filepath.Join(root, "plain"),
	}
	for _, d := range []string{g.home, g.origin, g.repo, g.nonGit} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ALMA_WORKTREES_DIR", "")

	// Bare origin repo + main checkout + tracking branch.
	g.git(g.origin, "init", "--bare", "-q", "-b", "main")
	g.git(g.repo, "init", "-q", "-b", "main")
	g.git(g.repo, "remote", "add", "origin", g.origin)
	if err := os.WriteFile(filepath.Join(g.repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git(g.repo, "add", "a.txt")
	g.git(g.repo, "commit", "-q", "-m", "initial")
	g.git(g.repo, "push", "-q", "-u", "origin", "main")
	g.git(g.repo, "remote", "set-head", "origin", "main")

	// Remote-only branch origin/feat/remote-one.
	g.git(g.repo, "checkout", "-q", "-b", "feat/remote-one")
	if err := os.WriteFile(filepath.Join(g.repo, "r.txt"), []byte("r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git(g.repo, "add", "r.txt")
	g.git(g.repo, "commit", "-q", "-m", "remote commit")
	g.git(g.repo, "push", "-q", "origin", "feat/remote-one")
	g.git(g.repo, "checkout", "-q", "main")
	g.git(g.repo, "branch", "-D", "feat/remote-one")

	// Local unchecked-out branch local-only.
	g.git(g.repo, "branch", "local-only", "main")

	// Linked worktree on fix/one.
	g.git(g.repo, "worktree", "add", "-q", "-b", "fix/one", g.wt)

	g.setSnapshot()
	dataDir := t.TempDir()
	g.router = NewCallRouter(dataDir, func(method string, params any, _ time.Duration) (any, error) {
		id, _ := strAt(objOf(params), "workspace_id")
		g.calls = append(g.calls, method+" "+id)
		return obj(), nil
	}, nil, func() (bool, bool) { return true, false }, func() *jsonx.Object { return g.snap }, func() {})
	g.router.Home = func() string { return g.home }
	g.reg = router.New("")
	s := &Service{DataDir: dataDir, Hub: newHub().hub, Runtime: &Runtime{Router: g.router}}
	s.Register(g.reg)
	return g
}

func (g *repoWtRig) setSnapshot() {
	pane := func(id, ws, cwd string) *jsonx.Object {
		return obj("pane_id", id, "workspace_id", ws, "tab_id", ws+":t1", "cwd", cwd, "agent_status", "idle")
	}
	g.snap = obj(
		"workspaces", []any{
			obj("workspace_id", "w1", "label", "alma", "folder", g.repo),
			obj("workspace_id", "w2", "label", "fix/one", "folder", g.wt),
			obj("workspace_id", "w3", "label", "plain", "folder", g.nonGit),
		},
		"tabs", []any{},
		"panes", []any{
			pane("w1:p1", "w1", g.repo),
			pane("w2:p1", "w2", g.wt),
			pane("w3:p1", "w3", g.nonGit),
		},
	)
}

func TestWorktreesRepoStatus(t *testing.T) {
	g := newRepoWtRig(t)

	// Add 2 local commits on main ahead of origin/main.
	for i := 0; i < 2; i++ {
		if err := os.WriteFile(filepath.Join(g.repo, fmt.Sprintf("ahead%d.txt", i)), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		g.git(g.repo, "add", ".")
		g.git(g.repo, "commit", "-q", "-m", fmt.Sprintf("ahead %d", i))
	}

	got := routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/repo-status", "", 200)
	statuses := objOf(got.Val("statuses"))
	if statuses == nil {
		t.Fatalf("missing statuses: %s", js(got))
	}
	if statuses.Has("w3") {
		t.Fatalf("non-git workspace w3 should be omitted: %s", js(statuses))
	}
	w1 := objOf(statuses.Val("w1"))
	if w1 == nil || w1.Val("repo_name") != "alma" || w1.Val("git_branch") != "main" || w1.Val("linked") != false || w1.Val("git_ahead") != float64(2) || w1.Val("git_behind") != float64(0) {
		t.Fatalf("unexpected w1 status: %s", js(w1))
	}
	w2 := objOf(statuses.Val("w2"))
	if w2 == nil || w2.Val("repo_name") != "alma" || w2.Val("git_branch") != "fix/one" || w2.Val("linked") != true || w2.Val("main_path") != g.repo {
		t.Fatalf("unexpected w2 status: %s", js(w2))
	}

	// Subset query with detached HEAD + refresh=1 bypasses cache.
	g.git(g.wt, "checkout", "-q", "--detach")
	cached := objOf(routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/repo-status?workspace=w2", "", 200).Val("statuses"))
	if objOf(cached.Val("w2")).Val("git_branch") != "fix/one" {
		t.Fatalf("expected cached branch before refresh: %s", js(cached))
	}
	refreshed := objOf(routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/repo-status?workspace=w2&refresh=1", "", 200).Val("statuses"))
	if objOf(refreshed.Val("w2")).Val("git_branch") != "" {
		t.Fatalf("expected empty branch on detached HEAD after refresh: %s", js(refreshed))
	}
	if refreshed.Has("w1") {
		t.Fatalf("expected subset query to only return w2: %s", js(refreshed))
	}
}

func TestWorktreesSourcesAndFetch(t *testing.T) {
	g := newRepoWtRig(t)

	// Missing params -> 400; non-git -> 409 not_git.
	routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/sources", "", 400)
	nonGitErr := routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/sources?workspace=w3", "", 409)
	if !strings.Contains(js(nonGitErr), `"code":"not_git"`) {
		t.Fatalf("expected not_git: %s", js(nonGitErr))
	}

	// Query by workspace=w2.
	got := routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/sources?workspace=w2", "", 200)
	if got.Val("repo") != "alma" || got.Val("main") != g.repo || got.Val("top") != g.wt || got.Val("linked") != true {
		t.Fatalf("unexpected header: %s", js(got))
	}
	wts := asList(got.Val("worktrees"))
	if len(wts) != 2 {
		t.Fatalf("want 2 worktrees, got %s", js(wts))
	}
	if objOf(wts[0]).Val("main") != true || objOf(wts[0]).Val("workspace") != "w1" || objOf(wts[0]).Val("here") != false {
		t.Fatalf("first worktree should be main: %s", js(wts[0]))
	}
	if objOf(wts[1]).Val("branch") != "fix/one" || objOf(wts[1]).Val("workspace") != "w2" || objOf(wts[1]).Val("here") != true {
		t.Fatalf("second worktree should be fix/one here: %s", js(wts[1]))
	}

	// Local branches include main, fix/one (checked out), local-only (not checked out).
	locals := asList(got.Val("local"))
	localMap := map[string]*jsonx.Object{}
	for _, x := range locals {
		o := objOf(x)
		name, _ := strAt(o, "name")
		localMap[name] = o
	}
	if localMap["fix/one"] == nil || localMap["fix/one"].Val("checked_out_path") != g.wt || localMap["fix/one"].Val("workspace") != "w2" {
		t.Fatalf("bad local fix/one: %s", js(localMap["fix/one"]))
	}
	if localMap["local-only"] == nil || localMap["local-only"].Val("checked_out_path") != "" {
		t.Fatalf("bad local local-only: %s", js(localMap["local-only"]))
	}

	// Remote branches exclude origin/HEAD and split remote/short properly.
	remotes := asList(got.Val("remote"))
	remoteMap := map[string]*jsonx.Object{}
	for _, x := range remotes {
		o := objOf(x)
		full, _ := strAt(o, "full")
		remoteMap[full] = o
	}
	if remoteMap["origin/HEAD"] != nil {
		t.Fatalf("origin/HEAD must be excluded: %s", js(remotes))
	}
	r1 := remoteMap["origin/feat/remote-one"]
	if r1 == nil || r1.Val("remote") != "origin" || r1.Val("short") != "feat/remote-one" || r1.Val("local_exists") != false {
		t.Fatalf("bad remote origin/feat/remote-one: %s", js(r1))
	}
	rmain := remoteMap["origin/main"]
	if rmain == nil || rmain.Val("local_exists") != true || rmain.Val("checked_out_path") != g.repo || rmain.Val("workspace") != "w1" {
		t.Fatalf("bad remote origin/main: %s", js(rmain))
	}

	// Push a brand new branch to origin from a separate clone, then fetch=1 discovers it!
	other := filepath.Join(g.root, "other-clone")
	g.git(g.root, "clone", "-q", g.origin, other)
	g.git(other, "checkout", "-q", "-b", "feat/fresh")
	if err := os.WriteFile(filepath.Join(other, "f.txt"), []byte("f\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git(other, "add", "f.txt")
	g.git(other, "commit", "-q", "-m", "fresh")
	g.git(other, "push", "-q", "origin", "feat/fresh")

	fetched := routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/sources?folder="+url.QueryEscape(g.repo)+"&fetch=1", "", 200)
	if fetched.Val("fetch_error") != "" {
		t.Fatalf("unexpected fetch_error: %s", js(fetched))
	}
	foundFresh := false
	for _, x := range asList(fetched.Val("remote")) {
		if objOf(x).Val("full") == "origin/feat/fresh" {
			foundFresh = true
		}
	}
	if !foundFresh {
		t.Fatalf("fetch=1 did not discover origin/feat/fresh: %s", js(fetched.Val("remote")))
	}

	// Broken remote URL: fetch=1 returns non-fatal fetch_error AND still returns cached remotes.
	g.git(g.repo, "remote", "set-url", "origin", filepath.Join(g.root, "does-not-exist.git"))
	broken := routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/sources?workspace=w1&fetch=1", "", 200)
	if fe, _ := broken.Val("fetch_error").(string); fe == "" {
		t.Fatalf("expected non-empty fetch_error: %s", js(broken))
	}
	if len(asList(broken.Val("remote"))) == 0 {
		t.Fatalf("expected cached remotes despite fetch_error: %s", js(broken))
	}
}

func TestWorktreeCreateAllFourSources(t *testing.T) {
	g := newRepoWtRig(t)

	// Configure custom worktrees.directory in ~/.config/herdr-app/settings.json.
	customRoot := filepath.Join(g.home, "my-wts")
	cfgDir := filepath.Join(g.home, ".config", "herdr-app")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(`{"worktrees":{"directory":"~/my-wts"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. source: "new" -> creates new branch under customRoot/alma/feat-brand-new.
	resNew := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "new", "branch", "feat/brand-new",
	)), 200)
	wantNewPath := filepath.Join(customRoot, "alma", "feat-brand-new")
	if resNew.Val("ok") != true || resNew.Val("existing") != false || resNew.Val("branch") != "feat/brand-new" || !sameFolder(resNew.Val("path").(string), wantNewPath) {
		t.Fatalf("unexpected new result: %s (want path %s)", js(resNew), wantNewPath)
	}
	if _, err := os.Stat(filepath.Join(wantNewPath, "a.txt")); err != nil {
		t.Fatalf("worktree file missing: %v", err)
	}

	// source: "new" refuses existing local branch with branch_exists.
	dup := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "new", "branch", "feat/brand-new",
	)), 409)
	if !strings.Contains(js(dup), `"code":"branch_exists"`) {
		t.Fatalf("expected branch_exists: %s", js(dup))
	}

	// source: "new" rejects invalid branch name.
	routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "new", "branch", "-bad",
	)), 400)

	// 2. source: "local" on already checked-out branch (main) -> existing: true, workspace: w1.
	resLocalExisting := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w2", "source", "local", "branch", "main",
	)), 200)
	if resLocalExisting.Val("existing") != true || resLocalExisting.Val("workspace") != "w1" || !sameFolder(resLocalExisting.Val("path").(string), g.repo) {
		t.Fatalf("unexpected local existing: %s", js(resLocalExisting))
	}

	// source: "local" on unchecked-out local branch -> checks it out.
	resLocalNew := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "local", "branch", "local-only",
	)), 200)
	wantLocalPath := filepath.Join(customRoot, "alma", "local-only")
	if resLocalNew.Val("existing") != false || resLocalNew.Val("branch") != "local-only" || !sameFolder(resLocalNew.Val("path").(string), wantLocalPath) {
		t.Fatalf("unexpected local create: %s", js(resLocalNew))
	}

	// source: "local" on non-existent branch -> branch_not_found.
	notFound := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "local", "branch", "no-such-branch",
	)), 409)
	if !strings.Contains(js(notFound), `"code":"branch_not_found"`) {
		t.Fatalf("expected branch_not_found: %s", js(notFound))
	}

	// 3. source: "remote" on remote-only branch -> creates tracking local branch feat/remote-one.
	resRemote := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "remote", "remote_ref", "origin/feat/remote-one",
	)), 200)
	wantRemotePath := filepath.Join(customRoot, "alma", "feat-remote-one")
	if resRemote.Val("existing") != false || resRemote.Val("branch") != "feat/remote-one" || !sameFolder(resRemote.Val("path").(string), wantRemotePath) {
		t.Fatalf("unexpected remote create: %s", js(resRemote))
	}
	upstream := strings.TrimSpace(g.git(wantRemotePath, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}"))
	if upstream != "origin/feat/remote-one" {
		t.Fatalf("expected upstream origin/feat/remote-one, got %q", upstream)
	}

	// source: "remote" when short branch is already checked out -> existing: true.
	resRemoteAgain := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "remote", "remote_ref", "origin/feat/remote-one",
	)), 200)
	if resRemoteAgain.Val("existing") != true || !sameFolder(resRemoteAgain.Val("path").(string), wantRemotePath) {
		t.Fatalf("unexpected remote existing: %s", js(resRemoteAgain))
	}

	// source: "remote" rejects HEAD.
	routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "remote", "remote_ref", "origin/HEAD",
	)), 400)

	// 4. source: "open" -> validates existing checkout and returns its workspace.
	resOpen := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "open", "path", g.wt,
	)), 200)
	if resOpen.Val("existing") != true || resOpen.Val("branch") != "fix/one" || resOpen.Val("workspace") != "w2" {
		t.Fatalf("unexpected open: %s", js(resOpen))
	}
	openMissing := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/create", js(obj(
		"workspace", "w1", "source", "open", "path", filepath.Join(g.root, "nope"),
	)), 409)
	if !strings.Contains(js(openMissing), `"code":"not_found"`) {
		t.Fatalf("expected not_found: %s", js(openMissing))
	}
}

func TestWorktreeRemoveDeleteBranchTwoStep(t *testing.T) {
	// Case A: Merged branch deleted in one step with delete_branch: true.
	t.Run("merged", func(t *testing.T) {
		g := newRepoWtRig(t)
		info := routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/remove-info?workspace=w2", "", 200)
		if info.Val("linked") != true || info.Val("branch") != "fix/one" || info.Val("dirty") != false || info.Val("locked") != false {
			t.Fatalf("unexpected remove-info: %s", js(info))
		}
		res := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/remove", js(obj(
			"workspace", "w2", "delete_branch", true,
		)), 200)
		if res.Val("ok") != true || res.Val("worktree_removed") != true || res.Val("branch_deleted") != true {
			t.Fatalf("unexpected remove result: %s", js(res))
		}
		if out := strings.TrimSpace(g.git(g.repo, "branch", "--list", "fix/one")); out != "" {
			t.Fatalf("expected branch deleted, still have: %q", out)
		}
		if !slices.Equal(g.calls, []string{"workspace.close w2"}) {
			t.Fatalf("unexpected calls: %v", g.calls)
		}
	})

	// Case B: Unmerged branch -> -d refuses with branch_unmerged & worktree_removed: true -> standalone delete-branch -D succeeds.
	t.Run("unmerged-two-step", func(t *testing.T) {
		g := newRepoWtRig(t)
		if err := os.WriteFile(filepath.Join(g.wt, "unmerged.txt"), []byte("u\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		g.git(g.wt, "add", "unmerged.txt")
		g.git(g.wt, "commit", "-q", "-m", "unmerged work")

		res := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/remove", js(obj(
			"workspace", "w2", "delete_branch", true,
		)), 409)
		if !strings.Contains(js(res), `"code":"branch_unmerged"`) || res.Val("worktree_removed") != true || res.Val("branch") != "fix/one" || res.Val("main") != g.repo {
			t.Fatalf("expected branch_unmerged with worktree_removed: %s", js(res))
		}
		if _, err := os.Stat(g.wt); !os.IsNotExist(err) {
			t.Fatalf("worktree directory should already be removed: %v", err)
		}
		if out := strings.TrimSpace(g.git(g.repo, "branch", "--list", "fix/one")); out == "" {
			t.Fatalf("branch should still exist before -D confirmation")
		}

		// Step 2: standalone POST /api/herdr/worktrees/delete-branch with force: true.
		del := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/delete-branch", js(obj(
			"main", g.repo, "branch", "fix/one", "force", true,
		)), 200)
		if del.Val("ok") != true || del.Val("branch") != "fix/one" {
			t.Fatalf("unexpected delete-branch: %s", js(del))
		}
		if out := strings.TrimSpace(g.git(g.repo, "branch", "--list", "fix/one")); out != "" {
			t.Fatalf("branch should be gone after -D: %q", out)
		}
	})

	// Case C: Dirty worktree + force: true + force_branch: true removes everything in one call.
	t.Run("force-dirty-and-branch", func(t *testing.T) {
		g := newRepoWtRig(t)
		if err := os.WriteFile(filepath.Join(g.wt, "unmerged.txt"), []byte("u\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		g.git(g.wt, "add", "unmerged.txt")
		g.git(g.wt, "commit", "-q", "-m", "unmerged")
		if err := os.WriteFile(filepath.Join(g.wt, "dirty.txt"), []byte("d\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		info := routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/remove-info?workspace=w2", "", 200)
		if info.Val("dirty") != true {
			t.Fatalf("expected dirty=true: %s", js(info))
		}

		res := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/remove", js(obj(
			"workspace", "w2", "delete_branch", true, "force", true, "force_branch", true,
		)), 200)
		if res.Val("ok") != true || res.Val("branch_deleted") != true {
			t.Fatalf("unexpected force remove: %s", js(res))
		}
		if _, err := os.Stat(g.wt); !os.IsNotExist(err) {
			t.Fatalf("dirty worktree should be gone: %v", err)
		}
		if out := strings.TrimSpace(g.git(g.repo, "branch", "--list", "fix/one")); out != "" {
			t.Fatalf("branch should be gone: %q", out)
		}
	})
}

func TestWorktreeSubmoduleUnpushedCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file:// submodule test")
	}
	g := newRepoWtRig(t)

	// Create a submodule repo and add it to the worktree.
	subOrigin := filepath.Join(g.root, "sub-origin")
	if err := os.MkdirAll(subOrigin, 0o755); err != nil {
		t.Fatal(err)
	}
	g.git(subOrigin, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(subOrigin, "s.txt"), []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git(subOrigin, "add", "s.txt")
	g.git(subOrigin, "commit", "-q", "-m", "sub init")

	g.git(g.wt, "-c", "protocol.file.allow=always", "submodule", "add", "-q", subOrigin, "libs/sub")
	g.git(g.wt, "commit", "-q", "-m", "add submodule")

	// Make a local unpushed commit inside the submodule (not on any remote and not pinned by parent HEAD).
	subWork := filepath.Join(g.wt, "libs", "sub")
	if err := os.WriteFile(filepath.Join(subWork, "local.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.git(subWork, "add", "local.txt")
	g.git(subWork, "commit", "-q", "-m", "unpushed sub commit")

	// remove-info reports unpushed submodule.
	info := routetest.Obj(t, g.reg, "GET", "/api/herdr/worktrees/remove-info?workspace=w2", "", 200)
	unpushed := asList(info.Val("unpushed_submodules"))
	if len(unpushed) != 1 || unpushed[0] != "libs/sub" {
		t.Fatalf("expected unpushed_submodules=[libs/sub], got %s", js(info))
	}

	// Remove with delete_branch: true and force: false refuses with submodule_unpushed.
	refused := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/remove", js(obj(
		"workspace", "w2", "delete_branch", true,
	)), 409)
	if !strings.Contains(js(refused), `"code":"submodule_unpushed"`) {
		t.Fatalf("expected submodule_unpushed: %s", js(refused))
	}
	if _, err := os.Stat(g.wt); err != nil {
		t.Fatalf("worktree should remain after submodule_unpushed refusal: %v", err)
	}

	// With force: true, removal succeeds!
	okRes := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/remove", js(obj(
		"workspace", "w2", "delete_branch", true, "force", true, "force_branch", true,
	)), 200)
	if okRes.Val("ok") != true {
		t.Fatalf("expected forced removal to succeed: %s", js(okRes))
	}
}

func TestArchiveAgyConversations(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix file:// paths")
	}
	g := newRepoWtRig(t)

	// Start mock agy daemon HTTP server on 127.0.0.1.
	var mu sync.Mutex
	var archivedIDs []string
	var gotCSRF string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/product.v1.ConversationService/UpdateConversation" {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			ConversationID string `json:"conversationId"`
			Annotations    struct {
				Archived bool `json:"archived"`
			} `json:"annotations"`
		}
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		gotCSRF = r.Header.Get("x-antigravity-csrf-token")
		if payload.Annotations.Archived {
			archivedIDs = append(archivedIDs, payload.ConversationID)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	_, portStr, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	var port int
	_, _ = fmt.Sscanf(portStr, "%d", &port)

	agyRoot := filepath.Join(g.root, "agy-root")
	daemonDir := filepath.Join(agyRoot, "daemon")
	if err := os.MkdirAll(daemonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`{"pid":%d,"port":%d,"csrfToken":"secret-csrf"}`, os.Getpid(), port)
	if err := os.WriteFile(filepath.Join(daemonDir, "cli-server.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create conversation_summaries.db with 4 conversations.
	dbPath := filepath.Join(agyRoot, "conversation_summaries.db")
	db, err := sqlite3.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE conversation_summaries (conversation_id TEXT, workspace_uris TEXT)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	insert := func(cid string, uris []string) {
		raw, _ := json.Marshal(uris)
		st, _, err := db.Prepare(`INSERT INTO conversation_summaries (conversation_id, workspace_uris) VALUES (?, ?)`)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		_ = st.BindText(1, cid)
		_ = st.BindText(2, string(raw))
		if err := st.Exec(); err != nil {
			t.Fatal(err)
		}
	}
	insert("conv-exact", []string{"file://" + g.wt})
	insert("conv-sub", []string{"file://" + filepath.Join(g.wt, "sub", "dir")})
	insert("conv-mixed", []string{"file://" + g.wt, "file://" + g.repo}) // spans outside wt -> must NOT archive
	insert("conv-other", []string{"file://" + g.repo})                    // outside wt -> must NOT archive
	db.Close()

	prevOverride := agyRootOverride
	agyRootOverride = agyRoot
	t.Cleanup(func() { agyRootOverride = prevOverride })

	res := routetest.Obj(t, g.reg, "POST", "/api/herdr/worktrees/remove", js(obj(
		"workspace", "w2", "archive_agy", true,
	)), 200)
	if res.Val("ok") != true {
		t.Fatalf("expected ok: %s", js(res))
	}

	mu.Lock()
	defer mu.Unlock()
	slices.Sort(archivedIDs)
	if !slices.Equal(archivedIDs, []string{"conv-exact", "conv-sub"}) {
		t.Fatalf("archivedIDs = %v, want [conv-exact conv-sub]", archivedIDs)
	}
	if gotCSRF != "secret-csrf" {
		t.Fatalf("csrf header = %q, want secret-csrf", gotCSRF)
	}
}
