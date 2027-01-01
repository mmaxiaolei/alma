package app

// The Repo / Worktree workspace style (hdsWsRepo): organizes workspaces into a
// Repository -> Worktree hierarchy (matching herdr-app's spaces view), with
// collapsible repository parents, virtual parents when only linked worktrees
// are open, clean indentation + branch icon, concise git tails (branch,
// ↑ahead, ↓behind), multi-machine grouping, and herdr-app-style worktree
// management.
//
// Strictly gated on a.hdsRepoOn() so Alma's 6 existing workspace styles retain
// their exact existing behavior untouched.

import (
	"context"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

const (
	hdsRepoFoldPref    = "alma.herdr.repoFolded"
	hdsRepoFoldMax     = 400
	hdsRepoStatusEvery = 30 * time.Second
)

// hdsRepoHostStatus caches lightweight git metadata per host for the
// Repository-Worktree style.
type hdsRepoHostStatus struct {
	byWs map[string]herdr.RepoGitStatus
	at   time.Time
	sig  string
	busy bool
	off  bool // older server without /api/herdr/worktrees/repo-status
}

// hdsRepoState holds persisted fold state and cached git status for hdsWsRepo.
type hdsRepoState struct {
	folded []string
	loaded bool
	active string
	status map[string]*hdsRepoHostStatus
}

// hdsRepoCtx is the context-menu target for a virtual repository parent (whose
// main checkout does not have an open workspace yet).
type hdsRepoCtx struct {
	host     string
	name     string
	mainPath string
	machine  string
}

// hdsRepoOn reports whether the Repository-Worktree workspace style is active.
func (a *App) hdsRepoOn() bool { return a.hds.wsStyle == hdsWsRepo }

func (r *hdsRepoState) closed(key string) bool {
	if !r.loaded {
		r.loaded = true
		artPrefGet(hdsRepoFoldPref, &r.folded)
	}
	return slices.Contains(r.folded, key)
}

func (r *hdsRepoState) set(key string, closed bool) {
	if r.closed(key) == closed {
		return
	}
	if closed {
		r.folded = append(r.folded, key)
		if n := len(r.folded) - hdsRepoFoldMax; n > 0 {
			r.folded = slices.Delete(r.folded, 0, n)
		}
	} else {
		r.folded = slices.DeleteFunc(r.folded, func(k string) bool { return k == key })
	}
	artPrefSet(hdsRepoFoldPref, r.folded)
}

// hdsRepoStatusSig summarizes the current snapshot's workspaces so adding,
// removing, or moving a workspace triggers an immediate git-status refresh.
func hdsRepoStatusSig(snap herdr.Snapshot) string {
	parts := make([]string, 0, len(snap.Workspaces))
	for _, ws := range snap.Workspaces {
		parts = append(parts, ws.ID+"\x1f"+ws.Machine+"\x1f"+ws.Folder+"\x1f"+ws.WorktreeOf)
	}
	sort.Strings(parts)
	return strings.Join(parts, "\x00")
}

// hdsPollRepoStatus refreshes lightweight git metadata for workspaces when the
// Repository-Worktree style is active. No-op for all other workspace styles.
func (a *App) hdsPollRepoStatus(sel hdsSel) {
	if !a.hdsRepoOn() || sel.Host == nil || sel.Store == nil || !sel.State.Connected || !sel.State.HerdrOnline {
		return
	}
	r := &a.hds.repo
	if r.status == nil {
		r.status = map[string]*hdsRepoHostStatus{}
	}
	h := r.status[sel.Host.ID]
	if h == nil {
		h = &hdsRepoHostStatus{}
		r.status[sel.Host.ID] = h
	}
	sig := hdsRepoStatusSig(sel.State.Snapshot)
	if h.busy || h.off || (time.Since(h.at) < hdsRepoStatusEvery && h.sig == sig) {
		return
	}
	h.busy, h.at, h.sig = true, time.Now(), sig
	st := sel.Store
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
		defer cancel()
		got, err := st.RepoGitStatuses(ctx, nil, false)
		a.update(func() {
			h.busy = false
			if err != nil {
				return
			}
			if got == nil {
				h.off = true // 404 from an older server
				return
			}
			h.byWs = got
		})
		time.AfterFunc(hdsRepoStatusEvery+time.Second, func() { a.update(func() {}) })
	}()
}

// hdsRepoStatusFor returns the cached git statuses for hostID (may be nil).
func (a *App) hdsRepoStatusFor(hostID string) map[string]herdr.RepoGitStatus {
	if hostID == "" || a.hds.repo.status == nil {
		return nil
	}
	if h := a.hds.repo.status[hostID]; h != nil {
		return h.byWs
	}
	return nil
}

