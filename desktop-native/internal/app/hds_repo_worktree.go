package app

// Repository-Worktree style dialogs (strictly gated on a.hdsRepoOn()):
//   1. 4-Source Worktree Dialog (New / Local / Remote / Open, defaulting to Remote)
//   2. Enhanced Remove Worktree Dialog (Delete local branch checkbox default ON,
//      submodule unpushed warning, agy conversation archiving, and 2-step
//      git branch -d -> -D confirmation on unmerged branches).

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// hdsRepoWtDlg is the 4-source New/Local/Remote/Open worktree dialog state.
type hdsRepoWtDlg struct {
	open        bool
	pres        presence
	seq         int
	host        string
	workspaceID string
	folder      string
	machine     string
	repoHint    string

	source     herdr.WorktreeSource
	query      map[herdr.WorktreeSource]string
	at         int
	focusInput bool

	loading    bool
	fetching   bool
	fetchErr   string
	notGitPath string
	data       *herdr.WorktreeSources

	busy   bool
	err    string
	scroll ui.ScrollState
}

// hdsRepoRmDlg is the enhanced Remove Worktree dialog state (with Delete local
// branch, submodule warnings, agy archiving, and 2-step -d -> -D confirmation).
type hdsRepoRmDlg struct {
	open bool
	pres presence
	seq  int
	host string
	ws   herdr.Workspace

	loading      bool
	info         *herdr.WorktreeRemoveInfo
	deleteBranch bool
	forceNext    bool

	busy     bool
	busyText string
	err      string

	// Populated when the worktree was already removed but git branch -d refused
	// an unmerged branch, prompting the user to force-delete (-D) or keep it.
	branchRefused  string
	refusedMain    string
	refusedMachine string
	refusedMsg     string
}

var hdsRepoWtTabs = []herdr.WorktreeSource{
	herdr.WorktreeSourceNew,
	herdr.WorktreeSourceLocal,
	herdr.WorktreeSourceRemote,
	herdr.WorktreeSourceOpen,
}

// hdsOpenRepoWorktree opens the 4-source worktree dialog for ws or (folder, machine).
// Only activates when a.hdsRepoOn() is true. Defaults to Remote when source == "".
func (a *App) hdsOpenRepoWorktree(sel hdsSel, ws *herdr.Workspace, folder, machine string, source herdr.WorktreeSource) {
	if !a.hdsRepoOn() {
		return
	}
	if source == "" {
		source = herdr.WorktreeSourceRemote
	}
	d := &a.hds.repoWt
	seq := d.seq + 1
	host := ""
	if sel.Host != nil {
		host = sel.Host.ID
	}
	wsID, hint := "", ""
	if ws != nil {
		wsID = ws.ID
		machine = ws.Machine
		if folder == "" {
			folder = sel.State.Snapshot.WorkspaceFolder(*ws)
		}
		hint = ws.Label
		if ws.WorktreeOf != "" {
			hint = herdr.RepoBaseName(ws.WorktreeOf)
		}
	} else if folder != "" {
		hint = herdr.RepoBaseName(folder)
	}
	*d = hdsRepoWtDlg{
		open:        true,
		pres:        d.pres,
		seq:         seq,
		host:        host,
		workspaceID: wsID,
		folder:      folder,
		machine:     machine,
		repoHint:    hint,
		source:      source,
		query:       map[herdr.WorktreeSource]string{},
		focusInput:  true,
		loading:     true,
		fetching:    true,
	}
	a.hdsRepoWtLoad(sel, seq, true)
}

func (a *App) hdsRepoWtLoad(sel hdsSel, seq int, runFetch bool) {
	d := &a.hds.repoWt
	st := sel.Store
	if st == nil {
		d.loading, d.fetching = false, false
		return
	}
	req := herdr.WorktreeSourcesRequest{
		Workspace: d.workspaceID,
		Folder:    d.folder,
		Machine:   d.machine,
	}
	// Step 1: fast read (no git fetch) so Local, Open, and cached Remote branches appear immediately.
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		got, err := st.WorktreeSources(ctx, req)
		cancel()
		a.update(func() {
			if d.seq != seq {
				return
			}
			d.loading = false
			if err != nil {
				d.fetching = false
				var ae *herdr.WorktreeActionError
				if errors.As(err, &ae) && ae.Code == "not_git" {
					d.notGitPath = d.folder
					if d.notGitPath == "" {
						d.notGitPath = d.repoHint
					}
					return
				}
				d.err = hdsErrText(err)
				return
			}
			d.data = &got
			d.focusInput = true
		})
		if err != nil || !runFetch {
			return
		}
		// Step 2: async git fetch --all --prune so Remote lists up-to-date refs without blocking UI.
		fetchReq := req
		fetchReq.Fetch = true
		fctx, fcancel := context.WithTimeout(a.ctx, 130*time.Second)
		fetched, ferr := st.WorktreeSources(fctx, fetchReq)
		fcancel()
		a.update(func() {
			if d.seq != seq {
				return
			}
			d.fetching = false
			if ferr != nil {
				d.fetchErr = hdsErrText(ferr)
				return
			}
			d.data = &fetched
			d.fetchErr = fetched.FetchError
		})
	}()
}

// hdsRepoWtSelectSource switches tabs in the 4-source dialog, preserving each
// tab's independent filter/input text.
func (d *hdsRepoWtDlg) selectSource(src herdr.WorktreeSource) {
	if d.source == src {
		return
	}
	d.source = src
	d.at = 0
	d.err = ""
	d.focusInput = true
}

