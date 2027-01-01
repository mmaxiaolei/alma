package herdr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ncruces/go-sqlite3"
	"github.com/yetone/alma/server-go/internal/httpx"
	"github.com/yetone/alma/server-go/internal/jsonx"
	"golang.org/x/text/unicode/norm"
)

// Repository-Worktree style & full herdr-app-style worktree management:
//   - GET  /api/herdr/worktrees/repo-status   (lightweight cached ref-only git metadata)
//   - GET  /api/herdr/worktrees/sources       (4-source dialog: worktrees, local, remote + optional fetch)
//   - POST /api/herdr/worktrees/create        (new / local / remote / open worktree)
//   - GET  /api/herdr/worktrees/remove-info   (pre-check: dirty, locked, branch, unpushed submodules)
//   - POST /api/herdr/worktrees/remove        (extended path: delete_branch, force, force_branch, archive_agy)
//   - POST /api/herdr/worktrees/delete-branch (2-step -d -> -D branch deletion after worktree removal)

const (
	repoStatusTTL       = 15 * time.Second
	repoStatusMaxAtOnce = 6
	worktreeFetchWait   = 2 * time.Minute
	worktreeAddWait     = 10 * time.Minute
)

// RepoStatus is lightweight ref-only git metadata for a workspace in a git repo.
type RepoStatus struct {
	RepoName  string
	MainPath  string
	TopPath   string
	Linked    bool
	GitBranch string
	GitAhead  int
	GitBehind int
}

type repoStatusEntry struct {
	at     time.Time
	inRepo bool
	status RepoStatus
}

type repoStatusCache struct {
	mu   sync.Mutex
	seen map[string]repoStatusEntry
	now  func() time.Time
}

func (r *CallRouter) getRepoStatusCache() *repoStatusCache {
	r.repoStatusOnce.Do(func() {
		r.repoStatus = &repoStatusCache{
			seen: map[string]repoStatusEntry{},
			now:  time.Now,
		}
	})
	return r.repoStatus
}

func (c *repoStatusCache) invalidateAll() {
	c.mu.Lock()
	clear(c.seen)
	c.mu.Unlock()
}

type repoInfo struct {
	Top    string // git toplevel (as git on that machine names it)
	Main   string // main checkout path (or bare repo path)
	Name   string // display repo name
	Linked bool   // true when Top is a linked worktree
}