// hdsRepoStatusAgain forces a fresh git status poll on the next frame.
func (a *App) hdsRepoStatusAgain(hostID string) {
	if hostID == "" || a.hds.repo.status == nil {
		return
	}
	if h := a.hds.repo.status[hostID]; h != nil {
		h.at = time.Time{}
	}
}

// hdsRepoToggleHead fills the empty left side of the Herdr-only toggle row
// when Repositories style is active (no Alma/Herdr tabs shown), giving a clear
// header label and a quick Open repository… button on single-machine setups.
func (a *App) hdsRepoToggleHead(c *ui.Context, p *theme.Palette, sel hdsSel) {
	ui.Row(c.Key("hds-repo-head")).Grow(1).Shrink(1).MinWidth(0).Height(26).Padding(0, 2, 0, 6).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.Icon(c, hdciGitBranch).Size(13, 13).Shrink(0).TextColor(p.MutedForeground)
		ui.Text(c, i18n.T("herdr.sidebar.wsStyleRepo", "Repo / Worktree")).
			Grow(1).Shrink(1).MinWidth(0).FontSize(mgText).FontWeight(500).LineHeight(1.4).
			TextColor(p.Foreground).TextAlign(ui.Start).MaxLines(1).Ellipsis("…")
		if sel.Store != nil {
			lbl := i18n.T("herdr.sidebar.openRepository", "Open repository…")
			if b := a.hdsIconButton(c, p, "hds-repo-open", hdsIPlus, lbl, false, false, false); b.Tooltip(lbl).Clicked() {
				a.hdsOpenRepository(sel, "")
			}
		}
	})
}

// hdsRepo renders the sidebar list in the Repository-Worktree workspace style.
func (a *App) hdsRepo(c *ui.Context, p *theme.Palette, sel hdsSel, shown []herdr.Conversation, activeTab string, now int64) {
	s := &a.hds
	snap := sel.State.Snapshot
	host := ""
	if sel.Host != nil {
		host = sel.Host.ID
	}

	// Map conversations to their workspace (keeping lead-owned threads together,
	// matching hdsSpaces).
	home := hdsHomes(shown)
	homeWs := make(map[string]string, len(shown))
	for _, cv := range shown {
		if hdsIsLead(cv) {
			if _, ok := homeWs[cv.Tab.ID]; !ok {
				homeWs[cv.Tab.ID] = cv.Tab.WorkspaceID
			}
		}
	}
	itemsByWs := map[string][]herdr.Conversation{}
	activeWsID := ""
	for _, cv := range shown {
		wsID := homeWs[home(cv)]
		if wsID == "" {
			wsID = cv.Tab.WorkspaceID
		}
		if sp := snap.SpaceOf(wsID); sp != nil {
			wsID = sp.ID
		}
		itemsByWs[wsID] = append(itemsByWs[wsID], cv)
		if activeTab != "" && (cv.RowID() == activeTab || cv.Tab.ID == activeTab) {
			activeWsID = wsID
		}
	}
	if activeWsID == "" && activeTab != "" {
		if tab := snap.FindTab(activeTab); tab != nil {
			if sp := snap.SpaceOf(tab.WorkspaceID); sp != nil {
				activeWsID = sp.ID
			} else {
				activeWsID = tab.WorkspaceID
			}
		}
	}

	spaces := a.hdsSortedSpaces(sel)
	gitInfo := a.hdsRepoStatusFor(host)
	groups := herdr.BuildRepoTree(spaces, gitInfo, s.spaceSort == hdsSortName)

	// In unread-only mode, hide groups that have no shown conversations.
	if s.unreadOnly {
		filtered := groups[:0]
		for _, g := range groups {
			keep := false
			if g.MainWorkspace != nil && len(itemsByWs[g.MainWorkspace.ID]) > 0 {
				keep = true
			}
			var wts []herdr.RepoWorktreeItem
			for _, wt := range g.Worktrees {
				if len(itemsByWs[wt.Workspace.ID]) > 0 {
					wts = append(wts, wt)
					keep = true
				}
			}
			if !keep {
				continue
			}
			for i := range wts {
				wts[i].IsLast = i == len(wts)-1
			}
			g.Worktrees = wts
			filtered = append(filtered, g)
		}
		groups = filtered
	}

	// Auto-expand the folded repo/worktree/machine group when a conversation
	// inside it becomes active from elsewhere.
	if cur := host + "\x00" + activeTab; activeTab != "" && cur != s.repo.active {
		if s.repo.active != "" && activeWsID != "" {
			a.hdsRepoRevealWorkspace(host, groups, activeWsID)
		}
		s.repo.active = cur
	}

	a.hdsKnowMachines(sel.Store)
	mGroups := herdr.GroupReposByMachine(groups)
	sshMachines := a.hdsMachinesOf(sel.Store)
	multiMachine := len(mGroups) > 1 || (len(mGroups) == 1 && mGroups[0].Machine != "") || len(sshMachines) > 0

	v := hdsRepoView{
		a:         a,
		c:         c,
		p:         p,
		sel:       sel,
		host:      host,
		itemsByWs: itemsByWs,
		activeTab: activeTab,
		now:       now,
	}

	ui.Column(c.Key("hds-repo")).Shrink(0).Padding(w3Num(8, 6), 0, 0, 0).Children(func() {
		if len(groups) == 0 && !multiMachine {
			ui.Text(c, i18n.T("herdr.sidebar.repoEmpty", "No repositories open")).
				FillWidth().Padding(16, 8).FontSize(textSm).LineHeight(lhSm).
				TextColor(p.MutedForeground).TextAlign(ui.Center)
			return
		}
		if multiMachine {
			v.machines(mGroups, sshMachines)
			return
		}
		for i := range groups {
			v.group(groups[i])
		}
	})
}