// hdsRepoFilterLocal filters local branches case-insensitively by query.
func hdsRepoFilterLocal(list []herdr.LocalBranch, q string) []herdr.LocalBranch {
	f := strings.ToLower(strings.TrimSpace(q))
	if f == "" {
		return list
	}
	out := make([]herdr.LocalBranch, 0, len(list))
	for _, b := range list {
		if strings.Contains(strings.ToLower(b.Name), f) {
			out = append(out, b)
		}
	}
	return out
}

// hdsRepoFilterRemote filters remote branches case-insensitively against Full/Short.
func hdsRepoFilterRemote(list []herdr.RemoteBranch, q string) []herdr.RemoteBranch {
	f := strings.ToLower(strings.TrimSpace(q))
	if f == "" {
		return list
	}
	out := make([]herdr.RemoteBranch, 0, len(list))
	for _, r := range list {
		if strings.Contains(strings.ToLower(r.Full), f) || strings.Contains(strings.ToLower(r.Short), f) {
			out = append(out, r)
		}
	}
	return out
}

// hdsRepoFilterOpen filters existing checkouts case-insensitively by branch or path.
func hdsRepoFilterOpen(list []herdr.WorktreeCheckout, q string) []herdr.WorktreeCheckout {
	f := strings.ToLower(strings.TrimSpace(q))
	if f == "" {
		return list
	}
	out := make([]herdr.WorktreeCheckout, 0, len(list))
	for _, w := range list {
		if strings.Contains(strings.ToLower(w.Branch), f) || strings.Contains(strings.ToLower(w.Path), f) {
			out = append(out, w)
		}
	}
	return out
}

func hdsRepoAgo(unixSec int64, now time.Time) string {
	if unixSec <= 0 {
		return ""
	}
	d := now.Unix() - unixSec
	if d < 0 {
		d = 0
	}
	switch {
	case d < 3600:
		m := max(1, int((d+30)/60))
		return fmt.Sprintf("%dm", m)
	case d < 86400:
		return fmt.Sprintf("%dh", int((d+1800)/3600))
	case d < 86400*60:
		return fmt.Sprintf("%dd", int((d+43200)/86400))
	default:
		return fmt.Sprintf("%dmo", int((d+86400*15)/(86400*30)))
	}
}

func hdsRepoTabLabel(src herdr.WorktreeSource) string {
	switch src {
	case herdr.WorktreeSourceNew:
		return i18n.T("herdr.worktree.repo.tabNew", "New")
	case herdr.WorktreeSourceLocal:
		return i18n.T("herdr.worktree.repo.tabLocal", "Local")
	case herdr.WorktreeSourceRemote:
		return i18n.T("herdr.worktree.repo.tabRemote", "Remote")
	case herdr.WorktreeSourceOpen:
		return i18n.T("herdr.worktree.repo.tabOpen", "Open")
	default:
		return string(src)
	}
}

func hdsRepoWtPlaceholder(src herdr.WorktreeSource) string {
	switch src {
	case herdr.WorktreeSourceNew:
		return i18n.T("herdr.worktree.repo.placeholderNew", "Branch name")
	case herdr.WorktreeSourceOpen:
		return i18n.T("herdr.worktree.repo.placeholderOpen", "Filter worktrees")
	default:
		return i18n.T("herdr.worktree.repo.placeholderBranch", "Filter branches")
	}
}

