package herdr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// WorktreeSource identifies one of the 4 tabs in the Repository-Worktree
// worktree creation dialog (mirroring herdr-app's worktree mod).
type WorktreeSource string

const (
	WorktreeSourceNew    WorktreeSource = "new"
	WorktreeSourceLocal  WorktreeSource = "local"
	WorktreeSourceRemote WorktreeSource = "remote"
	WorktreeSourceOpen   WorktreeSource = "open"
)

// WorktreeActionError is a structured error returned by the extended worktree
// endpoints (/api/herdr/worktrees/sources, /create, /remove, /delete-branch).
// It unwraps to *WorktreeRefused so existing error handlers continue to work.
type WorktreeActionError struct {
	Code            string
	Message         string
	WorktreeRemoved bool
	Path            string
	Branch          string
	Main            string
	Machine         string
	Submodules      []string
}

func (e *WorktreeActionError) Error() string { return e.Message }

// Unwrap lets errors.As(..., &*WorktreeRefused) match a WorktreeActionError.
func (e *WorktreeActionError) Unwrap() error {
	return &WorktreeRefused{Code: e.Code, Message: e.Message}
}

// WorktreeSourcesRequest specifies the target repo for GET /api/herdr/worktrees/sources.
// Provide either Workspace or Folder (with optional Machine).
type WorktreeSourcesRequest struct {
	Workspace string
	Folder    string
	Machine   string
	Fetch     bool
}

// WorktreeCheckout is one checkout listed in WorktreeSources.Worktrees.
type WorktreeCheckout struct {
	Path      string `json:"path"`
	Branch    string `json:"branch"` // "" on detached HEAD
	Main      bool   `json:"main"`
	Here      bool   `json:"here"`
	Workspace string `json:"workspace"` // open workspace ID, or ""
	At        int64  `json:"at"`        // unix seconds of latest commit
}