func (a *App) hdsRepoRevealWorkspace(host string, groups []herdr.RepoGroup, wsID string) {
	for _, g := range groups {
		if !g.ContainsWorkspace(wsID) {
			continue
		}
		a.hds.repo.set(host+"\x00machine:"+g.Machine, false)
		a.hds.repo.set(host+"\x00repo:"+g.Key, false)
		for _, wt := range g.Worktrees {
			if wt.Workspace.Has(wsID) {
				a.hds.repo.set(host+"\x00wt:"+wt.Workspace.ID, false)
			}
		}
		return
	}
}

type hdsRepoView struct {
	a         *App
	c         *ui.Context
	p         *theme.Palette
	sel       hdsSel
	host      string
	itemsByWs map[string][]herdr.Conversation
	activeTab string
	now       int64
}

func (v *hdsRepoView) machines(mGroups []herdr.MachineRepoGroups, sshMachines []herdr.SSHMachine) {
	byName := map[string][]herdr.RepoGroup{}
	var order []string
	addOrder := func(name string) {
		if _, seen := byName[name]; !seen {
			byName[name] = nil
			order = append(order, name)
		}
	}
	addOrder("")
	for _, m := range sshMachines {
		addOrder(m.Name)
	}
	for _, mg := range mGroups {
		addOrder(mg.Machine)
		byName[mg.Machine] = mg.Groups
	}

	for i, m := range order {
		groups := byName[m]
		if v.a.hds.unreadOnly && len(groups) == 0 {
			continue
		}
		v.machineSection(m, groups, i > 0)
	}
}

func (v *hdsRepoView) machineSection(machine string, groups []herdr.RepoGroup, gapTop bool) {
	a, c, p := v.a, v.c, v.p
	key := v.host + "\x00machine:" + machine
	closed := a.hds.repo.closed(key)
	name := machine
	icon := sbIServer
	if name == "" {
		name = i18n.T("herdr.sidebar.thisComputer", "This computer")
		if v.sel.Host != nil && v.sel.Host.Remote {
			name = hdsHostName(v.sel.Host)
		}
		icon = hdsIMonitor
	}

	count, waiting, working := 0, false, false
	for _, g := range groups {
		gc, gw, gwk := v.groupStats(g)
		count += gc
		waiting = waiting || gw
		working = working || gwk
	}

	ui.Column(c.Key("rmach:" + machine)).Shrink(0).Transition(a.hdsGroupMotion()).Children(func() {
		if gapTop {
			ui.Box(c).Height(8).Shrink(0)
		}
		h := sbHeadRow(ui.ButtonBase(c.Key("head"))).FillWidth().Shrink(0).Label(name)
		if h.Hovered() && a.hds.ctxMenu == nil && len(groups) > 0 {
			h.Background(sbHoverFill(p))
		}
		h.Transition(colorFade(200 * time.Millisecond))
		addClicked := false
		h.Children(func() {
			sbHeadLead(c, p, !closed, func() { sbHeadIcon(c, p, icon) })
			sbHeadName(c, p, name).Grow(1)
			if closed && count > 0 {
				ui.Row(c.Key("count")).Shrink(0).Gap(5).AlignItems(ui.Center).Transition(hdsPop(.8)).Children(func() {
					switch {
					case waiting:
						hdsStatusDot(c, p, herdr.StatusBlocked, "rmach-"+machine)
					case working:
						hdsWsSpin(c, p, 11)
					}
					sbHeadCount(c, p, count)
				})
			}
			if v.sel.Store != nil {
				lbl := i18n.T("herdr.sidebar.openRepository", "Open repository…")
				if b := sbHeadButton(c, p, "open-repo", sbIPlus, lbl).Tooltip(lbl).MarginStart(4); b.Clicked() {
					addClicked = true
				}
			}
		})
		if addClicked {
			a.hdsOpenRepository(v.sel, machine)
		} else if len(groups) > 0 && h.Clicked() {
			a.hds.repo.set(key, !closed)
		}
		if hdsReveal(c, "in", !closed && len(groups) > 0, func(b ui.Element) {
			b.PaddingStart(hdsTreeIn()).Children(func() {
				sbHeadRule(c, p, 3)
				for i := range groups {
					v.group(groups[i])
				}
			})
		}) {
			a.hds.folding = true
		}
	})
}

