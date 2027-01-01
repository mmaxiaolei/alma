package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newTestStore(t *testing.T, handler http.HandlerFunc) *Store {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewStore(&Backend{
		HostID: LocalHostID,
		Base:   srv.URL,
		HTTP:   srv.Client(),
	})
}

func TestStoreRepoGitStatuses(t *testing.T) {
	var gotPath, gotWorkspace, gotRefresh string
	st := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotWorkspace = r.URL.Query().Get("workspace")
		gotRefresh = r.URL.Query().Get("refresh")
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{
			"statuses": {
				"w1": {
					"repo_name": "alma",
					"main_path": "/Users/me/alma",
					"top_path": "/Users/me/.herdr/worktrees/alma/feat-foo",
					"linked": true,
					"git_branch": "feat/foo",
					"git_ahead": 2,
					"git_behind": 1
				},
				"w2": {
					"repo_name": "alma",
					"main_path": "/Users/me/alma",
					"top_path": "/Users/me/alma",
					"linked": false,
					"git_branch": "",
					"git_ahead": 0,
					"git_behind": 0
				}
			}
		}`))
	})

	got, err := st.RepoGitStatuses(context.Background(), []string{"w1", "w2"}, true)
	if err != nil {
		t.Fatalf("RepoGitStatuses error: %v", err)
	}
	if gotPath != "/api/herdr/worktrees/repo-status" || gotWorkspace != "w1,w2" || gotRefresh != "1" {
		t.Errorf("request = %s?workspace=%s&refresh=%s", gotPath, gotWorkspace, gotRefresh)
	}
	w1 := got["w1"]
	if !w1.GitRepo || !w1.Linked || w1.WorkspaceID != "w1" || w1.RepoName != "alma" || w1.MainPath != "/Users/me/alma" || w1.TopPath != "/Users/me/.herdr/worktrees/alma/feat-foo" || w1.Branch != "feat/foo" || w1.Ahead != 2 || w1.Behind != 1 {
		t.Errorf("w1 = %+v", w1)
	}
	w2 := got["w2"]
	if !w2.GitRepo || w2.Linked || w2.Branch != "" || w2.DisplayBranch() != "(detached)" {
		t.Errorf("w2 = %+v, DisplayBranch=%q", w2, w2.DisplayBranch())
	}
}

func TestStoreRepoGitStatuses404Fallback(t *testing.T) {
	st := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	got, err := st.RepoGitStatuses(context.Background(), nil, false)
	if err != nil || got != nil {
		t.Fatalf("404 fallback = (%v, %v), want (nil, nil)", got, err)
	}
}

func TestStoreWorktreeSources(t *testing.T) {
	var gotQuery string
	st := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/herdr/worktrees/sources" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		gotQuery = r.URL.RawQuery
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{
			"repo": "alma",
			"main": "/Users/me/alma",
			"top": "/Users/me/.herdr/worktrees/alma/feat-foo",
			"linked": true,
			"worktrees_root": "/Users/me/.herdr/worktrees",
			"worktrees": [
				{"path": "/Users/me/alma", "branch": "main", "main": true, "here": false, "workspace": "w1", "at": 1735600000}
			],
			"local": [
				{"name": "feat/foo", "at": 1735600000, "checked_out_path": "/Users/me/.herdr/worktrees/alma/feat-foo", "workspace": "w2"}
			],
			"remote": [
				{"full": "origin/feat/bar", "remote": "origin", "short": "feat/bar", "at": 1735600000, "local_exists": false, "checked_out_path": "", "workspace": ""}
			],
			"fetch_error": "offline"
		}`))
	})

	res, err := st.WorktreeSources(context.Background(), WorktreeSourcesRequest{
		Workspace: "w2",
		Fetch:     true,
	})
	if err != nil {
		t.Fatalf("WorktreeSources error: %v", err)
	}
	if gotQuery != "fetch=1&workspace=w2" {
		t.Errorf("query = %q", gotQuery)
	}
	if res.Repo != "alma" || res.Main != "/Users/me/alma" || !res.Linked || res.WorktreesRoot != "/Users/me/.herdr/worktrees" || res.FetchError != "offline" {
		t.Errorf("sources header = %+v", res)
	}
	if len(res.Worktrees) != 1 || !res.Worktrees[0].Main || res.Worktrees[0].Folder() != "alma" {
		t.Errorf("worktrees = %+v", res.Worktrees)
	}
	if len(res.Local) != 1 || res.Local[0].Name != "feat/foo" || res.Local[0].Workspace != "w2" {
		t.Errorf("local = %+v", res.Local)
	}
	if len(res.Remote) != 1 || res.Remote[0].Full != "origin/feat/bar" || res.Remote[0].Short != "feat/bar" {
		t.Errorf("remote = %+v", res.Remote)
	}
}

func TestStoreCreateWorktree(t *testing.T) {
	var gotBody WorktreeCreateRequest
	st := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/herdr/worktrees/create" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"ok": true, "path": "/Users/me/.herdr/worktrees/alma/feat-bar", "branch": "feat/bar", "workspace": "", "existing": false, "machine": "box"}`))
	})

	res, err := st.CreateWorktree(context.Background(), WorktreeCreateRequest{
		Workspace: "w1",
		Source:    WorktreeSourceRemote,
		RemoteRef: "origin/feat/bar",
	})
	if err != nil {
		t.Fatalf("CreateWorktree error: %v", err)
	}
	if gotBody.Source != WorktreeSourceRemote || gotBody.RemoteRef != "origin/feat/bar" || gotBody.Workspace != "w1" {
		t.Errorf("sent body = %+v", gotBody)
	}
	if !res.OK || res.Path != "/Users/me/.herdr/worktrees/alma/feat-bar" || res.Branch != "feat/bar" || res.Existing || res.Machine != "box" {
		t.Errorf("res = %+v", res)
	}
}