// gitWhereRepo is like gitWhere, but captures stderr on remote commands so
// git error messages (fetch, worktree add/remove, branch -d/-D) are never lost.
func gitWhereRepo(cwd, machine string, ask MachineExec) (GitRun, error) {
	if machine == "" {
		return gitWhere(cwd, "", nil)
	}
	g := GitRun{Dir: cwd, ToHost: func(p string) string { return p }}
	if ask == nil {
		return g, &WorktreeError{"unsupported", "That computer can’t be reached."}
	}
	g.Run = func(dir string, timeout time.Duration, args ...string) (string, error) {
		q := []string{"LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "git", "-C", machineShq(dir)}
		for _, a := range args {
			q = append(q, machineShq(a))
		}
		line := strings.Join(q, " ") + " 2>&1"
		sec := int(timeout / time.Second)
		if sec <= 0 {
			sec = 1
		}
		r, err := ask(machine, line, sec)
		if err != nil {
			return "", err
		}
		out := jsonx.DecodeUTF8(r.Stdout)
		if r.Code != 0 {
			return "", gitSaid(out)
		}
		return out, nil
	}
	return g, nil
}

// repoBaseName derives the repository display name from its git common dir,
// mirroring herdr-app's repoName(): folder holding .git, parent of .bare,
// or bare repo basename without .git.
func repoBaseName(common string) string {
	normPath := strings.TrimRight(strings.ReplaceAll(common, `\`, "/"), "/")
	if up, ok := strings.CutSuffix(normPath, "/.git"); ok {
		return pathLastSegment(up)
	}
	own := pathLastSegment(normPath)
	if own == ".bare" {
		parent := strings.TrimRight(normPath[:len(normPath)-len("/.bare")], "/")
		if p := pathLastSegment(parent); p != "" {
			return p
		}
	}
	return strings.TrimSuffix(own, ".git")
}

func pathLastSegment(p string) string {
	p = strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

func sameMachinePath(a, b, machine string, toHost func(string) string) bool {
	na := strings.TrimRight(strings.ReplaceAll(a, `\`, "/"), "/")
	nb := strings.TrimRight(strings.ReplaceAll(b, `\`, "/"), "/")
	if na == nb {
		return true
	}
	if machine == "" {
		return sameFolder(toHost(a), toHost(b))
	}
	return false
}

// repoInfoOf resolves the repository metadata for g.Dir.
func repoInfoOf(g GitRun, machine string) (repoInfo, error) {
	topOut, err := g.Run(g.Dir, worktreeGitTimeout, "rev-parse", "--show-toplevel")
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not a git repository") {
			return repoInfo{}, &WorktreeError{"not_git", "This folder isn’t in a git repository."}
		}
		return repoInfo{}, err
	}
	top := strings.TrimRight(topOut, "\r\n")
	commonOut, err := g.Run(g.Dir, worktreeGitTimeout, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		// Fallback for older git (< 2.31) without --path-format=absolute.
		commonOut, err = g.Run(g.Dir, worktreeGitTimeout, "rev-parse", "--git-common-dir")
		if err != nil {
			return repoInfo{}, err
		}
		c := strings.TrimRight(commonOut, "\r\n")
		if !filepath.IsAbs(c) && !strings.HasPrefix(c, "/") {
			if machine == "" {
				c = filepath.Clean(filepath.Join(g.Dir, c))
			} else {
				c = strings.TrimRight(g.Dir, "/") + "/" + strings.TrimPrefix(c, "./")
			}
		}
		commonOut = c
	}
	common := strings.TrimRight(strings.TrimRight(commonOut, "\r\n"), `/\`)
	main := common
	if up, ok := strings.CutSuffix(strings.ReplaceAll(common, `\`, "/"), "/.git"); ok {
		main = common[:len(up)]
	}
	linked := !sameMachinePath(main, top, machine, g.ToHost)
	return repoInfo{
		Top:    top,
		Main:   main,
		Name:   repoBaseName(common),
		Linked: linked,
	}, nil
}

// worktreeSlug turns a branch name into a safe directory slug, matching
// herdr-app/defaults/mods/worktree/main.js slug().
func worktreeSlug(branch string) string {
	normalized := norm.NFC.String(branch)
	var b strings.Builder
	inDash := false
	for _, r := range normalized {
		if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r) || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			inDash = false
		} else if !inDash {
			b.WriteByte('-')
			inDash = true
		}
	}
	name := strings.Trim(b.String(), "-")
	if name != "" && name != "." && name != ".." {
		return name
	}
	var hash uint32 = 2166136261
	for _, r := range normalized {
		hash = (hash ^ uint32(r)) * 16777619
	}
	return fmt.Sprintf("branch-%08x", hash)
}

func expandWorktreeDir(raw, userHome string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	p := strings.ReplaceAll(s, `\`, "/")
	h := strings.TrimRight(strings.ReplaceAll(userHome, `\`, "/"), "/")
	if p == "~" {
		p = h
	} else if strings.HasPrefix(p, "~/") {
		p = h + p[1:]
	}
	if !strings.HasPrefix(p, "/") && !(len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && p[2] == '/') {
		return "", false
	}
	return strings.TrimRight(p, "/"), true
}

func parseHerdrAppWorktreesDir(raw []byte, userHome string) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var cfg struct {
		Worktrees struct {
			Directory string `json:"directory"`
		} `json:"worktrees"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", false
	}
	return expandWorktreeDir(cfg.Worktrees.Directory, userHome)
}

// resolveWorktreesRoot follows the directory precedence:
//  1. ~/.config/herdr-app/settings.json -> worktrees.directory
//  2. CallRouter.WorktreesDir() / ALMA_WORKTREES_DIR
//  3. ~/.herdr/worktrees
func (r *CallRouter) resolveWorktreesRoot(machine string) (string, error) {
	if machine != "" {
		ask := r.machineExec()
		if ask == nil {
			return "", &WorktreeError{"unsupported", "That computer can’t be reached."}
		}
		res, err := ask(machine, `printf '%s\n' "$HOME"; [ -f "$HOME/.config/herdr-app/settings.json" ] && cat "$HOME/.config/herdr-app/settings.json" || true`, 10)
		if err != nil {
			return "", err
		}
		out := jsonx.DecodeUTF8(res.Stdout)
		homeLine, rest, _ := strings.Cut(out, "\n")
		remoteHome := strings.TrimSpace(homeLine)
		if remoteHome == "" {
			return "", &WorktreeError{"git_failed", "Could not determine the remote home folder."}
		}
		if dir, ok := parseHerdrAppWorktreesDir([]byte(rest), remoteHome); ok {
			return dir, nil
		}
		return strings.TrimRight(remoteHome, "/") + "/.herdr/worktrees", nil
	}
	home := r.home()
	if home != "" {
		if raw, err := os.ReadFile(filepath.Join(home, ".config", "herdr-app", "settings.json")); err == nil {
			if dir, ok := parseHerdrAppWorktreesDir(raw, home); ok {
				return dir, nil
			}
		}
	}
	if r.WorktreesDir != nil {
		if configured := strings.TrimSpace(r.WorktreesDir()); configured != "" {
			if dir, ok := expandWorktreeDir(configured, home); ok {
				return dir, nil
			}
		}
	}
	if envDir := strings.TrimSpace(os.Getenv("ALMA_WORKTREES_DIR")); envDir != "" {
		if dir, ok := expandWorktreeDir(envDir, home); ok {
			return dir, nil
		}
	}
	if home == "" {
		return "", &WorktreeError{"no_folder", "Could not determine home directory."}
	}
	return strings.TrimRight(strings.ReplaceAll(home, `\`, "/"), "/") + "/.herdr/worktrees", nil
}

// resolveRepoTarget resolves (cwd, machine) from either workspace or folder+machine.
func (r *CallRouter) resolveRepoTarget(workspace, folder, machine string) (string, string, error) {
	if workspace != "" {
		cwd, m, ok := r.WorkspaceFolder(workspace, nil)
		if !ok || cwd == "" {
			return "", "", &WorktreeError{"no_folder", "This workspace has no folder."}
		}
		return cwd, m, nil
	}
	if folder != "" {
		return folder, machine, nil
	}
	return "", "", &WorktreeError{"bad_request", "workspace or folder is required"}
}

// openedAtCheckout returns the workspace ID open inside checkout path (deepest
// checkout in all wins, matching herdr-app's spaceOf).
func (r *CallRouter) openedAtCheckout(path string, all []Worktree, machine string, toHost func(string) string, snap *jsonx.Object, panes []any) string {
	if snap == nil {
		return ""
	}
	targetHost := toHost(path)
	norm := func(p string) string {
		p = strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/")
		if machine == "" && hostPaths().win {
			p = strings.ToLower(p)
		}
		return p
	}
	inside := func(p, dir string) bool {
		if machine == "" {
			return inFolder(p, dir)
		}
		np, nd := norm(p), norm(dir)
		return np == nd || strings.HasPrefix(np, nd+"/")
	}
	targetNorm := norm(targetHost)
	list, _ := routeField(snap, "workspaces").([]any)
	for _, x := range list {
		id, _ := strAt(objOf(x), "workspace_id")
		if id == "" {
			continue
		}
		cwd, m, ok := r.workspaceFolderIn(id, panes)
		if !ok || m != machine || cwd == "" {
			continue
		}
		if !inside(cwd, targetHost) {
			continue
		}
		deeper := false
		for _, other := range all {
			if other.Bare || other.Gone {
				continue
			}
			oh := toHost(other.Path)
			on := norm(oh)
			if on != targetNorm && len(on) > len(targetNorm) && inside(cwd, oh) {
				deeper = true
				break
			}
		}
		if !deeper {
			return id
		}
	}
	return ""
}

// --- 1. GET /api/herdr/worktrees/repo-status ---

func (r *CallRouter) probeRepoStatus(cwd, machine string) (RepoStatus, bool) {
	g, err := gitWhereRepo(cwd, machine, r.machineExec())
	if err != nil {
		return RepoStatus{}, false
	}
	info, err := repoInfoOf(g, machine)
	if err != nil {
		return RepoStatus{}, false
	}
	branch := ""
	if out, err := g.Run(g.Dir, worktreeGitTimeout, "symbolic-ref", "-q", "HEAD"); err == nil {
		branch = strings.TrimPrefix(strings.TrimSpace(out), "refs/heads/")
	}
	ahead, behind := 0, 0
	if out, err := g.Run(g.Dir, worktreeGitTimeout, "rev-list", "--left-right", "--count", "HEAD...@{upstream}"); err == nil {
		fields := strings.Fields(out)
		if len(fields) == 2 {
			ahead, _ = strconv.Atoi(fields[0])
			behind, _ = strconv.Atoi(fields[1])
		}
	}
	return RepoStatus{
		RepoName:  info.Name,
		MainPath:  g.ToHost(info.Main),
		TopPath:   g.ToHost(info.Top),
		Linked:    info.Linked,
		GitBranch: branch,
		GitAhead:  ahead,
		GitBehind: behind,
	}, true
}

func (s *Service) worktreesRepoStatus(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	q, ok := paneQuery(r)
	if !ok {
		return httpx.ErrDefer
	}
	rt := s.Runtime.Router
	refresh := q["refresh"] == "1" || q["refresh"] == "true"
	panes := rt.snapshotPanes()
	snap := rt.rawOrCurrentSnapshot()

	var wsIDs []string
	if raw := strings.TrimSpace(q["workspace"]); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if id := strings.TrimSpace(part); id != "" {
				wsIDs = append(wsIDs, id)
			}
		}
	} else if snap != nil {
		if list, _ := routeField(snap, "workspaces").([]any); len(list) > 0 {
			for _, x := range list {
				if id, _ := strAt(objOf(x), "workspace_id"); id != "" {
					wsIDs = append(wsIDs, id)
				}
			}
		}
	}

	type target struct {
		wsID    string
		cwd     string
		machine string
		key     string
	}
	var targets []target
	need := map[string]target{}
	cache := rt.getRepoStatusCache()
	now := cache.now()
	results := map[string]repoStatusEntry{}

	for _, id := range wsIDs {
		cwd, machine, found := rt.workspaceFolderIn(id, panes)
		if !found || cwd == "" {
			continue
		}
		key := machine + "\x00" + cwd
		t := target{wsID: id, cwd: cwd, machine: machine, key: key}
		targets = append(targets, t)
		if _, dup := results[key]; dup {
			continue
		}
		if !refresh {
			cache.mu.Lock()
			ent, hit := cache.seen[key]
			cache.mu.Unlock()
			if hit && now.Sub(ent.at) < repoStatusTTL {
				results[key] = ent
				continue
			}
		}
		need[key] = t
	}

	if len(need) > 0 {
		keys := make([]string, 0, len(need))
		for k := range need {
			keys = append(keys, k)
		}
		var mu sync.Mutex
		sem := make(chan struct{}, repoStatusMaxAtOnce)
		var wg sync.WaitGroup
		for _, k := range keys {
			t := need[k]
			wg.Add(1)
			go func(t target) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				st, inRepo := rt.probeRepoStatus(t.cwd, t.machine)
				ent := repoStatusEntry{at: cache.now(), inRepo: inRepo, status: st}
				cache.mu.Lock()
				cache.seen[t.key] = ent
				cache.mu.Unlock()
				mu.Lock()
				results[t.key] = ent
				mu.Unlock()
			}(t)
		}
		wg.Wait()
	}

	statuses := jsonx.NewObject()
	for _, t := range targets {
		ent, ok := results[t.key]
		if !ok || !ent.inRepo {
			continue
		}
		st := ent.status
		statuses.Set(t.wsID, obj(
			"repo_name", st.RepoName,
			"main_path", st.MainPath,
			"top_path", st.TopPath,
			"linked", st.Linked,
			"git_branch", st.GitBranch,
			"git_ahead", float64(st.GitAhead),
			"git_behind", float64(st.GitBehind),
		))
	}
	httpx.JSON(w, r, http.StatusOK, obj("statuses", statuses))
	return nil
}

// --- 2. GET /api/herdr/worktrees/sources ---

type gitRefRow struct {
	name string
	at   int64
}

func parseForEachRef(out string) []gitRefRow {
	var rows []gitRefRow
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if line == "" {
			continue
		}
		name, ts, _ := strings.Cut(line, "\t")
		if name == "" {
			continue
		}
		at, _ := strconv.ParseInt(strings.TrimSpace(ts), 10, 64)
		rows = append(rows, gitRefRow{name: name, at: at})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].at > rows[j].at })
	return rows
}

func (s *Service) worktreesSources(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	q, ok := paneQuery(r)
	if !ok {
		return httpx.ErrDefer
	}
	rt := s.Runtime.Router
	cwd, machine, err := rt.resolveRepoTarget(q["workspace"], q["folder"], q["machine"])
	if err != nil {
		if we, ok := err.(*WorktreeError); ok && we.Code == "bad_request" {
			rpcError(w, r, http.StatusBadRequest, we.Code, we.Message)
			return nil
		}
		worktreeHTTPError(w, r, err)
		return nil
	}
	g, err := gitWhereRepo(cwd, machine, rt.machineExec())
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}
	info, err := repoInfoOf(g, machine)
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}

	fetchError := ""
	if q["fetch"] == "1" || q["fetch"] == "true" {
		if _, err := g.Run(info.Main, worktreeFetchWait, "fetch", "--all", "--prune", "--no-tags", "--no-recurse-submodules"); err != nil {
			fetchError = err.Error()
		}
	}

	wtOut, err := g.Run(info.Main, worktreeGitTimeout, "worktree", "list", "--porcelain")
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}
	headsOut, _ := g.Run(info.Main, worktreeGitTimeout, "for-each-ref", "--format=%(refname:short)%09%(committerdate:unix)", "refs/heads")
	remotesOut, _ := g.Run(info.Main, worktreeGitTimeout, "for-each-ref", "--format=%(refname:short)%09%(committerdate:unix)", "refs/remotes")

	heads := parseForEachRef(headsOut)
	remotes := parseForEachRef(remotesOut)

	branchAt := make(map[string]int64, len(heads))
	for _, h := range heads {
		branchAt[h.name] = h.at
	}

	rawList := parseWorktreeList(wtOut)
	type wtRow struct {
		wt        Worktree
		hostPath  string
		here      bool
		workspace string
		at        int64
	}
	snap := rt.rawOrCurrentSnapshot()
	panes := rt.snapshotPanes()
	var wtRows []wtRow
	checkedByBranch := map[string]wtRow{}
	for _, wt := range rawList {
		if wt.Bare || wt.Gone {
			continue
		}
		hp := g.ToHost(wt.Path)
		row := wtRow{
			wt:        wt,
			hostPath:  hp,
			here:      sameMachinePath(wt.Path, info.Top, machine, g.ToHost),
			workspace: rt.openedAtCheckout(wt.Path, rawList, machine, g.ToHost, snap, panes),
			at:        branchAt[wt.Branch],
		}
		wtRows = append(wtRows, row)
		if wt.Branch != "" {
			if _, exists := checkedByBranch[wt.Branch]; !exists {
				checkedByBranch[wt.Branch] = row
			}
		}
	}
	sort.SliceStable(wtRows, func(i, j int) bool {
		if wtRows[i].wt.Main != wtRows[j].wt.Main {
			return wtRows[i].wt.Main
		}
		return wtRows[i].at > wtRows[j].at
	})

	wtJSON := make([]any, 0, len(wtRows))
	for _, row := range wtRows {
		o := obj(
			"path", row.hostPath,
			"branch", row.wt.Branch,
			"main", row.wt.Main,
			"here", row.here,
			"workspace", row.workspace,
			"at", float64(row.at),
		)
		wtJSON = append(wtJSON, o)
	}

	localJSON := make([]any, 0, len(heads))
	for _, h := range heads {
		checkedPath, wsID := "", ""
		if row, ok := checkedByBranch[h.name]; ok {
			checkedPath = row.hostPath
			wsID = row.workspace
		}
		localJSON = append(localJSON, obj(
			"name", h.name,
			"at", float64(h.at),
			"checked_out_path", checkedPath,
			"workspace", wsID,
		))
	}

	remoteJSON := make([]any, 0, len(remotes))
	for _, rm := range remotes {
		slash := strings.IndexByte(rm.name, '/')
		if slash <= 0 {
			continue
		}
		remoteName := rm.name[:slash]
		short := rm.name[slash+1:]
		if short == "" || short == "HEAD" {
			continue
		}
		_, localExists := branchAt[short]
		checkedPath, wsID := "", ""
		if row, ok := checkedByBranch[short]; ok {
			checkedPath = row.hostPath
			wsID = row.workspace
		}
		remoteJSON = append(remoteJSON, obj(
			"full", rm.name,
			"remote", remoteName,
			"short", short,
			"at", float64(rm.at),
			"local_exists", localExists,
			"checked_out_path", checkedPath,
			"workspace", wsID,
		))
	}

	wtRoot, _ := rt.resolveWorktreesRoot(machine)
	httpx.JSON(w, r, http.StatusOK, obj(
		"repo", info.Name,
		"main", g.ToHost(info.Main),
		"top", g.ToHost(info.Top),
		"linked", info.Linked,
		"worktrees_root", wtRoot,
		"worktrees", wtJSON,
		"local", localJSON,
		"remote", remoteJSON,
		"fetch_error", fetchError,
	))
	return nil
}

// --- 3. POST /api/herdr/worktrees/create ---

func (s *Service) worktreeCreate(w http.ResponseWriter, r *http.Request, body []byte, over bool) error {
	b, ok := b88Body(r, body, over)
	if !ok {
		return httpx.ErrDefer
	}
	rt := s.Runtime.Router
	workspace, _ := b.Val("workspace").(string)
	folder, _ := b.Val("folder").(string)
	machineParam, _ := b.Val("machine").(string)
	source, _ := b.Val("source").(string)

	cwd, machine, err := rt.resolveRepoTarget(workspace, folder, machineParam)
	if err != nil {
		if we, ok := err.(*WorktreeError); ok && we.Code == "bad_request" {
			rpcError(w, r, http.StatusBadRequest, we.Code, we.Message)
			return nil
		}
		worktreeHTTPError(w, r, err)
		return nil
	}
	g, err := gitWhereRepo(cwd, machine, rt.machineExec())
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}
	info, err := repoInfoOf(g, machine)
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}

	listCheckouts := func() ([]Worktree, error) {
		out, err := g.Run(info.Main, worktreeGitTimeout, "worktree", "list", "--porcelain")
		if err != nil {
			return nil, err
		}
		return parseWorktreeList(out), nil
	}
	localExists := func(branch string) bool {
		_, err := g.Run(info.Main, worktreeGitTimeout, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
		return err == nil
	}
	ensureParentAndTarget := func(branch string) (string, error) {
		root, err := rt.resolveWorktreesRoot(machine)
		if err != nil {
			return "", err
		}
		repoDir := strings.TrimRight(root, "/") + "/" + info.Name
		target := repoDir + "/" + worktreeSlug(branch)
		if machine == "" {
			if err := os.MkdirAll(filepath.FromSlash(repoDir), 0o755); err != nil {
				return "", &WorktreeError{"git_failed", "Cannot create worktree directory: " + err.Error()}
			}
		} else {
			ask := rt.machineExec()
			if ask == nil {
				return "", &WorktreeError{"unsupported", "That computer can’t be reached."}
			}
			if res, err := ask(machine, "mkdir -p "+machineShq(repoDir)+" 2>&1", 10); err != nil {
				return "", err
			} else if res.Code != 0 {
				return "", &WorktreeError{"git_failed", strings.TrimSpace(jsonx.DecodeUTF8(res.Stdout))}
			}
		}
		return target, nil
	}

	snap := rt.rawOrCurrentSnapshot()
	panes := rt.snapshotPanes()

	switch source {
	case "new":
		rawBranch, _ := b.Val("branch").(string)
		branchPtr, err := NormalizeBase(rawBranch)
		if err != nil {
			rpcError(w, r, http.StatusBadRequest, "invalid_params", err.Error())
			return nil
		}
		if branchPtr == nil || *branchPtr == "" {
			rpcError(w, r, http.StatusBadRequest, "bad_request", "branch is required")
			return nil
		}
		branch := *branchPtr
		if localExists(branch) {
			rpcError(w, r, http.StatusConflict, "branch_exists", fmt.Sprintf("Branch %s already exists.", branch))
			return nil
		}
		target, err := ensureParentAndTarget(branch)
		if err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		if _, err := g.Run(info.Top, worktreeAddWait, "worktree", "add", "-b", branch, target, "HEAD"); err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		rt.getRepoStatusCache().invalidateAll()
		httpx.JSON(w, r, http.StatusOK, obj(
			"ok", true,
			"path", g.ToHost(target),
			"branch", branch,
			"workspace", "",
			"existing", false,
			"machine", machine,
		))
		return nil

	case "local":
		rawBranch, _ := b.Val("branch").(string)
		branchPtr, err := NormalizeBase(rawBranch)
		if err != nil {
			rpcError(w, r, http.StatusBadRequest, "invalid_params", err.Error())
			return nil
		}
		if branchPtr == nil || *branchPtr == "" {
			rpcError(w, r, http.StatusBadRequest, "bad_request", "branch is required")
			return nil
		}
		branch := *branchPtr
		all, err := listCheckouts()
		if err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		for _, wt := range all {
			if wt.Bare || wt.Gone {
				continue
			}
			if wt.Branch == branch {
				wsID := rt.openedAtCheckout(wt.Path, all, machine, g.ToHost, snap, panes)
				httpx.JSON(w, r, http.StatusOK, obj(
					"ok", true,
					"path", g.ToHost(wt.Path),
					"branch", branch,
					"workspace", wsID,
					"existing", true,
					"machine", machine,
				))
				return nil
			}
		}
		if !localExists(branch) {
			rpcError(w, r, http.StatusConflict, "branch_not_found", fmt.Sprintf("Local branch %s does not exist.", branch))
			return nil
		}
		target, err := ensureParentAndTarget(branch)
		if err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		if _, err := g.Run(info.Top, worktreeAddWait, "worktree", "add", target, branch); err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		rt.getRepoStatusCache().invalidateAll()
		httpx.JSON(w, r, http.StatusOK, obj(
			"ok", true,
			"path", g.ToHost(target),
			"branch", branch,
			"workspace", "",
			"existing", false,
			"machine", machine,
		))
		return nil

	case "remote":
		rawRef, _ := b.Val("remote_ref").(string)
		refPtr, err := NormalizeBase(rawRef)
		if err != nil {
			rpcError(w, r, http.StatusBadRequest, "invalid_params", err.Error())
			return nil
		}
		if refPtr == nil || *refPtr == "" {
			rpcError(w, r, http.StatusBadRequest, "bad_request", "remote_ref is required")
			return nil
		}
		remoteRef := *refPtr
		slash := strings.IndexByte(remoteRef, '/')
		if slash <= 0 || slash == len(remoteRef)-1 {
			rpcError(w, r, http.StatusBadRequest, "invalid_params", "remote_ref must be <remote>/<branch>")
			return nil
		}
		short := remoteRef[slash+1:]
		if short == "HEAD" {
			rpcError(w, r, http.StatusBadRequest, "invalid_params", "remote_ref cannot be HEAD")
			return nil
		}
		if _, err := NormalizeBase(short); err != nil {
			rpcError(w, r, http.StatusBadRequest, "invalid_params", err.Error())
			return nil
		}
		all, err := listCheckouts()
		if err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		for _, wt := range all {
			if wt.Bare || wt.Gone {
				continue
			}
			if wt.Branch == short {
				wsID := rt.openedAtCheckout(wt.Path, all, machine, g.ToHost, snap, panes)
				httpx.JSON(w, r, http.StatusOK, obj(
					"ok", true,
					"path", g.ToHost(wt.Path),
					"branch", short,
					"workspace", wsID,
					"existing", true,
					"machine", machine,
				))
				return nil
			}
		}
		target, err := ensureParentAndTarget(short)
		if err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		if localExists(short) {
			_, err = g.Run(info.Top, worktreeAddWait, "worktree", "add", target, short)
		} else {
			_, err = g.Run(info.Top, worktreeAddWait, "worktree", "add", "--track", "-b", short, target, remoteRef)
		}
		if err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		rt.getRepoStatusCache().invalidateAll()
		httpx.JSON(w, r, http.StatusOK, obj(
			"ok", true,
			"path", g.ToHost(target),
			"branch", short,
			"workspace", "",
			"existing", false,
			"machine", machine,
		))
		return nil

	case "open":
		wantPath, _ := b.Val("path").(string)
		wantPath = strings.TrimSpace(wantPath)
		if wantPath == "" {
			rpcError(w, r, http.StatusBadRequest, "bad_request", "path is required")
			return nil
		}
		all, err := listCheckouts()
		if err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		for _, wt := range all {
			if wt.Bare || wt.Gone {
				continue
			}
			hp := g.ToHost(wt.Path)
			if sameMachinePath(wt.Path, wantPath, machine, g.ToHost) || (machine == "" && sameFolder(hp, wantPath)) {
				wsID := rt.openedAtCheckout(wt.Path, all, machine, g.ToHost, snap, panes)
				httpx.JSON(w, r, http.StatusOK, obj(
					"ok", true,
					"path", hp,
					"branch", wt.Branch,
					"workspace", wsID,
					"existing", true,
					"machine", machine,
				))
				return nil
			}
		}
		rpcError(w, r, http.StatusConflict, "not_found", "Worktree checkout not found.")
		return nil

	default:
		rpcError(w, r, http.StatusBadRequest, "bad_request", "source must be new, local, remote, or open")
		return nil
	}
}

// --- 4. Submodule unpushed check & GET /api/herdr/worktrees/remove-info ---

type wtSubmodule struct {
	name   string
	dir    string
	pinned string
}

func collectSubmodules(g GitRun, gitDir string, configArgs []string, parent string, out *[]wtSubmodule) {
	args := append([]string{"--git-dir", gitDir, "config"}, configArgs...)
	args = append(args, "-z", "--get-regexp", `^submodule\..*\.path$`)
	raw, err := g.Run(gitDir, worktreeGitTimeout, args...)
	if err != nil || raw == "" {
		return
	}
	for _, rec := range strings.Split(raw, "\x00") {
		if rec == "" {
			continue
		}
		key, subPath, ok := strings.Cut(rec, "\n")
		if !ok {
			continue
		}
		if !strings.HasPrefix(key, "submodule.") || !strings.HasSuffix(key, ".path") {
			continue
		}
		name := key[len("submodule.") : len(key)-len(".path")]
		dir := strings.TrimRight(gitDir, `/\`) + "/modules/" + name
		if _, err := g.Run(gitDir, worktreeGitTimeout, "--git-dir", dir, "rev-parse", "--git-dir"); err != nil {
			continue // never checked out
		}
		pinned := ""
		if p, err := g.Run(gitDir, worktreeGitTimeout, "--git-dir", gitDir, "rev-parse", "HEAD:"+subPath); err == nil {
			pinned = strings.TrimSpace(p)
		}
		fullName := parent + name
		*out = append(*out, wtSubmodule{name: fullName, dir: dir, pinned: pinned})
		if _, err := g.Run(gitDir, worktreeGitTimeout, "--git-dir", dir, "cat-file", "-e", "HEAD:.gitmodules"); err == nil {
			collectSubmodules(g, dir, []string{"--blob", "HEAD:.gitmodules"}, fullName+"/", out)
		}
	}
}

func checkWorktreeSubmodules(g GitRun, top string) ([]wtSubmodule, []string, error) {
	gitDirOut, err := g.Run(top, worktreeGitTimeout, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, nil, err
	}
	gitDir := strings.TrimRight(gitDirOut, "\r\n")
	var mods []wtSubmodule
	collectSubmodules(g, gitDir, []string{"--file", strings.TrimRight(top, `/\`) + "/.gitmodules"}, "", &mods)
	unpushed := []string{}
	for _, m := range mods {
		args := []string{"--git-dir", m.dir, "rev-list", "-n1", "--all", "--not", "--remotes"}
		if m.pinned != "" {
			args = append(args, m.pinned)
		}
		out, err := g.Run(gitDir, worktreeGitTimeout, args...)
		if err != nil {
			return mods, unpushed, fmt.Errorf("couldn't check submodule %s: %w", m.name, err)
		}
		if strings.TrimSpace(out) != "" {
			unpushed = append(unpushed, m.name)
		}
	}
	return mods, unpushed, nil
}

func parseWorktreeLockReason(porcelain, targetPath, machine string, toHost func(string) string) (bool, string) {
	for _, block := range strings.Split(strings.ReplaceAll(porcelain, "\r\n", "\n"), "\n\n") {
		lines := strings.Split(block, "\n")
		var path string
		locked := false
		reason := ""
		for _, l := range lines {
			if p, ok := strings.CutPrefix(l, "worktree "); ok {
				path = p
			} else if l == "locked" {
				locked = true
			} else if r, ok := strings.CutPrefix(l, "locked "); ok {
				locked = true
				reason = strings.TrimSpace(r)
			}
		}
		if path != "" && sameMachinePath(path, targetPath, machine, toHost) {
			return locked, reason
		}
	}
	return false, ""
}

func (s *Service) worktreeRemoveInfo(w http.ResponseWriter, r *http.Request, _ []byte, _ bool) error {
	q, ok := paneQuery(r)
	if !ok {
		return httpx.ErrDefer
	}
	if q["workspace"] == "" {
		rpcError(w, r, http.StatusBadRequest, "bad_request", "workspace is required")
		return nil
	}
	rt := s.Runtime.Router
	cwd, machine, found := rt.WorkspaceFolder(q["workspace"], nil)
	if !found || cwd == "" {
		worktreeHTTPError(w, r, &WorktreeError{"no_folder", "This workspace has no folder."})
		return nil
	}
	g, err := gitWhereRepo(cwd, machine, rt.machineExec())
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}
	info, err := repoInfoOf(g, machine)
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}

	dirty := false
	if statusOut, err := g.Run(info.Top, worktreeGitTimeout, "--no-optional-locks", "-c", "core.fsmonitor=false", "status", "--porcelain"); err == nil {
		dirty = strings.TrimSpace(statusOut) != ""
	}
	branch := ""
	if headOut, err := g.Run(info.Top, worktreeGitTimeout, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		b := strings.TrimSpace(headOut)
		if b != "" && b != "HEAD" {
			branch = b
		}
	}
	_, unpushed, _ := checkWorktreeSubmodules(g, info.Top)
	if unpushed == nil {
		unpushed = []string{}
	}
	locked, lockReason := false, ""
	if wtOut, err := g.Run(info.Main, worktreeGitTimeout, "worktree", "list", "--porcelain"); err == nil {
		locked, lockReason = parseWorktreeLockReason(wtOut, info.Top, machine, g.ToHost)
	}

	httpx.JSON(w, r, http.StatusOK, obj(
		"repo", info.Name,
		"main", g.ToHost(info.Main),
		"top", g.ToHost(info.Top),
		"linked", info.Linked,
		"branch", branch,
		"dirty", dirty,
		"locked", locked,
		"lock_reason", lockReason,
		"unpushed_submodules", strs(unpushed),
	))
	return nil
}

// --- 5. Extended POST /api/herdr/worktrees/remove & POST /api/herdr/worktrees/delete-branch ---

// RemoveWorktreeOptions configures extended worktree removal.
type RemoveWorktreeOptions struct {
	Also         []string
	DeleteBranch bool
	Force        bool
	ForceBranch  bool
	ArchiveAgy   bool
}

func (s *Service) worktreeRemoveExtended(w http.ResponseWriter, r *http.Request, b *jsonx.Object) error {
	workspace, _ := b.Val("workspace").(string)
	var also []string
	if ids, _ := b.Val("also").([]any); len(ids) > 0 {
		for _, v := range ids {
			if id, _ := v.(string); id != "" && id != workspace {
				also = append(also, id)
			}
		}
	}
	opts := RemoveWorktreeOptions{
		Also:         also,
		DeleteBranch: b.Val("delete_branch") == true,
		Force:        b.Val("force") == true,
		ForceBranch:  b.Val("force_branch") == true,
		ArchiveAgy:   b.Val("archive_agy") == true,
	}
	rt := s.Runtime.Router
	cwd, machine, ok := rt.WorkspaceFolder(workspace, nil)
	if !ok || cwd == "" {
		worktreeHTTPError(w, r, &WorktreeError{"no_folder", "This workspace has no folder."})
		return nil
	}
	g, err := gitWhereRepo(cwd, machine, rt.machineExec())
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}
	info, err := repoInfoOf(g, machine)
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}
	if !info.Linked {
		worktreeHTTPError(w, r, &WorktreeError{"not_worktree", "This workspace isn’t in a worktree of its own."})
		return nil
	}
	wtOut, err := g.Run(info.Main, worktreeGitTimeout, "worktree", "list", "--porcelain")
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}
	list := parseWorktreeList(wtOut)
	here := -1
	for i := range list {
		if sameMachinePath(list[i].Path, info.Top, machine, g.ToHost) {
			here = i
			break
		}
	}
	if here < 0 || list[here].Main {
		worktreeHTTPError(w, r, &WorktreeError{"not_worktree", "This workspace isn’t in a worktree of its own."})
		return nil
	}
	t := list[here]
	if t.Locked {
		worktreeHTTPError(w, r, &WorktreeError{"locked", "The worktree is locked: `git worktree unlock` it first."})
		return nil
	}
	at, host := t.Path, g.ToHost(t.Path)
	mainHost := g.ToHost(info.Main)

	// Check busy agents / other workspaces open in this worktree.
	in := func(p *jsonx.Object) bool {
		pcwd, _ := strAt(p, "cwd")
		id, _ := strAt(p, "pane_id")
		if pcwd == "" || MachineOf(rt.remoteAddress(id)) != machine {
			return false
		}
		return machine == "" && inFolder(pcwd, host) || machine != "" && (pcwd == at || strings.HasPrefix(pcwd, at+"/"))
	}
	panesByWs := map[string][]*jsonx.Object{}
	for _, x := range rt.snapshotPanes() {
		p := objOf(x)
		ws, _ := strAt(p, "workspace_id")
		panesByWs[ws] = append(panesByWs[ws], p)
	}
	mine := []string{workspace}
	for _, id := range opts.Also {
		if len(panesByWs[id]) > 0 && !slices.ContainsFunc(panesByWs[id], func(p *jsonx.Object) bool { return !in(p) }) {
			mine = append(mine, id)
		}
	}
	for ws, plist := range panesByWs {
		for _, p := range plist {
			if slices.Contains(mine, ws) {
				if st, _ := strAt(p, "agent_status"); st == "working" {
					worktreeHTTPError(w, r, &WorktreeError{"busy", "An agent is working in this worktree."})
					return nil
				}
			} else if in(p) {
				worktreeHTTPError(w, r, &WorktreeError{"in_use", "Another workspace has a chat or terminal open in this worktree."})
				return nil
			}
		}
	}

	// Submodule check (when delete_branch or !force) and cleanliness check.
	mods, unpushed, subErr := checkWorktreeSubmodules(g, at)
	if subErr != nil && !opts.Force {
		worktreeHTTPError(w, r, &WorktreeError{"git_failed", subErr.Error()})
		return nil
	}
	if !opts.Force {
		if len(unpushed) > 0 {
			e := obj("code", "submodule_unpushed", "message", fmt.Sprintf("Submodule %s has commits that aren’t pushed anywhere.", strings.Join(unpushed, ", ")))
			httpx.JSON(w, r, http.StatusConflict, obj("error", e, "submodules", strs(unpushed)))
			return nil
		}
		if err := worktreeClean(g, t, at); err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
	}

	removeArgs := []string{"worktree", "remove"}
	if opts.Force || len(mods) > 0 {
		removeArgs = append(removeArgs, "--force")
	}
	removeArgs = append(removeArgs, at)
	remove := func() error {
		_, err := g.Run(info.Main, 2*time.Minute, removeArgs...)
		return err
	}
	shut := func() error {
		for _, id := range mine {
			if _, err := rt.CallDirect("workspace.close", obj("workspace_id", id), 15*time.Second); err != nil {
				return err
			}
		}
		return nil
	}

	if machine == "" && runtime.GOOS == "windows" {
		if err := shut(); err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		var rmErr error
		for i := 0; ; i++ {
			if rmErr = remove(); rmErr == nil || i == 5 {
				break
			}
			time.Sleep(time.Second)
		}
		if rmErr != nil {
			worktreeHTTPError(w, r, rmErr)
			return nil
		}
	} else {
		if err := remove(); err != nil {
			worktreeHTTPError(w, r, err)
			return nil
		}
		if err := shut(); err != nil {
			worktreeHTTPError(w, r, &WorktreeError{"close_failed", "The worktree is removed, but its workspace didn’t close: " + err.Error()})
			return nil
		}
	}
	rt.logf("[herdr] removed worktree %s (%s)", host, t.Branch)
	rt.getRepoStatusCache().invalidateAll()

	if opts.ArchiveAgy {
		archiveAgyConversations(at, host, machine, agyRootDir(rt.home()), rt.machineExec())
	}

	branchDeleted := false
	if opts.DeleteBranch && t.Branch != "" {
		flag := "-d"
		if opts.ForceBranch {
			flag = "-D"
		}
		if _, err := g.Run(info.Main, worktreeGitTimeout, "branch", flag, t.Branch); err != nil {
			if !opts.ForceBranch {
				e := obj("code", "branch_unmerged", "message", err.Error())
				httpx.JSON(w, r, http.StatusConflict, obj(
					"error", e,
					"worktree_removed", true,
					"path", host,
					"branch", t.Branch,
					"main", mainHost,
					"machine", machine,
				))
				return nil
			}
			e := obj("code", "git_failed", "message", err.Error())
			httpx.JSON(w, r, http.StatusConflict, obj(
				"error", e,
				"worktree_removed", true,
				"path", host,
				"branch", t.Branch,
				"main", mainHost,
				"machine", machine,
			))
			return nil
		}
		branchDeleted = true
	}

	httpx.JSON(w, r, http.StatusOK, obj(
		"ok", true,
		"path", host,
		"branch", t.Branch,
		"worktree_removed", true,
		"branch_deleted", branchDeleted,
	))
	return nil
}

func (s *Service) worktreeDeleteBranch(w http.ResponseWriter, r *http.Request, body []byte, over bool) error {
	b, ok := b88Body(r, body, over)
	if !ok {
		return httpx.ErrDefer
	}
	rt := s.Runtime.Router
	rawBranch, _ := b.Val("branch").(string)
	branchPtr, err := NormalizeBase(rawBranch)
	if err != nil {
		rpcError(w, r, http.StatusBadRequest, "invalid_params", err.Error())
		return nil
	}
	if branchPtr == nil || *branchPtr == "" {
		rpcError(w, r, http.StatusBadRequest, "bad_request", "branch is required")
		return nil
	}
	branch := *branchPtr
	mainPath, _ := b.Val("main").(string)
	workspace, _ := b.Val("workspace").(string)
	machineParam, _ := b.Val("machine").(string)
	force := b.Val("force") == true

	cwd, machine, err := rt.resolveRepoTarget(workspace, mainPath, machineParam)
	if err != nil {
		if we, ok := err.(*WorktreeError); ok && we.Code == "bad_request" {
			rpcError(w, r, http.StatusBadRequest, "bad_request", "main or workspace is required")
			return nil
		}
		worktreeHTTPError(w, r, err)
		return nil
	}
	g, err := gitWhereRepo(cwd, machine, rt.machineExec())
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}
	info, err := repoInfoOf(g, machine)
	if err != nil {
		worktreeHTTPError(w, r, err)
		return nil
	}
	flag := "-d"
	if force {
		flag = "-D"
	}
	if _, err := g.Run(info.Main, worktreeGitTimeout, "branch", flag, branch); err != nil {
		code := "git_failed"
		if !force {
			code = "branch_unmerged"
		}
		rpcError(w, r, http.StatusConflict, code, err.Error())
		return nil
	}
	rt.getRepoStatusCache().invalidateAll()
	httpx.JSON(w, r, http.StatusOK, obj("ok", true, "branch", branch))
	return nil
}

// --- 6. Best-effort Antigravity CLI (agy) conversation archiving ---

// agyRootOverride allows tests to point agy archiving at a temp directory.
var agyRootOverride string

func agyRootDir(home string) string {
	if agyRootOverride != "" {
		return agyRootOverride
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

const remoteArchiveAgyScript = `import glob, json, os, sqlite3, sys, urllib.parse, urllib.request
top = os.path.normpath(sys.argv[1]).rstrip('/')
root = os.path.expanduser('~/.gemini/antigravity-cli')
db = os.path.join(root, 'conversation_summaries.db')
if not os.path.exists(db): sys.exit(0)
targets = []
con = sqlite3.connect(f'file:{db}?mode=ro', uri=True, timeout=2)
try:
  for cid, uris in con.execute('SELECT conversation_id, workspace_uris FROM conversation_summaries'):
    if not uris: continue
    try: arr = json.loads(uris)
    except Exception: continue
    paths = [os.path.normpath(urllib.parse.unquote(u[7:])).rstrip('/') for u in arr if isinstance(u, str) and u.startswith('file://')]
    if paths and all(p == top or p.startswith(top + '/') for p in paths): targets.append(cid)
finally:
  con.close()
if not targets: sys.exit(0)
daemon = os.path.join(root, 'daemon')
candidates = [os.path.join(daemon, 'cli-server.json')] + sorted(glob.glob(os.path.join(daemon, 'cli_*.json')))
endpoint = None
for path in candidates:
  try:
    cfg = json.load(open(path))
    pid, port, token = cfg.get('pid'), cfg.get('port') or cfg.get('httpPort'), cfg.get('csrfToken')
    if pid and port and token:
      os.kill(pid, 0)
      endpoint = (port, token)
      break
  except Exception:
    continue
if not endpoint: sys.exit(0)
port, token = endpoint
url = f'http://127.0.0.1:{port}/product.v1.ConversationService/UpdateConversation'
headers = {'Content-Type': 'application/json', 'Connect-Protocol-Version': '1', 'x-antigravity-csrf-token': token}
for cid in targets:
  try:
    body = json.dumps({'conversationId': cid, 'annotations': {'archived': True}}).encode()
    req = urllib.request.Request(url, data=body, headers=headers, method='POST')
    with urllib.request.urlopen(req, timeout=3): pass
  except Exception:
    pass
`

func archiveAgyConversations(remoteTop, hostTop, machine, agyRoot string, ask MachineExec) {
	if machine != "" {
		if ask == nil || !strings.HasPrefix(remoteTop, "/") {
			return
		}
		top := strings.TrimRight(remoteTop, "/")
		_, _ = ask(machine, "python3 -c "+machineShq(remoteArchiveAgyScript)+" "+machineShq(top)+" >/dev/null 2>&1 || true", 10)
		return
	}
	if agyRoot == "" || hostTop == "" {
		return
	}
	archiveAgyLocal(hostTop, agyRoot, worktreePidAlive)
}

func archiveAgyLocal(top, agyRoot string, pidAlive func(int) bool) int {
	cleanTop := strings.TrimRight(filepath.Clean(top), string(filepath.Separator))
	if cleanTop == "" {
		return 0
	}
	dbPath := filepath.Join(agyRoot, "conversation_summaries.db")
	if _, err := os.Stat(dbPath); err != nil {
		return 0
	}
	targets := findAgyConversationsInWorktree(dbPath, cleanTop)
	if len(targets) == 0 {
		return 0
	}
	port, token, ok := findAgyDaemonEndpoint(filepath.Join(agyRoot, "daemon"), pidAlive)
	if !ok {
		return 0
	}
	client := &http.Client{Timeout: 3 * time.Second}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/product.v1.ConversationService/UpdateConversation", port)
	archived := 0
	for _, cid := range targets {
		payload, err := json.Marshal(map[string]any{
			"conversationId": cid,
			"annotations":    map[string]any{"archived": true},
		})
		if err != nil {
			continue
		}
		req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Connect-Protocol-Version", "1")
		req.Header.Set("x-antigravity-csrf-token", token)
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			archived++
		}
	}
	return archived
}

func findAgyConversationsInWorktree(dbPath, cleanTop string) []string {
	db, err := sqlite3.OpenFlags(dbPath, sqlite3.OPEN_READONLY)
	if err != nil {
		return nil
	}
	defer db.Close()
	_ = db.BusyTimeout(2 * time.Second)
	st, _, err := db.Prepare("SELECT conversation_id, workspace_uris FROM conversation_summaries")
	if err != nil {
		return nil
	}
	defer st.Close()
	normTop := strings.TrimRight(strings.ReplaceAll(cleanTop, `\`, "/"), "/")
	var targets []string
	for st.Step() {
		cid := st.ColumnText(0)
		urisRaw := st.ColumnText(1)
		if cid == "" || urisRaw == "" {
			continue
		}
		var arr []any
		if err := json.Unmarshal([]byte(urisRaw), &arr); err != nil {
			continue
		}
		var paths []string
		for _, item := range arr {
			u, ok := item.(string)
			if !ok || !strings.HasPrefix(u, "file://") {
				continue
			}
			decoded, err := url.PathUnescape(u[len("file://"):])
			if err != nil {
				decoded = u[len("file://"):]
			}
			p := strings.TrimRight(strings.ReplaceAll(filepath.Clean(decoded), `\`, "/"), "/")
			paths = append(paths, p)
		}
		if len(paths) == 0 {
			continue
		}
		allInside := true
		for _, p := range paths {
			if p != normTop && !strings.HasPrefix(p, normTop+"/") {
				allInside = false
				break
			}
		}
		if allInside {
			targets = append(targets, cid)
		}
	}
	return targets
}

func findAgyDaemonEndpoint(daemonDir string, pidAlive func(int) bool) (int, string, bool) {
	candidates := []string{filepath.Join(daemonDir, "cli-server.json")}
	if matches, err := filepath.Glob(filepath.Join(daemonDir, "cli_*.json")); err == nil {
		sort.Strings(matches)
		candidates = append(candidates, matches...)
	}
	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var cfg struct {
			PID       int    `json:"pid"`
			Port      int    `json:"port"`
			HTTPPort  int    `json:"httpPort"`
			CSRFToken string `json:"csrfToken"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			continue
		}
		port := cfg.Port
		if port == 0 {
			port = cfg.HTTPPort
		}
		if cfg.PID <= 0 || port <= 0 || cfg.CSRFToken == "" {
			continue
		}
		if pidAlive != nil && !pidAlive(cfg.PID) {
			continue
		}
		return port, cfg.CSRFToken, true
	}
	return 0, "", false
}