func (v *hdsRepoView) group(g herdr.RepoGroup) {
	a, c, p := v.a, v.c, v.p
	key := v.host + "\x00repo:" + g.Key
	closed := a.hds.repo.closed(key)
	mainItems := []herdr.Conversation(nil)
	if g.MainWorkspace != nil {
		mainItems = v.itemsByWs[g.MainWorkspace.ID]
	}
	hasBody := g.IsVirtual() || len(mainItems) > 0 || len(g.Worktrees) > 0

	ui.Column(c.Key("rg:" + g.Key)).Shrink(0).Transition(a.hdsGroupMotion()).Children(func() {
		if v.repoHead(g, closed, hasBody) {
			a.hds.repo.set(key, !closed)
		}
		if hdsReveal(c, "in", !closed && hasBody, func(b ui.Element) {
			gap := float32(0)
			if !w3On() {
				gap = sbNavSubGap
			}
			b.Padding(0, 0, gap, hdsTreeIn()).Children(func() {
				if w3On() {
					ui.Box(c.Key("line")).Absolute().Left(8 + 7 - .5).Top(1).Bottom(5).Width(1).Background(p.Foreground.Alpha(0.08)).PassThrough()
				}
				sbHeadRule(c, p, gap+3)

				// Virtual parent: offer a one-click action to open the main checkout.
				if g.IsVirtual() {
					v.virtualOpenMainRow(g)
				}

				// Main checkout's conversations.
				if g.MainWorkspace != nil && len(mainItems) > 0 {
					var tabIDs []string
					for _, t := range v.sel.State.Snapshot.SpaceTabs(*g.MainWorkspace) {
						tabIDs = append(tabIDs, t.ID)
					}
					a.hdsSpaceRows(c, p, v.sel, *g.MainWorkspace, mainItems, tabIDs, false, v.activeTab, v.now)
				}

				// Nested linked worktrees underneath the repository.
				for i := range g.Worktrees {
					v.worktree(g, g.Worktrees[i])
				}
			})
		}) {
			a.hds.folding = true
		}
	})
}