func TestStoreCreateWorktreeBranchExistsError(t *testing.T) {
	st := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error": {"code": "branch_exists", "message": "Branch feat/x already exists."}}`))
	})

	_, err := st.CreateWorktree(context.Background(), WorktreeCreateRequest{
		Workspace: "w1",
		Source:    WorktreeSourceNew,
		Branch:    "feat/x",
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var actErr *WorktreeActionError
	if !errors.As(err, &actErr) || actErr.Code != "branch_exists" {
		t.Fatalf("got err = %T (%v), want *WorktreeActionError branch_exists", err, err)
	}
	var refErr *WorktreeRefused
	if !errors.As(err, &refErr) || refErr.Code != "branch_exists" {
		t.Fatalf("expected unwrap to *WorktreeRefused, got %v", refErr)
	}
}

func TestStoreWorktreeRemoveInfo(t *testing.T) {
	st := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/herdr/worktrees/remove-info" || r.URL.Query().Get("workspace") != "w2" {
			t.Errorf("unexpected request %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{
			"repo": "alma",
			"main": "/Users/me/alma",
			"top": "/Users/me/.herdr/worktrees/alma/feat-foo",
			"linked": true,
			"branch": "feat/foo",
			"dirty": true,
			"locked": false,
			"lock_reason": "",
			"unpushed_submodules": ["vendor/sub"]
		}`))
	})

	info, err := st.WorktreeRemoveInfo(context.Background(), "w2")
	if err != nil {
		t.Fatalf("WorktreeRemoveInfo error: %v", err)
	}
	if info.Repo != "alma" || !info.Linked || info.Branch != "feat/foo" || !info.Dirty || len(info.UnpushedSubmodules) != 1 || info.UnpushedSubmodules[0] != "vendor/sub" {
		t.Errorf("info = %+v", info)
	}
}

func TestStoreRemoveWorktreeExtBranchUnmergedAndDeleteBranch(t *testing.T) {
	var removePayload map[string]any
	var deletePayload DeleteBranchRequest
	st := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch r.URL.Path {
		case "/api/herdr/worktrees/remove":
			if err := json.NewDecoder(r.Body).Decode(&removePayload); err != nil {
				t.Fatalf("decode remove: %v", err)
			}
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{
				"error": {"code": "branch_unmerged", "message": "error: The branch 'feat/foo' is not fully merged."},
				"worktree_removed": true,
				"path": "/Users/me/.herdr/worktrees/alma/feat-foo",
				"branch": "feat/foo",
				"main": "/Users/me/alma",
				"machine": "box"
			}`))
		case "/api/herdr/worktrees/delete-branch":
			if err := json.NewDecoder(r.Body).Decode(&deletePayload); err != nil {
				t.Fatalf("decode delete-branch: %v", err)
			}
			_, _ = w.Write([]byte(`{"ok": true, "branch": "feat/foo"}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	})

	partial, err := st.RemoveWorktreeExt(context.Background(), Workspace{ID: "w2", Also: []string{"w2b"}}, RemoveWorktreeOptions{
		DeleteBranch: true,
		Force:        true,
		ArchiveAgy:   true,
	})
	if err == nil {
		t.Fatal("expected branch_unmerged error")
	}
	if removePayload["workspace"] != "w2" || removePayload["delete_branch"] != true || removePayload["force"] != true || removePayload["archive_agy"] != true {
		t.Errorf("removePayload = %+v", removePayload)
	}
	var actErr *WorktreeActionError
	if !errors.As(err, &actErr) || actErr.Code != "branch_unmerged" || !actErr.WorktreeRemoved || actErr.Main != "/Users/me/alma" || actErr.Branch != "feat/foo" || actErr.Machine != "box" {
		t.Fatalf("actErr = %+v", actErr)
	}
	if !partial.WorktreeRemoved || partial.Main != "/Users/me/alma" || partial.Branch != "feat/foo" || partial.Machine != "box" {
		t.Errorf("partial = %+v", partial)
	}

	// Step 2: force-delete branch on main checkout.
	err = st.DeleteWorktreeBranch(context.Background(), DeleteBranchRequest{
		Main:    actErr.Main,
		Machine: actErr.Machine,
		Branch:  actErr.Branch,
		Force:   true,
	})
	if err != nil {
		t.Fatalf("DeleteWorktreeBranch error: %v", err)
	}
	if deletePayload.Main != "/Users/me/alma" || deletePayload.Machine != "box" || deletePayload.Branch != "feat/foo" || !deletePayload.Force {
		t.Errorf("deletePayload = %+v", deletePayload)
	}
}

func TestStoreRemoveWorktreeExtSubmoduleUnpushed(t *testing.T) {
	st := newTestStore(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{
			"error": {"code": "submodule_unpushed", "message": "Submodule has unpushed commits."},
			"submodules": ["sub/a", "sub/b"]
		}`))
	})

	_, err := st.RemoveWorktreeExt(context.Background(), Workspace{ID: "w2"}, RemoveWorktreeOptions{DeleteBranch: true})
	var actErr *WorktreeActionError
	if !errors.As(err, &actErr) || actErr.Code != "submodule_unpushed" || len(actErr.Submodules) != 2 || actErr.Submodules[0] != "sub/a" {
		t.Fatalf("actErr = %+v", actErr)
	}
}