// hdsRepoWtDialog renders the 4-source worktree dialog.
func (a *App) hdsRepoWtDialog(c *ui.Context, p *theme.Palette, sel hdsSel) {
	d := &a.hds.repoWt
	if d.open && !a.hdsRepoOn() {
		d.open = false
	}
	if d.host != "" {
		sel = a.hdsOnHost(sel, d.host)
	}
	if d.query == nil {
		d.query = map[herdr.WorktreeSource]string{}
	}
	cancel := func() {
		if !d.busy {
			d.open = false
		}
	}

	var locals []herdr.LocalBranch
	var remotes []herdr.RemoteBranch
	var opens []herdr.WorktreeCheckout
	if d.data != nil {
		locals = hdsRepoFilterLocal(d.data.Local, d.query[herdr.WorktreeSourceLocal])
		remotes = hdsRepoFilterRemote(d.data.Remote, d.query[herdr.WorktreeSourceRemote])
		opens = hdsRepoFilterOpen(d.data.Worktrees, d.query[herdr.WorktreeSourceOpen])
	}
	rowCount := func() int {
		switch d.source {
		case herdr.WorktreeSourceLocal:
			return len(locals)
		case herdr.WorktreeSourceRemote:
			return len(remotes)
		case herdr.WorktreeSourceOpen:
			return len(opens)
		default:
			return 0
		}
	}
	clampAt := func() {
		n := rowCount()
		if n == 0 {
			d.at = 0
		} else if d.at < 0 {
			d.at = 0
		} else if d.at >= n {
			d.at = n - 1
		}
	}
	clampAt()

	submit := func() {
		if d.busy || d.loading || d.notGitPath != "" || sel.Store == nil {
			return
		}
		d.err = ""
		req := herdr.WorktreeCreateRequest{
			Workspace: d.workspaceID,
			Folder:    d.folder,
			Machine:   d.machine,
			Source:    d.source,
		}
		switch d.source {
		case herdr.WorktreeSourceNew:
			name := strings.TrimSpace(d.query[herdr.WorktreeSourceNew])
			if name == "" {
				d.err = i18n.T("herdr.worktree.repo.errEmptyBranch", "Type a branch name.")
				return
			}
			req.Branch = name
		case herdr.WorktreeSourceLocal:
			if len(locals) == 0 {
				d.err = i18n.T("herdr.worktree.repo.errPickBranch", "Pick a branch.")
				return
			}
			req.Branch = locals[min(d.at, len(locals)-1)].Name
		case herdr.WorktreeSourceRemote:
			if len(remotes) == 0 {
				d.err = i18n.T("herdr.worktree.repo.errPickBranch", "Pick a branch.")
				return
			}
			req.RemoteRef = remotes[min(d.at, len(remotes)-1)].Full
		case herdr.WorktreeSourceOpen:
			if len(opens) == 0 {
				d.err = i18n.T("herdr.worktree.repo.errPickBranch", "Pick a branch.")
				return
			}
			chosen := opens[min(d.at, len(opens)-1)]
			if chosen.Workspace != "" && sel.State.Snapshot.FindWorkspace(chosen.Workspace) != nil {
				d.open = false
				a.hdsRepoFocusWorkspace(sel, chosen.Workspace)
				return
			}
			req.Path = chosen.Path
		}
		a.hdsRepoWtRun(sel, req)
	}

	repoName := d.repoHint
	if d.data != nil && d.data.Repo != "" {
		repoName = d.data.Repo
	}
	title := i18n.T("herdr.worktree.repo.titlePlain", "New worktree")
	if repoName != "" {
		title = i18n.T("herdr.worktree.repo.title", "New worktree of {{repo}}", "repo", repoName)
	}

	msgDialog(c, p, "hds-repo-wt", &d.pres, d.open, cancel, 540, func() {
		g4DlgHeader(c, p, title, "")
		ui.Column(c).Gap(10).Padding(sgStep6, sgStep16).Children(func() {
			// 4-source tab bar: New | Local | Remote | Open (+ Refresh on Remote)
			ui.Row(c.Key("tabs")).FillWidth().Gap(4).AlignItems(ui.Center).Children(func() {
				for _, src := range hdsRepoWtTabs {
					src := src
					on := d.source == src
					lbl := hdsRepoTabLabel(src)
					tb := ui.ButtonBase(c.Key("tab-"+string(src))).Height(26).Padding(0, 10).Radius(radiusSm).Gap(5).
						AlignItems(ui.Center).Label(lbl)
					if on {
						tb.Background(p.Muted)
					} else if tb.Hovered() {
						tb.Background(sbHoverFill(p))
					}
					fg := p.MutedForeground
					if on {
						fg = p.Foreground
					}
					tb.Children(func() {
						w := 400
						if on {
							w = 500
						}
						ui.Text(c, lbl).FontSize(textXs).FontWeight(w).LineHeight(lhXs).TextColor(fg).NoWrap()
						if src == herdr.WorktreeSourceRemote && d.fetching {
							hdsWsSpin(c, p, 10)
						}
					})
					if tb.Clicked() && !d.busy {
						d.selectSource(src)
					}
				}
				ui.Spacer(c).Grow(1)
				if d.source == herdr.WorktreeSourceRemote && !d.loading && d.notGitPath == "" {
					lbl := i18n.T("herdr.worktree.repo.refresh", "Refresh")
					rb := ui.ButtonBase(c.Key("refresh")).Height(24).Padding(0, 7).Gap(4).Radius(radiusSm).
						AlignItems(ui.Center).Disabled(d.fetching || d.busy).Label(lbl)
					if rb.Hovered() && !d.fetching && !d.busy {
						rb.Background(sbHoverFill(p))
					}
					rb.Children(func() {
						if d.fetching {
							hdsWsSpin(c, p, 11)
						} else {
							ui.Icon(c, hdsIRefreshCw).Size(11, 11).TextColor(p.MutedForeground)
						}
						ui.Text(c, lbl).FontSize(11).LineHeight(1.3).TextColor(p.MutedForeground).NoWrap()
					})
					if rb.Clicked() && !d.fetching && !d.busy {
						d.fetching = true
						d.fetchErr = ""
						a.hdsRepoWtLoad(sel, d.seq, true)
					}
				}
			})

			// Detail line.
			detail := a.hdsRepoWtDetail(d)
			ui.Text(c, detail).FillWidth().FontSize(textXs).LineHeight(1.45).TextColor(p.MutedForeground).TextAlign(ui.Start)

			// Filter / branch-name input + keyboard navigation (Up/Down/Enter/Esc; Left/Right stay in input).
			if !d.loading && d.notGitPath == "" && d.data != nil {
				curVal := d.query[d.source]
				ph := hdsRepoWtPlaceholder(d.source)
				ui.Row(c.Key("in-wrap")).FillWidth().Height(32).Padding(0, 10).Gap(6).Radius(radiusMd).
					AlignItems(ui.Center).Background(p.Background).Border(1, p.Border).Children(func() {
					if d.source != herdr.WorktreeSourceNew {
						ui.Icon(c, luSearch).Size(12.5, 12.5).Shrink(0).TextColor(p.MutedForeground)
					} else {
						ui.Icon(c, hdciGitBranch).Size(12.5, 12.5).Shrink(0).TextColor(p.MutedForeground)
					}
					in := ui.TextInputBase(c.Key("wt-input-"+string(d.source)), &curVal).PlainSelection().
						Placeholder(ph).PlaceholderColor(p.MutedForeground).Label(ph).
						TextColor(p.Foreground).FontSize(textSm).LineHeight(lhSm).
						Grow(1).MinWidth(0).Height(28).Padding(0).Background(ui.Transparent).BorderWidth(0)
					if d.source == herdr.WorktreeSourceNew {
						in.Font(theme.FontMono).FontSize(textXs)
					}
					if d.focusInput || d.pres.entering {
						in.Focus()
						d.focusInput = false
					}
					if curVal != d.query[d.source] {
						d.query[d.source] = curVal
						d.at = 0
						d.err = ""
						// Recompute filtered slices immediately for same-frame key handling.
						locals = hdsRepoFilterLocal(d.data.Local, d.query[herdr.WorktreeSourceLocal])
						remotes = hdsRepoFilterRemote(d.data.Remote, d.query[herdr.WorktreeSourceRemote])
						opens = hdsRepoFilterOpen(d.data.Worktrees, d.query[herdr.WorktreeSourceOpen])
						clampAt()
					}
					in.OnTextKey(func(k ui.TextKey) bool {
						if k.Mods != 0 {
							return false
						}
						switch k.Key {
						case ui.KeyEscape:
							cancel()
							return true
						case ui.KeyDown:
							if n := rowCount(); n > 0 {
								d.at = (d.at + 1) % n
								return true
							}
						case ui.KeyUp:
							if n := rowCount(); n > 0 {
								d.at = (d.at - 1 + n) % n
								return true
							}
						case ui.KeyEnter:
							submit()
							return true
						}
						return false
					})
					if curVal != "" {
						xb := ui.ButtonBase(c.Key("wt-clear")).Size(18, 18).Shrink(0).Radius(4).Justify(ui.Center).AlignItems(ui.Center).
							Label(i18n.T("common.clear", "Clear"))
						if xb.Hovered() {
							xb.Background(p.Foreground.Alpha(0.06))
						}
						xb.Children(func() { ui.Icon(c, hdsIX).Size(11, 11).TextColor(p.MutedForeground) })
						if xb.Clicked() {
							d.query[d.source] = ""
							d.at = 0
							d.focusInput = true
						}
					}
				})

				// List area for Local / Remote / Open.
				if d.source != herdr.WorktreeSourceNew {
					now := c.Now()
					ui.Scroll(c.Key("wt-list")).TrackScroll(&d.scroll).FillWidth().Height(230).Children(func() {
						ui.Column(c).FillWidth().Gap(2).Children(func() {
							switch d.source {
							case herdr.WorktreeSourceLocal:
								if len(locals) == 0 {
									empty := i18n.T("herdr.worktree.repo.noMatchingBranches", "No matching branches.")
									if len(d.data.Local) == 0 && strings.TrimSpace(d.query[d.source]) == "" {
										empty = i18n.T("herdr.worktree.repo.noLocal", "No local branches.")
									}
									hdsRepoWtEmpty(c, p, empty)
									return
								}
								for i, b := range locals {
									openWs := b.Workspace != "" || hdsRepoHasWorkspaceForPath(sel.State.Snapshot, d.machine, b.CheckedOutPath)
									if hdsRepoWtRow(c, p, "loc-"+b.Name, b.Name, "", false, openWs, hdsRepoAgo(b.At, now), i == d.at, d.busy) {
										d.at = i
										submit()
									}
								}
							case herdr.WorktreeSourceRemote:
								if len(remotes) == 0 {
									empty := i18n.T("herdr.worktree.repo.noMatchingBranches", "No matching branches.")
									if len(d.data.Remote) == 0 && strings.TrimSpace(d.query[d.source]) == "" {
										empty = i18n.T("herdr.worktree.repo.noRemote", "No remote branches.")
									}
									hdsRepoWtEmpty(c, p, empty)
									return
								}
								for i, r := range remotes {
									openWs := r.Workspace != "" || hdsRepoHasWorkspaceForPath(sel.State.Snapshot, d.machine, r.CheckedOutPath)
									if hdsRepoWtRow(c, p, "rem-"+r.Full, r.Full, "", false, openWs, hdsRepoAgo(r.At, now), i == d.at, d.busy) {
										d.at = i
										submit()
									}
								}
							case herdr.WorktreeSourceOpen:
								if len(opens) == 0 {
									hdsRepoWtEmpty(c, p, i18n.T("herdr.worktree.repo.noMatchingWorktrees", "No matching worktrees."))
									return
								}
								for i, w := range opens {
									name := w.Branch
									if name == "" {
										name = i18n.T("herdr.worktree.repo.detached", "detached")
									}
									openWs := w.Workspace != "" || hdsRepoHasWorkspaceForPath(sel.State.Snapshot, d.machine, w.Path)
									ago := ""
									if !openWs && w.At > 0 {
										ago = hdsRepoAgo(w.At, now)
									}
									if hdsRepoWtRow(c, p, "open-"+w.Path, name, herdr.ShortCwd(w.Path), w.Main, openWs, ago, i == d.at, d.busy) {
										d.at = i
										submit()
									}
								}
							}
						})
					})
				}
			}

			// Non-fatal remote fetch error banner (stays on Remote tab, does not block list).
			if d.source == herdr.WorktreeSourceRemote && d.fetchErr != "" {
				ui.Row(c.Key("fetch-err")).FillWidth().Padding(6, 8).Gap(6).Radius(radiusSm).
					Background(p.Destructive.Alpha(0.1)).AlignItems(ui.Center).Children(func() {
					ui.Icon(c, apIAlertCircle).Size(12.5, 12.5).Shrink(0).TextColor(p.Destructive)
					ui.Text(c, i18n.T("herdr.worktree.repo.fetchFailed", "Couldn't fetch remote branches: {{error}}", "error", d.fetchErr)).
						Grow(1).Shrink(1).MinWidth(0).FontSize(textXs).LineHeight(1.35).TextColor(p.Destructive).MaxLines(2).Ellipsis("…")
				})
			}

			if d.err != "" {
				g4Xs(c, d.err, p.Destructive)
			}
		})

		actionLbl, canSubmit := a.hdsRepoWtAction(d, locals, remotes, opens)
		g4DlgFooter(c, func() {
			hint := a.hdsRepoWtHint(d, locals, remotes, opens)
			ui.Text(c, hint).FontSize(11).LineHeight(1.3).TextColor(p.MutedForeground).NoWrap()
			ui.Spacer(c).Grow(1)
			if g4Btn(c, p, g4B{v: g4Outline, label: i18n.T("common.cancel", "Cancel"), disabled: d.busy}).Clicked() {
				cancel()
			}
			if !d.loading && d.notGitPath == "" {
				if g4Btn(c, p, g4B{v: g4Primary, label: actionLbl, disabled: d.busy || !canSubmit, spin: d.busy}).Clicked() {
					submit()
				}
			}
		})
	})
}