func (v *hdsRepoView) repoHead(g herdr.RepoGroup, closed, hasBody bool) bool {
	a, c, p := v.a, v.c, v.p
	title := g.Name
	if title == "" && g.MainWorkspace != nil {
		title = g.MainWorkspace.Label
	}
	if title == "" {
		title = herdr.RepoBaseName(g.MainPath)
	}
	h := sbHeadRow(ui.ButtonBase(c.Key("head"))).FillWidth().Shrink(0).Label(title)
	h.Transition(colorFade(200 * time.Millisecond))
	if g.MainPath != "" {
		szTitleTip(c, p, h, herdr.ShortCwd(g.MainPath))
	}
	if g.MainWorkspace != nil {
		a.hdsWsMenu(v.sel, h, g.MainWorkspace)
	} else if h.RightClicked() {
		bb := h.Bounds()
		x, y, _ := h.PointerPosition()
		a.hdsOpenCtx(&hdsCtxMenu{
			host: v.host,
			repo: &hdsRepoCtx{host: v.host, name: title, mainPath: g.MainPath, machine: g.Machine},
			x:    bb.X + x,
			y:    bb.Y + y,
		})
	}

	hov := h.Hovered() && a.hds.ctxMenu == nil
	if hov && hasBody {
		h.Background(sbHoverFill(p))
	}

	icon := artFIFolderOpen
	if closed || !hasBody {
		icon = artFIFolder
	}
	pinned := g.MainWorkspace != nil && v.sel.Host != nil && a.hdsIsWorkspacePinned(v.sel.Host.ID, *g.MainWorkspace)
	muted := g.MainWorkspace != nil && v.sel.State.Muted != nil && v.sel.State.Muted[g.MainWorkspace.ID]

	tailLabel, ahead, behind := "", 0, 0
	if !g.Standalone && g.MainWorkspace != nil {
		tailLabel, ahead, behind = herdr.FormatGitTail(title, g.Name, g.MainGit.DisplayBranch(), g.MainGit.Ahead, g.MainGit.Behind, false)
	}
	count, waiting, working := v.groupStats(g)
	addWtClicked := false

	h.Children(func() {
		if !hasBody {
			ui.Box(c.Key("icon-col")).Size(sbHeadIconW(), sbHeadIconW()).Shrink(0).MarginStart(sbHeadIconX - sbHeadPad()).
				MarginEnd(sbHeadNameX() - sbHeadIconX - sbHeadIconW()).Justify(ui.Center).AlignItems(ui.Center).
				Children(func() {
					if g.MainWorkspace != nil {
						hdsWsMark(c, p, a.hdsWsLookOf(v.sel, g.MainWorkspace.ID), sbHeadGlyph+1, 1)
					} else {
						sbHeadIcon(c, p, icon)
					}
				})
		} else {
			sbHeadLead(c, p, !closed, func() {
				if g.MainWorkspace != nil {
					hdsWsMark(c, p, a.hdsWsLookOf(v.sel, g.MainWorkspace.ID), sbHeadGlyph+1, 1)
				} else {
					ui.Icon(c.Key("ic"), icon).Size(sbHeadGlyph, sbHeadGlyph).TextColor(p.MutedForeground.Alpha(0.55))
				}
			})
		}
		nameEl := sbHeadName(c, p, title)
		if g.IsVirtual() {
			nameEl.TextColor(p.MutedForeground)
		}
		if tailLabel == "" && ahead == 0 && behind == 0 {
			nameEl.Grow(1)
		}
		if pinned {
			ui.Icon(c, sbIPinFill).Size(9.5, 9.5).Shrink(0).MarginStart(4).TextColor(p.MutedForeground.Alpha(0.65))
		}
		if muted {
			ui.Icon(c, hdsIBellOff).Size(10, 10).Shrink(0).MarginStart(4).TextColor(p.MutedForeground.Alpha(0.55))
		}
		if tailLabel != "" || ahead > 0 || behind > 0 {
			ui.Spacer(c.Key("sp")).Grow(1).MinWidth(4)
			hdsRepoGitTail(c, p, tailLabel, ahead, behind)
		}
		if closed && count > 0 {
			ui.Row(c.Key("count")).Shrink(0).MarginStart(5).Gap(5).AlignItems(ui.Center).Transition(hdsPop(.8)).Children(func() {
				switch {
				case waiting:
					hdsStatusDot(c, p, herdr.StatusBlocked, "rg-"+g.Key)
				case working:
					hdsWsSpin(c, p, 11)
				}
				sbHeadCount(c, p, count)
			})
		} else if !closed && (waiting || working) && !hov && len(g.Worktrees) == 0 && g.MainWorkspace != nil && len(v.itemsByWs[g.MainWorkspace.ID]) == 0 {
			ui.Row(c.Key("st")).Shrink(0).MarginStart(5).AlignItems(ui.Center).Children(func() {
				if waiting {
					hdsStatusDot(c, p, herdr.StatusBlocked, "rgst-"+g.Key)
				} else {
					hdsWsSpin(c, p, 10)
				}
			})
		}
		if !g.Standalone && v.sel.Store != nil && hov {
			lbl := i18n.T("herdr.worktree.repo.newMenu", "New worktree…")
			if b := sbHeadButton(c, p, "new-wt", sbIPlus, lbl).Tooltip(lbl).MarginStart(4); b.Clicked() {
				addWtClicked = true
			}
		}
	})

	if addWtClicked {
		if g.MainWorkspace != nil {
			a.hdsOpenRepoWorktree(v.sel, g.MainWorkspace, "", "", herdr.WorktreeSourceRemote)
		} else {
			a.hdsOpenRepoWorktree(v.sel, nil, g.MainPath, g.Machine, herdr.WorktreeSourceRemote)
		}
		return false
	}
	return hasBody && h.Clicked()
}

