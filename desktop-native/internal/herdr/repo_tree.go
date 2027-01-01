package herdr

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RepoGitStatus holds lightweight git metadata for a workspace, used by the
// Repository-Worktree workspace style to render repository hierarchy and git
// tails (branch, ahead/behind counts) matching herdr-app's spaces view.
type RepoGitStatus struct {
	WorkspaceID string `json:"workspace_id,omitempty"`
	RepoName    string `json:"repo_name,omitempty"`
	MainPath    string `json:"main_path,omitempty"`
	TopPath     string `json:"top_path,omitempty"`
	Branch      string `json:"git_branch,omitempty"`
	Ahead       int    `json:"git_ahead,omitempty"`
	Behind      int    `json:"git_behind,omitempty"`
	Linked      bool   `json:"linked,omitempty"`
	GitRepo     bool   `json:"git_repo,omitempty"`
}

// DisplayBranch returns Branch, or "(detached)" when this workspace is known
// to be in a git repository with an empty branch (detached HEAD).
func (g RepoGitStatus) DisplayBranch() string {
	if g.Branch != "" {
		return g.Branch
	}
	if g.GitRepo {
		return "(detached)"
	}
	return ""
}

// RepoWorktreeItem is a linked worktree workspace nested under its repository
// parent in the Repository-Worktree workspace style.
type RepoWorktreeItem struct {
	Workspace Workspace
	Git       RepoGitStatus
	// IsLast is true for the final worktree in the group ("└─" vs "├─").
	IsLast bool
}

// RepoGroup is one top-level entry in the Repository-Worktree view: either a
// git repository (with an open main checkout workspace or a virtual parent
// when only linked worktrees are open) or a standalone non-git workspace.
type RepoGroup struct {
	// Key uniquely identifies this group for fold-state persistence.
	Key string
	// Name is the repository display name, or the workspace label when Standalone.
	Name string
	// MainPath is the repository's main checkout folder, or the workspace folder
	// when Standalone.
	MainPath string
	// Machine is the remote hc machine name, or "" for this computer.
	Machine string
	// MainWorkspace is the open workspace for the repository's main checkout,
	// or the workspace itself when Standalone is true. Nil when one or more
	// linked worktrees are open without the main checkout workspace open
	// (a virtual repository group).
	MainWorkspace *Workspace
	// MainGit is the git metadata for MainWorkspace (zero when virtual or standalone).
	MainGit RepoGitStatus
	// Worktrees are the linked worktree workspaces nested under this repository.
	Worktrees []RepoWorktreeItem
	// Standalone is true for a non-git workspace (neither a git repo nor a worktree).
	Standalone bool
}

// IsVirtual reports whether this group represents a repository whose main
// checkout is not currently open as a workspace.
func (g RepoGroup) IsVirtual() bool {
	return !g.Standalone && g.MainWorkspace == nil
}

// HasWorktrees reports whether this repository group has any open linked
// worktree workspaces.
func (g RepoGroup) HasWorktrees() bool {
	return len(g.Worktrees) > 0
}

// ContainsWorkspace reports whether id belongs to this group's main workspace
// or any of its nested worktree workspaces (including folded Also IDs).
func (g RepoGroup) ContainsWorkspace(id string) bool {
	if id == "" {
		return false
	}
	if g.MainWorkspace != nil && g.MainWorkspace.Has(id) {
		return true
	}
	for i := range g.Worktrees {
		if g.Worktrees[i].Workspace.Has(id) {
			return true
		}
	}
	return false
}

// MachineRepoGroups groups RepoGroups under one machine ("" for this computer).
type MachineRepoGroups struct {
	Machine string
	Groups  []RepoGroup
}

// GroupReposByMachine partitions groups by machine, placing local groups ("")
// first followed by remote machines in lexicographical order.
func GroupReposByMachine(groups []RepoGroup) []MachineRepoGroups {
	if len(groups) == 0 {
		return nil
	}
	byMachine := map[string][]RepoGroup{}
	var remotes []string
	for _, g := range groups {
		if g.Machine != "" {
			if _, seen := byMachine[g.Machine]; !seen {
				remotes = append(remotes, g.Machine)
			}
		}
		byMachine[g.Machine] = append(byMachine[g.Machine], g)
	}
	slices.Sort(remotes)
	out := make([]MachineRepoGroups, 0, len(byMachine))
	if local := byMachine[""]; len(local) > 0 {
		out = append(out, MachineRepoGroups{Machine: "", Groups: local})
	}
	for _, m := range remotes {
		out = append(out, MachineRepoGroups{Machine: m, Groups: byMachine[m]})
	}
	return out
}