func (a *App) hdsRepoWtDetail(d *hdsRepoWtDlg) string {
	if d.loading {
		if d.fetching {
			return i18n.T("herdr.worktree.repo.fetching", "Fetching remote branches…")
		}
		return i18n.T("herdr.worktree.repo.loading", "Loading…")
	}
	if d.notGitPath != "" {
		return i18n.T("herdr.worktree.repo.notGit", "{{path}} is not in a git repository.", "path", herdr.ShortCwd(d.notGitPath))
	}
	if d.data == nil {
		return i18n.T("herdr.worktree.repo.loading", "Loading…")
	}
	dest := ""
	if d.data.WorktreesRoot != "" && d.data.Repo != "" {
		dest = herdr.ShortCwd(strings.TrimRight(d.data.WorktreesRoot, "/")+"/"+d.data.Repo) + "/"
	} else if d.data.Repo != "" {
		dest = "~/.herdr/worktrees/" + d.data.Repo + "/"
	}
	switch d.source {
	case herdr.WorktreeSourceNew:
		return i18n.T("herdr.worktree.repo.detailNew", "A new branch starting from here, checked out in {{path}}.", "path", dest)
	case herdr.WorktreeSourceOpen:
		n := len(d.data.Worktrees)
		if n == 1 {
			return i18n.T("herdr.worktree.repo.detailOpen_one", "{{count}} checkout", "count", "1")
		}
		return i18n.T("herdr.worktree.repo.detailOpen_other", "{{count}} checkouts", "count", strconv.Itoa(n))
	default:
		if d.source == herdr.WorktreeSourceRemote && d.fetching && len(d.data.Remote) == 0 {
			return i18n.T("herdr.worktree.repo.fetching", "Fetching remote branches…")
		}
		return i18n.T("herdr.worktree.repo.detailBranch", "A branch already checked out opens that workspace. Otherwise it is checked out in {{path}}.", "path", dest)
	}
}