func (v *hdsRepoView) virtualOpenMainRow(g herdr.RepoGroup) {
	a, c, p := v.a, v.c, v.p
	lbl := i18n.T("herdr.sidebar.openMainCheckout", "Open main checkout")
	b := ui.ButtonBase(c.Key("open-main:" + g.Key)).FillWidth().Height(26).Shrink(0).Radius(mgRowRadius).
		Padding(0, 8, 0, 8).Gap(6).AlignItems(ui.Center).Label(lbl)
	hov := b.Hovered() && a.hds.ctxMenu == nil
	fg := p.MutedForeground
	if hov {
		b.Background(sbHoverFill(p))
		fg = p.Foreground
	}
	b.Transition(colorFade(hoverDuration))
	b.Children(func() {
		ui.Icon(c, cmpFolderOpen).Size(12, 12).Shrink(0).TextColor(fg.Alpha(0.8))
		ui.Text(c, lbl).Grow(1).Shrink(1).MinWidth(0).FontSize(textXs).LineHeight(lhXs).
			TextColor(fg).TextAlign(ui.Start).MaxLines(1).Ellipsis("…")
	})
	if b.Clicked() {
		a.hdsRepoOpenFolder(v.sel, g.Machine, g.Name, g.MainPath)
	}
}

func (v *hdsRepoView) worktree(g herdr.RepoGroup, wt herdr.RepoWorktreeItem) {
	a, c, p := v.a, v.c, v.p
	ws := wt.Workspace
	key := v.host + "\x00wt:" + ws.ID
	closed := a.hds.repo.closed(key)
	items := v.itemsByWs[ws.ID]
	hasItems := len(items) > 0

	title := ws.Label
	if title == "" {
		title = wt.Git.DisplayBranch()
	}
	if title == "" {
		title = herdr.RepoBaseName(ws.Folder)
	}
	tailLabel, ahead, behind := herdr.FormatGitTail(title, wt.Git.RepoName, wt.Git.DisplayBranch(), wt.Git.Ahead, wt.Git.Behind, true)
	pinned := v.sel.Host != nil && a.hdsIsWorkspacePinned(v.sel.Host.ID, ws)
	muted := v.sel.State.Muted != nil && v.sel.State.Muted[ws.ID]
	waiting, working := hdsRepoItemsStatus(items)

	ui.Column(c.Key("wt:" + ws.ID)).Shrink(0).Transition(a.hdsGroupMotion()).Children(func() {
		row := ui.ButtonBase(c.Key("wthead")).FillWidth().Height(26).Shrink(0).Radius(mgRowRadius).
			Padding(0, sbHeadEnd, 0, 8).Gap(6).AlignItems(ui.Center).Label(title)
		row.Transition(colorFade(180 * time.Millisecond))
		if ws.Folder != "" {
			szTitleTip(c, p, row, herdr.ShortCwd(ws.Folder))
		}
		a.hdsWsMenu(v.sel, row, &ws)
		hov := row.Hovered() && a.hds.ctxMenu == nil
		if hov {
			row.Background(sbHoverFill(p))
		}
		newChatClicked := false
		row.Children(func() {
			ui.Icon(c, hdciGitBranch).Size(12, 12).Shrink(0).TextColor(p.MutedForeground.Alpha(0.75))
			nameEl := ui.Text(c, title).FontSize(textSm).LineHeight(lhSm).FontWeight(500).
				TextColor(p.Foreground.Alpha(0.88)).Shrink(1).MinWidth(0).TextAlign(ui.Start).MaxLines(1).Ellipsis("…")
			if tailLabel == "" && ahead == 0 && behind == 0 {
				nameEl.Grow(1)
			}
			if pinned {
				ui.Icon(c, sbIPinFill).Size(9.5, 9.5).Shrink(0).TextColor(p.MutedForeground.Alpha(0.65))
			}
			if muted {
				ui.Icon(c, hdsIBellOff).Size(10, 10).Shrink(0).TextColor(p.MutedForeground.Alpha(0.55))
			}
			if tailLabel != "" || ahead > 0 || behind > 0 {
				ui.Spacer(c.Key("sp")).Grow(1).MinWidth(4)
				hdsRepoGitTail(c, p, tailLabel, ahead, behind)
			}
			if closed && hasItems {
				ui.Row(c.Key("count")).Shrink(0).Gap(4).AlignItems(ui.Center).Transition(hdsPop(.8)).Children(func() {
					switch {
					case waiting:
						hdsStatusDot(c, p, herdr.StatusBlocked, "wt-"+ws.ID)
					case working:
						hdsWsSpin(c, p, 10)
					}
					sbHeadCount(c, p, len(items))
				})
			} else if !hasItems && hov && v.sel.Store != nil {
				lbl := i18n.T("herdr.newTab.title", "New chat")
				if b := sbHeadButton(c, p, "wt-newchat", sbIPlus, lbl).Tooltip(lbl); b.Clicked() {
					newChatClicked = true
				}
			}
		})
		if newChatClicked {
			a.hdncNewChatIn(v.sel, ws, nil)
		} else if row.Clicked() {
			if hasItems {
				a.hds.repo.set(key, !closed)
			} else if v.sel.Store != nil {
				a.hdncNewChatIn(v.sel, ws, nil)
			}
		}

		if hdsReveal(c, "wt-in", !closed && hasItems, func(b ui.Element) {
			b.PaddingStart(14).Children(func() {
				var tabIDs []string
				for _, t := range v.sel.State.Snapshot.SpaceTabs(ws) {
					tabIDs = append(tabIDs, t.ID)
				}
				a.hdsSpaceRows(c, p, v.sel, ws, items, tabIDs, false, v.activeTab, v.now)
			})
		}) {
			a.hds.folding = true
		}
	})
}