// RepoBaseName derives a repository's display name from its main checkout or
// git common directory path, mirroring herdr-app's repoName():
//   - "/code/alma/.git" -> "alma"
//   - "/code/alma/.bare" -> "alma"
//   - "/code/alma.git" -> "alma"
//   - "/code/alma/" -> "alma"
//   - `C:\code\alma\` -> "alma"
func RepoBaseName(path string) string {
	p := strings.ReplaceAll(strings.TrimSpace(path), `\`, "/")
	p = strings.TrimRight(p, "/")
	if p == "" {
		return ""
	}
	if strings.HasSuffix(p, "/.git") {
		p = strings.TrimRight(p[:len(p)-len("/.git")], "/")
	}
	last := p
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		last = p[i+1:]
	}
	if last == ".bare" {
		if i := strings.LastIndexByte(p, '/'); i >= 0 {
			parent := strings.TrimRight(p[:i], "/")
			if j := strings.LastIndexByte(parent, '/'); j >= 0 {
				last = parent[j+1:]
			} else {
				last = parent
			}
		}
	}
	last = strings.TrimSuffix(last, ".git")
	return last
}

// BuildRepoTree organizes workspaces into a Repository -> Worktree hierarchy.
//
// Rules:
//   - Workspaces are grouped by (Machine, normalized MainRepoPath).
//   - A main checkout workspace (WorktreeOf == "" and not linked) is the
//     repository parent; linked worktree workspaces targeting that main path
//     nest underneath it with IsLast flags set for tree connectors (├─ vs └─).
//   - If one or more linked worktrees exist for a repository whose main
//     checkout is NOT currently open as a workspace, they are grouped under a
//     virtual RepoGroup (MainWorkspace == nil, MainPath = mainRepoPath,
//     Name = repoName or RepoBaseName(mainRepoPath)).
//   - Non-git workspaces (neither a git repo nor a worktree) appear as
//     top-level standalone items (Standalone == true).
//   - When byName is false, groups appear in the order their first workspace
//     appeared in spaces; when byName is true, groups and their nested
//     worktrees are sorted case-insensitively by name.
func BuildRepoTree(spaces []Workspace, gitInfo map[string]RepoGitStatus, byName bool) []RepoGroup {
	if len(spaces) == 0 {
		return nil
	}

	repoKey := func(machine, mainPath string) string {
		return machine + "|" + normFoldFolder(mainPath)
	}

	// Pre-scan linked worktree targets so a main checkout whose GitRepo flag
	// wasn't populated (e.g. older server) is still recognized as a repository
	// parent when one of its worktrees points to it.
	referencedMain := map[string]bool{}
	linkedMainOf := make([]string, len(spaces))
	for i, ws := range spaces {
		gi := gitInfo[ws.ID]
		mainPath := ws.WorktreeOf
		if mainPath == "" && gi.Linked && gi.MainPath != "" {
			mainPath = gi.MainPath
		}
		if mainPath == "" && gi.MainPath != "" && ws.Folder != "" && normFoldFolder(gi.MainPath) != normFoldFolder(ws.Folder) {
			mainPath = gi.MainPath
		}
		if mainPath != "" {
			linkedMainOf[i] = mainPath
			referencedMain[repoKey(ws.Machine, mainPath)] = true
		}
	}

	groups := make([]RepoGroup, 0, len(spaces))
	repoIndex := map[string]int{} // repoKey -> index in groups

	for i, ws := range spaces {
		wsCopy := ws
		gi, hasGI := gitInfo[ws.ID]

		// Case 1: Linked worktree workspace.
		if mainPath := linkedMainOf[i]; mainPath != "" {
			k := repoKey(ws.Machine, mainPath)
			idx, ok := repoIndex[k]
			if !ok {
				name := gi.RepoName
				if name == "" {
					name = RepoBaseName(mainPath)
				}
				if name == "" {
					name = ws.Label
				}
				idx = len(groups)
				repoIndex[k] = idx
				groups = append(groups, RepoGroup{
					Key:      k,
					Name:     name,
					MainPath: mainPath,
					Machine:  ws.Machine,
				})
			} else if groups[idx].Name == "" && gi.RepoName != "" {
				groups[idx].Name = gi.RepoName
			}
			itemGit := gi
			if itemGit.RepoName == "" {
				itemGit.RepoName = groups[idx].Name
			}
			if itemGit.MainPath == "" {
				itemGit.MainPath = mainPath
			}
			itemGit.Linked = true
			itemGit.GitRepo = true
			groups[idx].Worktrees = append(groups[idx].Worktrees, RepoWorktreeItem{
				Workspace: wsCopy,
				Git:       itemGit,
			})
			continue
		}

		// Case 2: Main checkout of a git repository.
		mainPath := gi.MainPath
		if mainPath == "" {
			mainPath = ws.Folder
		}
		k := ""
		if mainPath != "" {
			k = repoKey(ws.Machine, mainPath)
		}
		isRepo := ws.GitRepo || (hasGI && (gi.GitRepo || gi.RepoName != "" || gi.MainPath != "" || gi.Branch != "")) || (k != "" && referencedMain[k])

		if isRepo && k != "" {
			name := gi.RepoName
			if name == "" {
				name = RepoBaseName(mainPath)
			}
			if name == "" {
				name = ws.Label
			}
			mainGit := gi
			if mainGit.RepoName == "" {
				mainGit.RepoName = name
			}
			if mainGit.MainPath == "" {
				mainGit.MainPath = mainPath
			}
			mainGit.GitRepo = true
			mainGit.Linked = false

			if idx, ok := repoIndex[k]; ok {
				if groups[idx].MainWorkspace == nil {
					// Promote previously created virtual group to a real repo group.
					groups[idx].MainWorkspace = &wsCopy
					groups[idx].MainGit = mainGit
					groups[idx].MainPath = mainPath
					if gi.RepoName != "" || groups[idx].Name == "" {
						groups[idx].Name = name
					}
					continue
				}
				// Duplicate workspace pointing at the same main checkout:
				// preserve it as its own group so no workspace is ever dropped.
				groups = append(groups, RepoGroup{
					Key:           k + "#" + ws.ID,
					Name:          name,
					MainPath:      mainPath,
					Machine:       ws.Machine,
					MainWorkspace: &wsCopy,
					MainGit:       mainGit,
				})
				continue
			}

			repoIndex[k] = len(groups)
			groups = append(groups, RepoGroup{
				Key:           k,
				Name:          name,
				MainPath:      mainPath,
				Machine:       ws.Machine,
				MainWorkspace: &wsCopy,
				MainGit:       mainGit,
			})
			continue
		}

		// Case 3: Non-git standalone workspace (or git repo with no known folder).
		key := ws.Machine + "|ws:" + ws.ID
		if ws.Folder != "" {
			key = ws.Machine + "|dir:" + normFoldFolder(ws.Folder) + "#" + ws.ID
		}
		name := ws.Label
		if name == "" {
			name = RepoBaseName(ws.Folder)
		}
		groups = append(groups, RepoGroup{
			Key:           key,
			Name:          name,
			MainPath:      ws.Folder,
			Machine:       ws.Machine,
			MainWorkspace: &wsCopy,
			MainGit:       gi,
			Standalone:    true,
		})
	}

	if byName {
		slices.SortStableFunc(groups, func(a, b RepoGroup) int {
			if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
				return c
			}
			if c := strings.Compare(a.Machine, b.Machine); c != 0 {
				return c
			}
			return strings.Compare(strings.ToLower(a.MainPath), strings.ToLower(b.MainPath))
		})
		for i := range groups {
			if len(groups[i].Worktrees) > 1 {
				slices.SortStableFunc(groups[i].Worktrees, func(a, b RepoWorktreeItem) int {
					return strings.Compare(strings.ToLower(a.Workspace.Label), strings.ToLower(b.Workspace.Label))
				})
			}
		}
	}

	// Mark connector flags (├─ vs └─) after final ordering.
	for i := range groups {
		n := len(groups[i].Worktrees)
		for j := range groups[i].Worktrees {
			groups[i].Worktrees[j].IsLast = j == n-1
		}
	}

	return groups
}

// FormatGitTail returns the concise git tail for a workspace row, mirroring
// herdr-app's spaces/main.js gitTail():
//   - Omits "main" and "master" branches (nearly every space sits on one).
//   - Omits repoName when isWorktree is true (the parent group already names it)
//     or when wsTitle (with or without a leading emoji) already matches repoName.
//   - Omits branch when wsTitle (with or without a leading emoji) already matches it.
//   - Joins remaining [repo, branch] with " · ".
//   - Preserves positive ahead and behind commit counts (clamping negatives to 0).
func FormatGitTail(wsTitle, repoName, branch string, ahead, behind int, isWorktree bool) (label string, outAhead int, outBehind int) {
	if ahead > 0 {
		outAhead = ahead
	}
	if behind > 0 {
		outBehind = behind
	}

	fullName := strings.ToLower(strings.TrimSpace(wsTitle))
	stripped := strings.ToLower(strings.TrimSpace(stripLeadingEmoji(wsTitle)))
	same := func(s string) bool {
		if s == "" {
			return false
		}
		l := strings.ToLower(strings.TrimSpace(s))
		return l == fullName || (stripped != "" && l == stripped)
	}

	branch = strings.TrimSpace(branch)
	repoName = strings.TrimSpace(repoName)

	showBranch := ""
	if branch != "" && branch != "main" && branch != "master" && !same(branch) {
		showBranch = branch
	}

	showRepo := ""
	if !isWorktree && repoName != "" && !same(repoName) {
		showRepo = repoName
	}

	switch {
	case showRepo != "" && showBranch != "":
		label = showRepo + " · " + showBranch
	case showRepo != "":
		label = showRepo
	case showBranch != "":
		label = showBranch
	}
	return label, outAhead, outBehind
}

// stripLeadingEmoji removes a single leading emoji (including variation
// selectors, skin-tone modifiers, keycap sequences, regional indicator pairs,
// and ZWJ emoji sequences) and any following whitespace.
func stripLeadingEmoji(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	r, size := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}

	// Keycap sequence: [0-9#*] + optional FE0F + 20E3.
	if (r >= '0' && r <= '9') || r == '#' || r == '*' {
		rest := s[size:]
		if r2, sz2 := utf8.DecodeRuneInString(rest); r2 == 0xFE0F {
			rest = rest[sz2:]
		}
		if r3, sz3 := utf8.DecodeRuneInString(rest); r3 == 0x20E3 {
			return strings.TrimSpace(rest[sz3:])
		}
		return s
	}

	// Regional indicator pair (flags): two runes in U+1F1E6..U+1F1FF.
	if r >= 0x1F1E6 && r <= 0x1F1FF {
		rest := s[size:]
		if r2, sz2 := utf8.DecodeRuneInString(rest); r2 >= 0x1F1E6 && r2 <= 0x1F1FF {
			return strings.TrimSpace(rest[sz2:])
		}
		return s
	}

	if !isEmojiLead(r) {
		return s
	}

	i := size
	for i < len(s) {
		nr, nsz := utf8.DecodeRuneInString(s[i:])
		switch {
		case nr == 0xFE0F || nr == 0xFE0E: // variation selector
			i += nsz
		case nr >= 0x1F3FB && nr <= 0x1F3FF: // skin-tone modifier
			i += nsz
		case nr >= 0xE0020 && nr <= 0xE007F: // tag characters
			i += nsz
		case nr == 0x200D: // ZWJ sequence continues with another pictograph
			i += nsz
			if i < len(s) {
				_, jsz := utf8.DecodeRuneInString(s[i:])
				i += jsz
			}
		default:
			return strings.TrimSpace(s[i:])
		}
	}
	return ""
}

func isEmojiLead(r rune) bool {
	if r >= 0x1F000 && r <= 0x1FAFF {
		return true
	}
	// Common BMP emoji/symbols (e.g. ✨, ⚡, ⚙, ☀, ❤, ⭐, ⚠).
	if (r >= 0x2600 && r <= 0x27BF) || (r >= 0x2300 && r <= 0x23FF) || (r >= 0x2B00 && r <= 0x2BFF) {
		return unicode.IsSymbol(r)
	}
	return false
}