func (a *App) hdsRepoWtAction(d *hdsRepoWtDlg, locals []herdr.LocalBranch, remotes []herdr.RemoteBranch, opens []herdr.WorktreeCheckout) (string, bool) {
	if d.busy {
		return i18n.T("herdr.worktree.repo.working", "Working…"), false
	}
	switch d.source {
	case herdr.WorktreeSourceNew:
		return i18n.T("herdr.worktree.repo.create", "Create"), strings.TrimSpace(d.query[herdr.WorktreeSourceNew]) != ""
	case herdr.WorktreeSourceOpen:
		return i18n.T("herdr.worktree.repo.open", "Open"), len(opens) > 0
	case herdr.WorktreeSourceLocal:
		if len(locals) == 0 {
			return i18n.T("herdr.worktree.repo.checkout", "Checkout"), false
		}
		if locals[min(d.at, len(locals)-1)].CheckedOutPath != "" {
			return i18n.T("herdr.worktree.repo.open", "Open"), true
		}
		return i18n.T("herdr.worktree.repo.checkout", "Checkout"), true
	case herdr.WorktreeSourceRemote:
		if len(remotes) == 0 {
			return i18n.T("herdr.worktree.repo.checkout", "Checkout"), false
		}
		if remotes[min(d.at, len(remotes)-1)].CheckedOutPath != "" {
			return i18n.T("herdr.worktree.repo.open", "Open"), true
		}
		return i18n.T("herdr.worktree.repo.checkout", "Checkout"), true
	}
	return i18n.T("herdr.worktree.repo.create", "Create"), false
}