func (v *hdsRepoView) groupStats(g herdr.RepoGroup) (count int, waiting, working bool) {
	add := func(items []herdr.Conversation) {
		count += len(items)
		wt, wk := hdsRepoItemsStatus(items)
		waiting = waiting || wt
		working = working || wk
	}
	if g.MainWorkspace != nil {
		add(v.itemsByWs[g.MainWorkspace.ID])
	}
	for _, wt := range g.Worktrees {
		add(v.itemsByWs[wt.Workspace.ID])
	}
	return count, waiting, working
}

func hdsRepoItemsStatus(items []herdr.Conversation) (waiting, working bool) {
	for _, cv := range items {
		switch hdsRowStatus(cv) {
		case herdr.StatusBlocked:
			waiting = true
		case herdr.StatusWorking:
			working = true
		}
	}
	return waiting, working
}

// hdsRepoTerminalMark renders a crisp terminal icon for non-agent shell tabs
// in the Repo / Worktree style, matching hdsAgentMark's 11x11 slot and muted
// tint so agent tabs and terminal tabs align seamlessly.
func hdsRepoTerminalMark(c *ui.Context, p *theme.Palette, muted bool) ui.Element {
	ink := p.Foreground.Alpha(0.75)
	if muted {
		ink = hdsAgentMarkInk(p)
	}
	b := ui.Box(c.Key("repo-term-mark")).Size(11, 11).Shrink(0).Justify(ui.Center).AlignItems(ui.Center)
	b.Children(func() {
		ui.Icon(c.Key("ic"), hdciSquareTerminal).Size(10, 10).TextColor(ink).Label(i18n.T("herdr.newTab.terminal", "Terminal"))
	})
	return b
}

// hdsRepoGitTail draws the concise git tail (branch, ↑ahead, ↓behind) on a
// repository or worktree row.
func hdsRepoGitTail(c *ui.Context, p *theme.Palette, label string, ahead, behind int) {
	ui.Row(c.Key("git-tail")).Shrink(1).MinWidth(0).Gap(4).AlignItems(ui.Center).Children(func() {
		if label != "" {
			ui.Text(c, label).Shrink(1).MinWidth(0).MaxWidth(96).FontSize(11).LineHeight(1.3).
				TextColor(p.MutedForeground.Alpha(0.75)).MaxLines(1).Ellipsis("…")
		}
		if ahead > 0 {
			ui.Text(c, "↑"+strconv.Itoa(ahead)).Shrink(0).FontSize(11).LineHeight(1.3).
				FontFeatures("tnum").TextColor(hdsEmerald500).NoWrap()
		}
		if behind > 0 {
			ui.Text(c, "↓"+strconv.Itoa(behind)).Shrink(0).FontSize(11).LineHeight(1.3).
				FontFeatures("tnum").TextColor(hdsRed500).NoWrap()
		}
	})
}