// Folder returns the checkout's final path segment.
func (c WorktreeCheckout) Folder() string {
	p := strings.TrimRight(c.Path, `/\`)
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// LocalBranch is one refs/heads branch returned by GET /api/herdr/worktrees/sources.
type LocalBranch struct {
	Name           string `json:"name"`
	At             int64  `json:"at"`
	CheckedOutPath string `json:"checked_out_path"`
	Workspace      string `json:"workspace"`
}

// RemoteBranch is one refs/remotes branch (excluding HEAD) returned by
// GET /api/herdr/worktrees/sources.
type RemoteBranch struct {
	Full           string `json:"full"`   // e.g. "origin/feat/bar"
	Remote         string `json:"remote"` // e.g. "origin"
	Short          string `json:"short"`  // e.g. "feat/bar"
	At             int64  `json:"at"`
	LocalExists    bool   `json:"local_exists"`
	CheckedOutPath string `json:"checked_out_path"`
	Workspace      string `json:"workspace"`
}

// WorktreeSources is the response from GET /api/herdr/worktrees/sources.
type WorktreeSources struct {
	Repo          string             `json:"repo"`
	Main          string             `json:"main"`
	Top           string             `json:"top"`
	Linked        bool               `json:"linked"`
	WorktreesRoot string             `json:"worktrees_root"`
	Worktrees     []WorktreeCheckout `json:"worktrees"`
	Local         []LocalBranch      `json:"local"`
	Remote        []RemoteBranch     `json:"remote"`
	FetchError    string             `json:"fetch_error"`
}

// WorktreeCreateRequest is the request body for POST /api/herdr/worktrees/create.
type WorktreeCreateRequest struct {
	Workspace string         `json:"workspace,omitempty"`
	Folder    string         `json:"folder,omitempty"`
	Machine   string         `json:"machine,omitempty"`
	Source    WorktreeSource `json:"source"`
	Branch    string         `json:"branch,omitempty"`
	RemoteRef string         `json:"remote_ref,omitempty"`
	Path      string         `json:"path,omitempty"`
}

// WorktreeCreateResult is the response from POST /api/herdr/worktrees/create.
// Backend creates/validates the worktree and does not open a workspace:
// if Workspace != "", the client focuses it; otherwise the client opens one
// via Store.NewWorkspaceOn(ctx, res.Machine, label, res.Path, ...).
type WorktreeCreateResult struct {
	OK        bool   `json:"ok"`
	Path      string `json:"path"`
	Branch    string `json:"branch"`
	Workspace string `json:"workspace"`
	Existing  bool   `json:"existing"`
	Machine   string `json:"machine"`
}

// WorktreeRemoveInfo is the pre-check response from GET /api/herdr/worktrees/remove-info.
type WorktreeRemoveInfo struct {
	Repo               string   `json:"repo"`
	Main               string   `json:"main"`
	Top                string   `json:"top"`
	Linked             bool     `json:"linked"`
	Branch             string   `json:"branch"` // "" on detached HEAD
	Dirty              bool     `json:"dirty"`
	Locked             bool     `json:"locked"`
	LockReason         string   `json:"lock_reason"`
	UnpushedSubmodules []string `json:"unpushed_submodules"`
}

// RemoveWorktreeOptions configures extended removal behavior for
// POST /api/herdr/worktrees/remove (used only by the Repository-Worktree style).
type RemoveWorktreeOptions struct {
	DeleteBranch bool
	Force        bool
	ForceBranch  bool
	ArchiveAgy   bool
}

// RemoveWorktreeResult is the response from POST /api/herdr/worktrees/remove.
type RemoveWorktreeResult struct {
	OK              bool   `json:"ok"`
	Path            string `json:"path"`
	Branch          string `json:"branch"`
	Main            string `json:"main,omitempty"`
	Machine         string `json:"machine,omitempty"`
	WorktreeRemoved bool   `json:"worktree_removed"`
	BranchDeleted   bool   `json:"branch_deleted"`
}

// DeleteBranchRequest is the request body for POST /api/herdr/worktrees/delete-branch,
// used for the 2-step force-delete confirmation after branch_unmerged.
type DeleteBranchRequest struct {
	Main      string `json:"main,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Machine   string `json:"machine,omitempty"`
	Branch    string `json:"branch"`
	Force     bool   `json:"force,omitempty"`
}

func (s *Store) backendWithTimeout(timeout time.Duration) (*Backend, error) {
	if s == nil || s.Backend == nil {
		return nil, &AgentError{"Herdr backend is not available."}
	}
	if timeout <= 0 {
		return s.Backend, nil
	}
	b := *s.Backend
	b.HTTP = &http.Client{Timeout: timeout}
	if s.Backend.HTTP != nil {
		b.HTTP.Transport = s.Backend.HTTP.Transport
	}
	return &b, nil
}

func worktreeExtError(body any, status int) error {
	top := jobj(body)
	e := jobj(top["error"])
	msg := jstr(e, "message")
	if msg == "" {
		return &AgentError{fmt.Sprintf("The computer answered with HTTP %d.", status)}
	}
	act := &WorktreeActionError{
		Code:    jstr(e, "code"),
		Message: msg,
		Path:    jstr(top, "path"),
		Branch:  jstr(top, "branch"),
		Main:    jstr(top, "main"),
		Machine: jstr(top, "machine"),
	}
	act.WorktreeRemoved, _ = top["worktree_removed"].(bool)
	for _, x := range jsonArr(top["submodules"]) {
		if name, ok := x.(string); ok && name != "" {
			act.Submodules = append(act.Submodules, name)
		}
	}
	return act
}

// RepoGitStatuses fetches lightweight ref-only git metadata for workspaces
// from GET /api/herdr/worktrees/repo-status.
// Pass nil/empty workspaceIDs to query all workspaces in the current snapshot.
// Returns (nil, nil) on 404 from an older server.
func (s *Store) RepoGitStatuses(ctx context.Context, workspaceIDs []string, refresh bool) (map[string]RepoGitStatus, error) {
	b, err := s.backendWithTimeout(0)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if len(workspaceIDs) > 0 {
		q.Set("workspace", strings.Join(workspaceIDs, ","))
	}
	if refresh {
		q.Set("refresh", "1")
	}
	path := "/api/herdr/worktrees/repo-status"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	r, err := b.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if r.Status == http.StatusNotFound {
		return nil, nil
	}
	if !r.OK {
		return nil, worktreeExtError(r.JSON, r.Status)
	}
	var payload struct {
		Statuses map[string]RepoGitStatus `json:"statuses"`
	}
	if len(r.Raw) > 0 {
		if err := json.Unmarshal(r.Raw, &payload); err != nil {
			return nil, err
		}
	}
	out := make(map[string]RepoGitStatus, len(payload.Statuses))
	for id, st := range payload.Statuses {
		st.WorkspaceID = id
		st.GitRepo = true
		out[id] = st
	}
	return out, nil
}

// WorktreeSources loads existing checkouts, local branches, and remote branches
// for a repository from GET /api/herdr/worktrees/sources.
func (s *Store) WorktreeSources(ctx context.Context, req WorktreeSourcesRequest) (WorktreeSources, error) {
	timeout := time.Duration(0)
	if req.Fetch {
		timeout = 3 * time.Minute // backend allows up to 2m for git fetch
	}
	b, err := s.backendWithTimeout(timeout)
	if err != nil {
		return WorktreeSources{}, err
	}
	q := url.Values{}
	if req.Workspace != "" {
		q.Set("workspace", req.Workspace)
	}
	if req.Folder != "" {
		q.Set("folder", req.Folder)
	}
	if req.Machine != "" {
		q.Set("machine", req.Machine)
	}
	if req.Fetch {
		q.Set("fetch", "1")
	}
	path := "/api/herdr/worktrees/sources"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	r, err := b.Get(ctx, path)
	if err != nil {
		return WorktreeSources{}, err
	}
	if !r.OK {
		return WorktreeSources{}, worktreeExtError(r.JSON, r.Status)
	}
	var out WorktreeSources
	if len(r.Raw) > 0 {
		if err := json.Unmarshal(r.Raw, &out); err != nil {
			return WorktreeSources{}, err
		}
	}
	return out, nil
}

// CreateWorktree creates or resolves a worktree via POST /api/herdr/worktrees/create
// using one of the 4 sources (new, local, remote, open).
func (s *Store) CreateWorktree(ctx context.Context, req WorktreeCreateRequest) (WorktreeCreateResult, error) {
	b, err := s.backendWithTimeout(5 * time.Minute)
	if err != nil {
		return WorktreeCreateResult{}, err
	}
	r, err := b.Post(ctx, "/api/herdr/worktrees/create", req)
	if err != nil {
		return WorktreeCreateResult{}, err
	}
	if !r.OK {
		return WorktreeCreateResult{}, worktreeExtError(r.JSON, r.Status)
	}
	var out WorktreeCreateResult
	if len(r.Raw) > 0 {
		if err := json.Unmarshal(r.Raw, &out); err != nil {
			return WorktreeCreateResult{}, err
		}
	}
	return out, nil
}

// WorktreeRemoveInfo fetches pre-removal diagnostics (branch, dirty state,
// lock status, unpushed submodules) from GET /api/herdr/worktrees/remove-info.
func (s *Store) WorktreeRemoveInfo(ctx context.Context, workspaceID string) (WorktreeRemoveInfo, error) {
	b, err := s.backendWithTimeout(0)
	if err != nil {
		return WorktreeRemoveInfo{}, err
	}
	r, err := b.Get(ctx, "/api/herdr/worktrees/remove-info?workspace="+url.QueryEscape(workspaceID))
	if err != nil {
		return WorktreeRemoveInfo{}, err
	}
	if !r.OK {
		return WorktreeRemoveInfo{}, worktreeExtError(r.JSON, r.Status)
	}
	var out WorktreeRemoveInfo
	if len(r.Raw) > 0 {
		if err := json.Unmarshal(r.Raw, &out); err != nil {
			return WorktreeRemoveInfo{}, err
		}
	}
	return out, nil
}

// RemoveWorktreeExt removes a worktree with extended Repository-Worktree options
// (delete local branch, force removal, force branch delete, archive agy
// conversations) via POST /api/herdr/worktrees/remove.
//
// When git branch -d refuses an unmerged branch after the worktree was already
// removed, both a partially populated RemoveWorktreeResult (WorktreeRemoved:
// true, Branch, Main, Machine, Path) and a *WorktreeActionError with
// Code == "branch_unmerged" are returned so the caller can prompt for force
// deletion via DeleteWorktreeBranch.
func (s *Store) RemoveWorktreeExt(ctx context.Context, ws Workspace, opts RemoveWorktreeOptions) (RemoveWorktreeResult, error) {
	b, err := s.backendWithTimeout(3 * time.Minute)
	if err != nil {
		return RemoveWorktreeResult{}, err
	}
	payload := map[string]any{
		"workspace": ws.ID,
		"also":      ws.Also,
	}
	if opts.DeleteBranch {
		payload["delete_branch"] = true
	}
	if opts.Force {
		payload["force"] = true
	}
	if opts.ForceBranch {
		payload["force_branch"] = true
	}
	if opts.ArchiveAgy {
		payload["archive_agy"] = true
	}
	r, err := b.Post(ctx, "/api/herdr/worktrees/remove", payload)
	if err != nil {
		return RemoveWorktreeResult{}, err
	}
	if !r.OK {
		actErr := worktreeExtError(r.JSON, r.Status)
		var partial RemoveWorktreeResult
		if ae, ok := actErr.(*WorktreeActionError); ok {
			partial = RemoveWorktreeResult{
				Path:            ae.Path,
				Branch:          ae.Branch,
				Main:            ae.Main,
				Machine:         ae.Machine,
				WorktreeRemoved: ae.WorktreeRemoved,
			}
		}
		return partial, actErr
	}
	var out RemoveWorktreeResult
	if len(r.Raw) > 0 {
		if err := json.Unmarshal(r.Raw, &out); err != nil {
			return RemoveWorktreeResult{}, err
		}
	}
	return out, nil
}

// DeleteWorktreeBranch deletes a local branch on the repository's main checkout
// via POST /api/herdr/worktrees/delete-branch (used for the 2-step -d -> -D
// force-delete confirmation after RemoveWorktreeExt returns branch_unmerged).
func (s *Store) DeleteWorktreeBranch(ctx context.Context, req DeleteBranchRequest) error {
	b, err := s.backendWithTimeout(0)
	if err != nil {
		return err
	}
	r, err := b.Post(ctx, "/api/herdr/worktrees/delete-branch", req)
	if err != nil {
		return err
	}
	if !r.OK {
		return worktreeExtError(r.JSON, r.Status)
	}
	return nil
}