func (a *App) hdsRepoWtHint(d *hdsRepoWtDlg, locals []herdr.LocalBranch, remotes []herdr.RemoteBranch, opens []herdr.WorktreeCheckout) string {
	if d.loading || d.notGitPath != "" {
		return "esc"
	}
	if d.source == herdr.WorktreeSourceNew {
		return "↵ " + strings.ToLower(i18n.T("herdr.worktree.repo.create", "Create")) + " · esc"
	}
	act, ok := a.hdsRepoWtAction(d, locals, remotes, opens)
	if !ok {
		return "esc"
	}
	return "↑↓ · ↵ " + strings.ToLower(act) + " · esc"
}

func hdsRepoWtEmpty(c *ui.Context, p *theme.Palette, text string) {
	ui.Text(c, text).FillWidth().Padding(14, 8).FontSize(textSm).LineHeight(lhSm).
		TextColor(p.MutedForeground).TextAlign(ui.Center)
}

func hdsRepoWtRow(c *ui.Context, p *theme.Palette, key, label, sub string, isMain, isOpen bool, ago string, selected, disabled bool) bool {
	h := float32(30)
	if sub != "" {
		h = 42
	}
	b := ui.ButtonBase(c.Key(key)).FillWidth().Height(h).Shrink(0).Radius(radiusSm).
		Padding(0, 8).AlignItems(ui.Center).Disabled(disabled).Label(label)
	if selected {
		b.Background(p.Muted)
	} else if b.Hovered() && !disabled {
		b.Background(sbHoverFill(p))
	}
	b.Children(func() {
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(1).Children(func() {
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, label).Grow(1).Shrink(1).MinWidth(0).FontSize(textSm).LineHeight(lhSm).
					TextColor(p.Foreground).TextAlign(ui.Start).MaxLines(1).Ellipsis("…")
				if isMain {
					ui.Text(c, i18n.T("herdr.worktree.repo.mainCheckout", "main checkout")).Shrink(0).
						FontSize(11).LineHeight(1.3).TextColor(p.MutedForeground).NoWrap()
				}
				if isOpen {
					ui.Text(c, i18n.T("herdr.worktree.repo.openBadge", "open")).Shrink(0).
						FontSize(11).FontWeight(500).LineHeight(1.3).TextColor(p.Primary).NoWrap()
				} else if ago != "" {
					ui.Text(c, ago).Shrink(0).FontSize(11).LineHeight(1.3).FontFeatures("tnum").
						TextColor(p.MutedForeground).NoWrap()
				}
			})
			if sub != "" {
				ui.Text(c, sub).FillWidth().Font(theme.FontMono).FontSize(11).LineHeight(1.3).
					TextColor(p.MutedForeground).TextAlign(ui.Start).MaxLines(1).Ellipsis("…")
			}
		})
	})
	return b.Clicked() && !disabled
}

func hdsRepoHasWorkspaceForPath(snap herdr.Snapshot, machine, path string) bool {
	if path == "" {
		return false
	}
	norm := hdsRepoNormPath(path)
	for _, ws := range snap.Workspaces {
		if ws.Machine == machine && hdsRepoNormPath(ws.Folder) == norm {
			return true
		}
	}
	return false
}

func (a *App) hdsRepoWtRun(sel hdsSel, req herdr.WorktreeCreateRequest) {
	d := &a.hds.repoWt
	st := sel.Store
	if st == nil || sel.Host == nil {
		return
	}
	seq, host := d.seq, sel.Host.ID
	agent := a.hdsFallbackAgent(sel.State.Installed)
	d.busy, d.err = true, ""
	go func() {
		res, err := st.CreateWorktree(a.ctx, req)
		if err != nil {
			a.update(func() {
				if d.seq != seq {
					return
				}
				d.busy = false
				var ae *herdr.WorktreeActionError
				if errors.As(err, &ae) && ae.Code == "branch_exists" {
					d.err = i18n.T("herdr.worktree.repo.errBranchExists", "Branch {{branch}} already exists.", "branch", req.Branch)
					return
				}
				d.err = hdsErrText(err)
			})
			return
		}
		// If an open workspace already exists in that checkout, focus it directly.
		if res.Workspace != "" {
			a.update(func() {
				if d.seq == seq {
					d.busy = false
					d.open = false
				}
				a.hdsRepoStatusAgain(host)
				a.hdsRepoFocusWorkspace(sel, res.Workspace)
			})
			return
		}
		// Otherwise create a workspace in the worktree's checkout folder.
		label := res.Branch
		if label == "" {
			label = herdr.RepoBaseName(res.Path)
		}
		chat := herdr.AgentHasChat(string(agent))
		start := agent
		if chat {
			start = ""
		}
		permMode := hdsSavedPermMode(agent)
		pane, werr := st.NewWorkspaceOn(a.ctx, res.Machine, label, res.Path, start, nil, permMode)
		a.update(func() {
			if d.seq == seq {
				d.busy = false
			}
			if werr != nil {
				if d.seq == seq && d.open {
					d.err = hdsErrText(werr)
				} else {
					a.pushToast(toastError, i18n.T("herdr.worktree.openFailed", "Couldn't open the worktree: {{error}}", "error", hdsErrText(werr)), "")
				}
				return
			}
			if d.seq == seq {
				d.open = false
			}
			a.hdsRepoStatusAgain(host)
			if pane != "" {
				a.hdsEnterSpace(host, st, pane, agent, res.Path, permMode)
			}
		})
	}()
}

// ---- Enhanced Remove Worktree Dialog ----