// hdsRepoCtxMenuItems draws the right-click context menu for a virtual
// repository parent (no main checkout workspace open yet).
func (a *App) hdsRepoCtxMenuItems(c *ui.Context, p *theme.Palette, sel hdsSel, m hdsCtxMenu, open bool) {
	s := &a.hds
	rc := m.repo
	if rc == nil {
		return
	}
	if sbMenuItem(c, p, "repo-open-main", cmpFolderOpen, p.Foreground, i18n.T("herdr.sidebar.openMainCheckout", "Open main checkout"), p.Foreground, nil).Clicked() && open {
		s.ctxMenu, s.ctxSubOpen = nil, ""
		a.hdsRepoOpenFolder(sel, rc.machine, rc.name, rc.mainPath)
	}
	if sbMenuItem(c, p, "repo-new-wt", hdciGitBranch, p.Foreground, i18n.T("herdr.worktree.repo.newMenu", "New worktree…"), p.Foreground, nil).Clicked() && open {
		s.ctxMenu, s.ctxSubOpen = nil, ""
		a.hdsOpenRepoWorktree(sel, nil, rc.mainPath, rc.machine, herdr.WorktreeSourceRemote)
	}
	menuSeparator(c, p)
	if sbMenuItem(c, p, "repo-open-repo", artFIFolderOpen, p.Foreground, i18n.T("herdr.sidebar.openRepository", "Open repository…"), p.Foreground, nil).Clicked() && open {
		s.ctxMenu, s.ctxSubOpen = nil, ""
		a.hdsOpenRepository(sel, rc.machine)
	}
}

// hdsOpenRepository lets the user pick a local folder (or opens the New
// Workspace dialog on a remote host/machine) and opens a workspace in it.
// Only used when hdsRepoOn() is active.
func (a *App) hdsOpenRepository(sel hdsSel, machine string) {
	if sel.Store == nil {
		return
	}
	local := machine == "" && (sel.Host == nil || !sel.Host.Remote)
	if !local {
		a.hdsOpenNewWorkspace(sel)
		if machine != "" {
			a.hdsPickMachine(sel.Store, machine)
		}
		return
	}
	recent := hdsRecentFolders(sel.State.Snapshot)
	a.pickFolderFrom(hdsPickFrom("", recent, runtime.GOOS == "windows"), func(path string) {
		if path == "" {
			return
		}
		a.hdsRepoOpenFolder(sel, "", herdr.RepoBaseName(path), path)
	})
}

// hdsRepoOpenFolder focuses an existing workspace for (machine, folder) or
// creates a new workspace in that folder.
func (a *App) hdsRepoOpenFolder(sel hdsSel, machine, label, folder string) {
	if sel.Store == nil || sel.Host == nil || strings.TrimSpace(folder) == "" {
		return
	}
	normTarget := hdsRepoNormPath(folder)
	for _, ws := range sel.State.Snapshot.Workspaces {
		if ws.Machine == machine && hdsRepoNormPath(ws.Folder) == normTarget {
			a.hdsRepoFocusWorkspace(sel, ws.ID)
			return
		}
	}
	st, host := sel.Store, sel.Host.ID
	agent := a.hdsFallbackAgent(sel.State.Installed)
	chat := herdr.AgentHasChat(string(agent))
	start := agent
	if chat {
		start = ""
	}
	permMode := hdsSavedPermMode(agent)
	if label == "" {
		label = herdr.RepoBaseName(folder)
	}
	go func() {
		pane, err := st.NewWorkspaceOn(a.ctx, machine, label, folder, start, nil, permMode)
		a.update(func() {
			if err != nil {
				a.pushToast(toastError, i18n.T("herdr.worktree.openFailed", "Couldn't open the worktree: {{error}}", "error", hdsErrText(err)), "")
				return
			}
			a.hdsRepoStatusAgain(host)
			if pane != "" {
				a.hdsEnterSpace(host, st, pane, agent, folder, permMode)
			}
		})
	}()
}

// hdsRepoFocusWorkspace unfolds the repo/worktree group holding wsID and
// navigates to its best active conversation (or remembers it if empty).
func (a *App) hdsRepoFocusWorkspace(sel hdsSel, wsID string) {
	if sel.Host == nil || wsID == "" {
		return
	}
	host := sel.Host.ID
	snap := sel.State.Snapshot
	groups := herdr.BuildRepoTree(a.hdsSortedSpaces(sel), a.hdsRepoStatusFor(host), a.hds.spaceSort == hdsSortName)
	a.hdsRepoRevealWorkspace(host, groups, wsID)

	if sel.Store == nil || sel.Activity == nil {
		return
	}
	spaceID := wsID
	if sp := snap.SpaceOf(wsID); sp != nil {
		spaceID = sp.ID
	}
	act := sel.Activity.State()
	list := a.hdsConversations(sel, &act, spaceID)
	pane, keep := hdsPickInAt(list, a.hds.shownPane, a.hds.lastIn[hdsLastKey(host, spaceID)], time.Now().UnixMilli())
	if !keep && pane != "" {
		a.hdsOpenPane(host, pane)
	} else if pane == "" {
		if ws := snap.FindWorkspace(spaceID); ws != nil {
			a.hdncNewChatIn(sel, *ws, nil)
		}
	}
}

func hdsRepoNormPath(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	p = strings.TrimRight(p, "/")
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}
