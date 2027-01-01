package herdr

import (
	"testing"
)

func TestRepoBaseName(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"/code/alma", "alma"},
		{"/code/alma/", "alma"},
		{"/code/alma/.git", "alma"},
		{"/code/alma/.bare", "alma"},
		{"/code/alma.git", "alma"},
		{`C:\Users\dev\alma\`, "alma"},
		{`C:\Users\dev\alma\.git`, "alma"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := RepoBaseName(tc.in); got != tc.want {
			t.Errorf("RepoBaseName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildRepoTreeGroupingAndVirtualParent(t *testing.T) {
	spaces := []Workspace{
		// Worktree appears BEFORE its main checkout in input order.
		{ID: "wt1", Label: "feat-auth", Folder: "/wt/alma/feat-auth", GitRepo: true, WorktreeOf: "/code/alma"},
		// Standalone non-git workspace.
		{ID: "notes", Label: "notes", Folder: "/Users/dev/notes"},
		// Main checkout of alma.
		{ID: "main", Label: "alma", Folder: "/code/alma/", GitRepo: true},
		// Second worktree of alma.
		{ID: "wt2", Label: "fix-ui", Folder: "/wt/alma/fix-ui", GitRepo: true, WorktreeOf: "/code/alma"},
		// Worktrees for a repo whose main checkout is NOT open (virtual parent).
		{ID: "v1", Label: "spike", Folder: "/wt/herdr/spike", GitRepo: true, WorktreeOf: "/code/herdr"},
		{ID: "v2", Label: "cleanup", Folder: "/wt/herdr/cleanup", GitRepo: true, WorktreeOf: "/code/herdr"},
		// Git repo with no linked worktrees.
		{ID: "solo", Label: "docs", Folder: "/code/docs", GitRepo: true},
	}

	gitInfo := map[string]RepoGitStatus{
		"main": {WorkspaceID: "main", RepoName: "alma", MainPath: "/code/alma", Branch: "main", Ahead: 1, GitRepo: true},
		"wt1":  {WorkspaceID: "wt1", RepoName: "alma", MainPath: "/code/alma", Branch: "feat-auth", Ahead: 2, Behind: 1, Linked: true, GitRepo: true},
		"wt2":  {WorkspaceID: "wt2", RepoName: "alma", MainPath: "/code/alma", Branch: "fix-ui", Linked: true, GitRepo: true},
		"v1":   {WorkspaceID: "v1", RepoName: "herdr-app", MainPath: "/code/herdr", Branch: "spike", Linked: true, GitRepo: true},
	}

	groups := BuildRepoTree(spaces, gitInfo, false)
	if len(groups) != 4 {
		t.Fatalf("got %d groups, want 4: %+v", len(groups), groups)
	}

	// Group 0: alma (stood where wt1 first appeared, promoted when main arrived).
	g0 := groups[0]
	if g0.Name != "alma" || g0.Standalone || g0.IsVirtual() {
		t.Errorf("g0 = %+v, want non-virtual repo alma", g0)
	}
	if g0.MainWorkspace == nil || g0.MainWorkspace.ID != "main" {
		t.Errorf("g0.MainWorkspace = %+v, want main", g0.MainWorkspace)
	}
	if g0.MainGit.Ahead != 1 || g0.MainGit.Branch != "main" {
		t.Errorf("g0.MainGit = %+v", g0.MainGit)
	}
	if len(g0.Worktrees) != 2 {
		t.Fatalf("g0.Worktrees len = %d, want 2", len(g0.Worktrees))
	}
	if g0.Worktrees[0].Workspace.ID != "wt1" || g0.Worktrees[0].IsLast {
		t.Errorf("g0.Worktrees[0] = %+v, want wt1 IsLast=false", g0.Worktrees[0])
	}
	if g0.Worktrees[1].Workspace.ID != "wt2" || !g0.Worktrees[1].IsLast {
		t.Errorf("g0.Worktrees[1] = %+v, want wt2 IsLast=true", g0.Worktrees[1])
	}
	if !g0.ContainsWorkspace("wt2") || !g0.ContainsWorkspace("main") || g0.ContainsWorkspace("notes") {
		t.Errorf("ContainsWorkspace failed on g0")
	}

	// Group 1: notes (standalone non-git).
	g1 := groups[1]
	if !g1.Standalone || g1.IsVirtual() || g1.MainWorkspace == nil || g1.MainWorkspace.ID != "notes" || len(g1.Worktrees) != 0 {
		t.Errorf("g1 = %+v, want standalone notes", g1)
	}

	// Group 2: herdr-app (virtual parent, 2 worktrees).
	g2 := groups[2]
	if !g2.IsVirtual() || g2.Standalone || g2.MainWorkspace != nil {
		t.Errorf("g2 = %+v, want virtual group", g2)
	}
	if g2.Name != "herdr-app" || g2.MainPath != "/code/herdr" {
		t.Errorf("g2 Name/MainPath = %q / %q", g2.Name, g2.MainPath)
	}
	if len(g2.Worktrees) != 2 || g2.Worktrees[0].IsLast || !g2.Worktrees[1].IsLast {
		t.Errorf("g2.Worktrees = %+v", g2.Worktrees)
	}

	// Group 3: docs (git repo with 0 worktrees).
	g3 := groups[3]
	if g3.Standalone || g3.IsVirtual() || g3.Name != "docs" || g3.HasWorktrees() {
		t.Errorf("g3 = %+v, want repo docs with no worktrees", g3)
	}
}

func TestBuildRepoTreeVirtualFallbackNameWithoutGitInfo(t *testing.T) {
	spaces := []Workspace{
		{ID: "wt", Label: "feat/foo", Folder: "/wt/proj/feat-foo", GitRepo: true, WorktreeOf: "/code/my-repo"},
	}
	groups := BuildRepoTree(spaces, nil, false)
	if len(groups) != 1 {
		t.Fatalf("len = %d, want 1", len(groups))
	}
	g := groups[0]
	if !g.IsVirtual() || g.Name != "my-repo" || g.MainPath != "/code/my-repo" {
		t.Errorf("virtual group = %+v", g)
	}
	if len(g.Worktrees) != 1 || !g.Worktrees[0].IsLast {
		t.Errorf("worktrees = %+v", g.Worktrees)
	}
}

func TestBuildRepoTreeMultiMachineAndWindowsPaths(t *testing.T) {
	spaces := []Workspace{
		{ID: "remote-wt", Label: "fix", Folder: "/wt/fix", GitRepo: true, WorktreeOf: "/code/alma", Machine: "box"},
		{ID: "local-main", Label: "alma", Folder: "/code/alma", GitRepo: true},
		{ID: "win-wt", Label: "win-feat", Folder: `C:\wt\x`, GitRepo: true, WorktreeOf: "C:/code/winapp", Machine: "win"},
		{ID: "win-main", Label: "winapp", Folder: `c:\code\winapp\`, GitRepo: true, Machine: "win"},
	}
	groups := BuildRepoTree(spaces, nil, false)
	if len(groups) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(groups), groups)
	}
	// Remote worktree must NOT merge into local main checkout of the same path.
	if !groups[0].IsVirtual() || groups[0].Machine != "box" {
		t.Errorf("groups[0] = %+v, want virtual on box", groups[0])
	}
	if groups[1].Machine != "" || groups[1].HasWorktrees() {
		t.Errorf("groups[1] = %+v, want local alma with 0 worktrees", groups[1])
	}
	// Windows backslash/slash and case normalize together.
	if groups[2].Machine != "win" || groups[2].MainWorkspace == nil || groups[2].MainWorkspace.ID != "win-main" || len(groups[2].Worktrees) != 1 {
		t.Errorf("groups[2] = %+v, want winapp with 1 worktree", groups[2])
	}

	byMachine := GroupReposByMachine(groups)
	if len(byMachine) != 3 || byMachine[0].Machine != "" || byMachine[1].Machine != "box" || byMachine[2].Machine != "win" {
		t.Errorf("GroupReposByMachine = %+v", byMachine)
	}
}

func TestBuildRepoTreeByNameSorting(t *testing.T) {
	spaces := []Workspace{
		{ID: "z", Label: "zeta", Folder: "/code/zeta", GitRepo: true},
		{ID: "a-wt2", Label: "z-branch", Folder: "/wt/alpha/z", GitRepo: true, WorktreeOf: "/code/alpha"},
		{ID: "a-wt1", Label: "a-branch", Folder: "/wt/alpha/a", GitRepo: true, WorktreeOf: "/code/alpha"},
		{ID: "a", Label: "alpha", Folder: "/code/alpha", GitRepo: true},
	}
	groups := BuildRepoTree(spaces, nil, true)
	if len(groups) != 2 || groups[0].Name != "alpha" || groups[1].Name != "zeta" {
		t.Fatalf("sorted groups = %+v", groups)
	}
	wt := groups[0].Worktrees
	if len(wt) != 2 || wt[0].Workspace.ID != "a-wt1" || wt[0].IsLast || wt[1].Workspace.ID != "a-wt2" || !wt[1].IsLast {
		t.Errorf("sorted worktrees = %+v", wt)
	}
}

func TestBuildRepoTreeDuplicateMainNotDropped(t *testing.T) {
	spaces := []Workspace{
		{ID: "m1", Label: "alma", Folder: "/code/alma", GitRepo: true},
		{ID: "m2", Label: "alma-2", Folder: "/code/alma", GitRepo: true},
		{ID: "wt", Label: "feat", Folder: "/wt/feat", GitRepo: true, WorktreeOf: "/code/alma"},
	}
	groups := BuildRepoTree(spaces, nil, false)
	if len(groups) != 2 {
		t.Fatalf("len = %d, want 2", len(groups))
	}
	if groups[0].MainWorkspace.ID != "m1" || len(groups[0].Worktrees) != 1 {
		t.Errorf("groups[0] = %+v", groups[0])
	}
	if groups[1].MainWorkspace.ID != "m2" || len(groups[1].Worktrees) != 0 {
		t.Errorf("groups[1] = %+v", groups[1])
	}
}

func TestFormatGitTail(t *testing.T) {
	cases := []struct {
		name       string
		wsTitle    string
		repoName   string
		branch     string
		ahead      int
		behind     int
		isWorktree bool
		wantLabel  string
		wantAhead  int
		wantBehind int
	}{
		{
			name: "main branch same repo omitted",
			wsTitle: "alma", repoName: "alma", branch: "main", ahead: 0, behind: 0, isWorktree: false,
			wantLabel: "", wantAhead: 0, wantBehind: 0,
		},
		{
			name: "master branch omitted keeps ahead behind",
			wsTitle: "alma", repoName: "alma", branch: "master", ahead: 2, behind: 1, isWorktree: false,
			wantLabel: "", wantAhead: 2, wantBehind: 1,
		},
		{
			name: "different workspace title shows repo and feature branch",
			wsTitle: "backend", repoName: "herdr", branch: "spike", ahead: 2, behind: 1, isWorktree: false,
			wantLabel: "herdr · spike", wantAhead: 2, wantBehind: 1,
		},
		{
			name: "worktree omits repo name",
			wsTitle: "backend", repoName: "herdr", branch: "spike", ahead: 3, behind: 0, isWorktree: true,
			wantLabel: "spike", wantAhead: 3, wantBehind: 0,
		},
		{
			name: "worktree named after branch omits both",
			wsTitle: "feat/auth", repoName: "alma", branch: "feat/auth", ahead: 1, behind: 0, isWorktree: true,
			wantLabel: "", wantAhead: 1, wantBehind: 0,
		},
		{
			name: "leading emoji stripped when matching repo and branch",
			wsTitle: "🚀 alma", repoName: "alma", branch: "feat-1", ahead: 0, behind: 0, isWorktree: false,
			wantLabel: "feat-1", wantAhead: 0, wantBehind: 0,
		},
		{
			name: "leading emoji stripped when matching worktree branch",
			wsTitle: "✨ spike", repoName: "herdr", branch: "spike", ahead: 0, behind: 2, isWorktree: true,
			wantLabel: "", wantAhead: 0, wantBehind: 2,
		},
		{
			name: "detached head shown",
			wsTitle: "alma", repoName: "alma", branch: "(detached)", ahead: 0, behind: 0, isWorktree: false,
			wantLabel: "(detached)", wantAhead: 0, wantBehind: 0,
		},
		{
			name: "negative counts clamped to zero",
			wsTitle: "alma", repoName: "alma", branch: "dev", ahead: -1, behind: -3, isWorktree: false,
			wantLabel: "dev", wantAhead: 0, wantBehind: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			label, ahead, behind := FormatGitTail(tc.wsTitle, tc.repoName, tc.branch, tc.ahead, tc.behind, tc.isWorktree)
			if label != tc.wantLabel || ahead != tc.wantAhead || behind != tc.wantBehind {
				t.Errorf("got (%q, %d, %d), want (%q, %d, %d)", label, ahead, behind, tc.wantLabel, tc.wantAhead, tc.wantBehind)
			}
		})
	}
}