// hdsOpenRepoRemove opens the enhanced Remove Worktree dialog for ws.
// Only activates when a.hdsRepoOn() is true.
func (a *App) hdsOpenRepoRemove(sel hdsSel, ws herdr.Workspace) {
	if !a.hdsRepoOn() {
		return
	}
	d := &a.hds.repoRm
	seq := d.seq + 1
	host := ""
	if sel.Host != nil {
		host = sel.Host.ID
	}
	*d = hdsRepoRmDlg{
		open:         true,
		pres:         d.pres,
		seq:          seq,
		host:         host,
		ws:           ws,
		loading:      true,
		deleteBranch: true, // default ON unless detached HEAD
	}
	st := sel.Store
	if st == nil {
		d.loading = false
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 20*time.Second)
		info, err := st.WorktreeRemoveInfo(ctx, ws.ID)
		cancel()
		a.update(func() {
			if d.seq != seq {
				return
			}
			d.loading = false
			if err != nil {
				d.err = hdsErrText(err)
				return
			}
			d.info = &info
			if info.Branch == "" {
				d.deleteBranch = false
			}
		})
	}()
}

// hdsRepoRmApplyError applies a removal error onto d (exported-style helper
// also exercised directly by unit tests for the -d -> -D state machine).
func (d *hdsRepoRmDlg) applyRemoveError(err error) {
	var ae *herdr.WorktreeActionError
	if errors.As(err, &ae) {
		switch ae.Code {
		case "branch_unmerged":
			if ae.WorktreeRemoved {
				branch := ae.Branch
				if branch == "" && d.info != nil {
					branch = d.info.Branch
				}
				mainPath := ae.Main
				if mainPath == "" && d.info != nil {
					mainPath = d.info.Main
				}
				machine := ae.Machine
				if machine == "" {
					machine = d.ws.Machine
				}
				d.branchRefused = branch
				d.refusedMain = mainPath
				d.refusedMachine = machine
				d.refusedMsg = ae.Message
				d.err = ""
				return
			}
		case "dirty":
			d.forceNext = true
			if d.info != nil {
				d.info.Dirty = true
			}
		case "detached":
			d.forceNext = true
		case "submodule_unpushed":
			d.forceNext = true
			if d.info != nil && len(ae.Submodules) > 0 {
				for _, name := range ae.Submodules {
					if !containsStr(d.info.UnpushedSubmodules, name) {
						d.info.UnpushedSubmodules = append(d.info.UnpushedSubmodules, name)
					}
				}
			}
		}
	}
	d.err = hdsErrText(hdsWorktreeWhy(err))
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// hdsRepoRmDialog renders the enhanced Remove Worktree dialog.
func (a *App) hdsRepoRmDialog(c *ui.Context, p *theme.Palette, sel hdsSel) {
	d := &a.hds.repoRm
	if d.open && !a.hdsRepoOn() {
		d.open = false
	}
	if d.host != "" {
		sel = a.hdsOnHost(sel, d.host)
	}
	cancel := func() {
		if !d.busy {
			d.open = false
		}
	}

	blocked := d.loading || d.info == nil || !d.info.Linked || d.info.Locked
	if d.branchRefused != "" {
		blocked = false
	}

	confirm := func() {
		if d.busy || blocked || sel.Store == nil {
			return
		}
		if d.branchRefused != "" {
			a.hdsRepoRmForceDeleteBranch(sel)
			return
		}
		a.hdsRepoRmExecute(sel)
	}

	title := i18n.T("herdr.worktree.repo.removeTitle", "Remove worktree {{name}}?", "name", d.ws.Title())
	msgDialog(c, p, "hds-repo-rm", &d.pres, d.open, cancel, 440, func() {
		if d.open && c.Shortcut(0, ui.KeyEnter) {
			confirm()
		}
		g4DlgHeader(c, p, title, "")
		ui.Column(c).Gap(10).Padding(sgStep6, sgStep16).Children(func() {
			switch {
			case d.loading:
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					hdsWsSpin(c, p, 12)
					g4Xs(c, i18n.T("herdr.worktree.repo.loading", "Loading…"), p.MutedForeground)
				})
			case d.info != nil && !d.info.Linked:
				g4Xs(c, i18n.T("herdr.worktree.repo.removeMainCheckout", "This is the repository's main checkout, not a worktree."), p.MutedForeground)
			case d.info != nil:
				path := d.info.Top
				if path == "" {
					path = d.ws.Folder
				}
				g4Text(c, i18n.T("herdr.worktree.repo.removeDetail", "Closes the workspace and deletes {{path}}.", "path", herdr.ShortCwd(path)),
					textSm, lhSm*textSm, 0, p.MutedForeground)

				// Step 1: Delete local branch checkbox (default ON unless detached HEAD).
				if d.branchRefused == "" && d.info.Branch != "" {
					lbl := i18n.T("herdr.worktree.repo.deleteBranch", "Delete local branch {{branch}}", "branch", d.info.Branch)
					if sCheckbox(c.Key("del-branch"), p, lbl, d.deleteBranch, d.busy) && !d.busy {
						d.deleteBranch = !d.deleteBranch
					}
				}

				if d.branchRefused == "" && d.info.Locked {
					msg := i18n.T("herdr.worktree.repo.warnLocked", "This worktree is locked.")
					if d.info.LockReason != "" {
						msg = i18n.T("herdr.worktree.repo.warnLockedReason", "This worktree is locked: {{reason}}", "reason", d.info.LockReason)
					}
					g4Xs(c, msg, p.Destructive)
				}
				if d.branchRefused == "" && d.info.Dirty {
					g4Xs(c, i18n.T("herdr.worktree.repo.warnDirty", "It has uncommitted changes: they will be lost."), p.Destructive)
				}
				if d.branchRefused == "" && len(d.info.UnpushedSubmodules) > 0 {
					names := strings.Join(d.info.UnpushedSubmodules, ", ")
					g4Xs(c, i18n.T("herdr.worktree.repo.warnSubmodule", "Submodule {{names}} has commits that aren't pushed anywhere: they will be lost.", "names", names), p.Destructive)
				}
			}

			// Step 2: -d failed due to unmerged branch; show git's error and ask for -D.
			if d.branchRefused != "" {
				if d.refusedMsg != "" {
					ui.Box(c.Key("refused-box")).FillWidth().Padding(8, 10).Radius(radiusSm).
						Background(p.Destructive.Alpha(0.1)).Children(func() {
						ui.Text(c, d.refusedMsg).FillWidth().Font(theme.FontMono).FontSize(11).LineHeight(1.4).
							TextColor(p.Destructive).Selectable()
					})
				}
				g4Text(c, i18n.T("herdr.worktree.repo.forceDeletePrompt", "Delete local branch {{branch}} anyway?", "branch", d.branchRefused),
					textSm, lhSm*textSm, 500, p.Foreground)
			}

			if d.err != "" {
				g4Xs(c, d.err, p.Destructive)
			}
		})

		g4DlgFooter(c, func() {
			if d.busy && d.busyText != "" {
				ui.Row(c).Gap(5).AlignItems(ui.Center).Children(func() {
					hdsWsSpin(c, p, 11)
					ui.Text(c, d.busyText).FontSize(11).TextColor(p.MutedForeground).NoWrap()
				})
				ui.Spacer(c).Grow(1)
			}
			cancelLbl := i18n.T("common.cancel", "Cancel")
			actionLbl := i18n.T("herdr.worktree.remove", "Remove worktree")
			if d.branchRefused != "" {
				cancelLbl = i18n.T("herdr.worktree.repo.keepBranch", "Keep branch")
				actionLbl = i18n.T("herdr.worktree.repo.deleteAnyway", "Delete anyway")
			}
			if g4Btn(c, p, g4B{v: g4Outline, label: cancelLbl, disabled: d.busy}).Clicked() {
				cancel()
			}
			if !blocked {
				if g4Btn(c, p, g4B{v: g4Danger, label: actionLbl, disabled: d.busy, spin: d.busy}).Clicked() {
					confirm()
				}
			}
		})
	})
}

func (a *App) hdsRepoRmExecute(sel hdsSel) {
	d := &a.hds.repoRm
	st := sel.Store
	if st == nil {
		return
	}
	seq, ws, shown := d.seq, d.ws, a.hds.shownPane
	host := d.host
	if host == "" && sel.Host != nil {
		host = sel.Host.ID
	}
	opts := herdr.RemoveWorktreeOptions{
		DeleteBranch: d.deleteBranch && d.info != nil && d.info.Branch != "",
		Force:        d.forceNext || (d.info != nil && (d.info.Dirty || len(d.info.UnpushedSubmodules) > 0)),
		ArchiveAgy:   true,
	}
	d.busy = true
	d.busyText = i18n.T("herdr.worktree.repo.removing", "Removing worktree…")
	d.err = ""

	go func() {
		res, err := st.RemoveWorktreeExt(a.ctx, ws, opts)
		a.update(func() {
			if d.seq != seq {
				return
			}
			d.busy = false
			d.busyText = ""
			if err != nil {
				if res.WorktreeRemoved {
					a.hdsRepoLeaveRemovedWorkspace(sel, ws, shown)
					a.hdsRepoStatusAgain(host)
				}
				d.applyRemoveError(err)
				return
			}
			a.hdsRepoLeaveRemovedWorkspace(sel, ws, shown)
			a.hdsRepoStatusAgain(host)
			d.open = false
		})
	}()
}

func (a *App) hdsRepoRmForceDeleteBranch(sel hdsSel) {
	d := &a.hds.repoRm
	st := sel.Store
	if st == nil || d.branchRefused == "" {
		return
	}
	seq := d.seq
	req := herdr.DeleteBranchRequest{
		Main:    d.refusedMain,
		Machine: d.refusedMachine,
		Branch:  d.branchRefused,
		Force:   true,
	}
	d.busy = true
	d.busyText = i18n.T("herdr.worktree.repo.deletingBranch", "Deleting branch…")
	d.err = ""

	go func() {
		err := st.DeleteWorktreeBranch(a.ctx, req)
		a.update(func() {
			if d.seq != seq {
				return
			}
			d.busy = false
			d.busyText = ""
			if err != nil {
				d.err = hdsErrText(err)
				return
			}
			d.open = false
		})
	}()
}

func (a *App) hdsRepoLeaveRemovedWorkspace(sel hdsSel, ws herdr.Workspace, shown string) {
	if shown == "" || shown != a.hds.shownPane {
		return
	}
	if pane := sel.State.Snapshot.FindPane(shown); pane != nil && ws.Has(pane.WorkspaceID) {
		a.navigate("/agents")
	}
}
