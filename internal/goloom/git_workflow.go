package goloom

// All remote operations are typed calls to api.github.com. The worker cannot
// select a credential, URL or repository. A human grant is bound to the
// authenticated user's already-open public snapshot; descriptions are just data.
import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type gitHTTPError int

func (e gitHTTPError) Error() string { return fmt.Sprintf("GitHub returned HTTP %d", int(e)) }

type gitWorkflowErr struct {
	status  int
	Code    string `json:"code"`
	Message string `json:"error"`
}

func we(s int, c, m string) *gitWorkflowErr { return &gitWorkflowErr{s, c, m} }
func upstream(e error) *gitWorkflowErr      { return we(502, "GITHUB_ERROR", e.Error()) }

type workflowInput struct {
	Action  string `json:"action"`
	Branch  string `json:"branch,omitempty"`
	Head    string `json:"expected_head,omitempty"`
	Target  string `json:"target_head,omitempty"`
	Preview string `json:"preview_id,omitempty"`
	Message string `json:"message,omitempty"`
	Number  int    `json:"number,omitempty"`
	Page    int    `json:"page,omitempty"`
	Title   string `json:"title,omitempty"`
	Body    string `json:"body,omitempty"`
	Event   string `json:"event,omitempty"`
	Confirm bool   `json:"confirm,omitempty"`
}
type workflowGrant struct {
	Repo       string `json:"repo"`
	Mode       string `json:"mode"`
	Confirm    bool   `json:"confirm"`
	Ack        bool   `json:"ack_pending"`
	AutoIssues bool   `json:"auto_create_issues"`
}

func branchPrefix(chat string) string { return "goloom/" + chat[:min(len(chat), 8)] + "/" }
func ownedFeature(s gitState, b string) bool {
	return gitBranchValid(b) && b != s.WorkflowBase && strings.HasPrefix(b, branchPrefix(s.ChatID)) && slices.Contains(s.WorkflowBranches, b)
}
func (a *App) workflowRepo(repo string) bool { return len(a.cfg.gitRepos) == 0 || a.cfg.gitRepos[repo] }
func (a *App) allowGitCommit(s gitState) bool {
	if s.WorkflowMode == "" {
		return a.cfg.gitRepos[s.Repo]
	}
	return a.workflowRepo(s.Repo) && (s.WorkflowMode == "manual" || s.WorkflowMode == "auto") && ownedFeature(s, s.Branch)
}
func (a *App) workflowInfo(ctx context.Context, u user, s gitState) (map[string]any, *gitWorkflowErr) {
	var has bool
	if err := a.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM git_profiles WHERE user_id=$1 AND octet_length(secret)>0)`, u.ID).Scan(&has); err != nil {
		return nil, we(500, "STORAGE", "Could not read Git settings")
	}
	mode, base, feature := s.WorkflowMode, s.WorkflowBase, ""
	if mode == "" {
		mode = "off"
	}
	if base == "" {
		base = s.Branch
	}
	if ownedFeature(s, s.Branch) {
		feature = s.Branch
	}
	bs := s.WorkflowBranches
	if bs == nil {
		bs = []string{}
	}
	return map[string]any{"repo": s.Repo, "branch": s.Branch, "sha": s.Head, "base": base, "feature_branch": feature, "branch_prefix": branchPrefix(s.ChatID), "owned_branches": bs, "mode": mode, "enabled": mode != "off" && a.workflowRepo(s.Repo), "has_key": has, "pending": s.WorkflowPending, "auto_create_issues": s.AutoIssues && mode == "auto", "issue_draft": s.IssueDraft, "issue_draft_id": s.IssueDraft.digest()}, nil
}

func (a *App) gitWorkflowHTTP(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	unlock := a.lockWorkspace(chat)
	defer unlock()
	s, e := a.gitBase(ctx, u, chat)
	if e != nil {
		reply(w, 404, we(404, "NO_SNAPSHOT", "Open the repository and branch in this chat first"))
		return
	}
	var out any
	var problem *gitWorkflowErr
	switch r.Method {
	case "GET":
		out, problem = a.workflowInfo(ctx, u, s)
	case "PUT":
		var g workflowGrant
		if !decode(w, r, &g) {
			return
		}
		switch {
		case !g.Confirm || strings.ToLower(strings.TrimSpace(g.Repo)) != s.Repo || (g.Mode != "off" && g.Mode != "manual" && g.Mode != "auto"):
			problem = we(400, "INVALID_GRANT", "Confirm the exact repository and choose off, manual or auto")
		case g.Mode != "off" && !s.Isolated:
			problem = we(409, "NEW_SNAPSHOT_REQUIRED", "Open a new isolated source snapshot for GitHub workflow")
		case g.Mode != "off" && !a.workflowRepo(s.Repo):
			problem = we(403, "REPO_DISABLED", "This repository is excluded by the server's explicit publication list")
		case s.WorkflowPending != "" && g.Mode != "off" && !g.Ack:
			problem = we(409, "RECONCILE_FIRST", "Check the actual GitHub outcome and acknowledge it before resuming writes")
		default:
			if s.WorkflowBase == "" {
				s.WorkflowBase = s.Branch
			}
			oldPending := s.WorkflowPending
			if g.Ack {
				s.WorkflowPending = ""
			}
			s.AutoIssues = g.Mode == "auto" && g.AutoIssues
			if g.Mode == "off" {
				s.IssueDraft = nil
			}
			tag, err := a.db.Exec(ctx, `UPDATE git_workspaces SET workflow_auto_issues=$8, issue_draft=CASE WHEN $1='off' THEN NULL ELSE issue_draft END, workflow_mode=$1,workflow_base=$2,workflow_pending=$3 WHERE user_id=$4 AND chat_id=$5 AND repo=$6 AND workflow_pending=$7`, g.Mode, s.WorkflowBase, s.WorkflowPending, u.ID, chat, s.Repo, oldPending, s.AutoIssues)
			if err != nil || tag.RowsAffected() != 1 {
				problem = we(409, "STATE_CHANGED", "Workspace changed; reload settings")
				break
			}
			s.WorkflowMode = g.Mode
			out, problem = a.workflowInfo(ctx, u, s)
		}
	case "POST":
		var in workflowInput
		if !decode(w, r, &in) {
			return
		}
		if in.Action == "discard_issue_draft" {
			out, problem = a.discardIssueDraft(ctx, u, s, in)
		} else {
			out, problem = a.runGitWorkflow(ctx, u, s, in, true)
		}
	}
	if problem != nil {
		reply(w, problem.status, problem)
		return
	}
	reply(w, 200, out)
}
func oneLine(s string, maxlen int) bool {
	return strings.TrimSpace(s) != "" && len(s) <= maxlen && strings.IndexFunc(s, unicode.IsControl) == -1
}
func allowedBody(s string) bool {
	return len(s) <= 6000 && strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }) < 0
}
func workflowAction(s string) bool {
	switch s {
	case "issues", "issue_view", "create_issue", "workflow", "branches", "prs", "pr_view", "pr_files", "create_branch", "switch_branch", "push", "open_pr", "ready_pr", "review_pr", "merge_pr":
		return true
	}
	return false
}

type ghPull struct {
	Node         string `json:"node_id"`
	Number       int
	Title, State string
	Draft        bool
	Head, Base   struct {
		Ref, SHA string
		Repo     *struct {
			FullName string `json:"full_name"`
		}
	}
}
type shortPull struct {
	CanManage bool   `json:"can_manage"`
	Number    int    `json:"number"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Draft     bool   `json:"draft"`
	Head      string `json:"head"`
	Base      string `json:"base"`
	SHA       string `json:"sha"`
	URL       string `json:"url"`
}

func (p ghPull) summary(repo, base string) (shortPull, bool) {
	if p.Number <= 0 || p.Base.Repo == nil || !strings.EqualFold(p.Base.Repo.FullName, repo) || !gitBranchValid(p.Head.Ref) || !gitBranchValid(p.Base.Ref) || !gitSHA.MatchString(p.Head.SHA) {
		return shortPull{}, false
	}
	return shortPull{p.State == "open" && p.Base.Ref == base && p.Head.Repo != nil && strings.EqualFold(p.Head.Repo.FullName, repo), p.Number, gitSubject(p.Title), p.State, p.Draft, p.Head.Ref, p.Base.Ref, p.Head.SHA, fmt.Sprintf("https://github.com/%s/pull/%d", repo, p.Number)}, true
}
func (a *App) pull(ctx context.Context, s gitState, number int) (ghPull, shortPull, *gitWorkflowErr) {
	var p ghPull
	if number <= 0 {
		return p, shortPull{}, we(400, "INVALID_PR", "Supply a positive PR number")
	}
	if e := a.gitJSON(ctx, "", "GET", fmt.Sprintf("/repos/%s/pulls/%d", s.Repo, number), nil, &p); e != nil {
		return p, shortPull{}, upstream(e)
	}
	v, ok := p.summary(s.Repo, s.WorkflowBase)
	if !ok || v.Number != number {
		return p, shortPull{}, we(502, "INVALID_GITHUB_RESPONSE", "Unexpected pull request identity")
	}
	return p, v, nil
}

type workflowBranch struct {
	Name      string
	Protected *bool
	Commit    struct{ SHA string }
}

func (a *App) featureCheck(ctx context.Context, s gitState) *gitWorkflowErr {
	var repo struct {
		Default string `json:"default_branch"`
	}
	if e := a.gitJSON(ctx, "", "GET", "/repos/"+s.Repo, nil, &repo); e != nil {
		return upstream(e)
	}
	if repo.Default == "" || s.Branch == repo.Default || !ownedFeature(s, s.Branch) {
		return we(403, "FEATURE_ONLY", "Use an unprotected feature branch created by this chat")
	}
	var branch workflowBranch
	if e := a.gitJSON(ctx, "", "GET", "/repos/"+s.Repo+"/branches/"+url.PathEscape(s.Branch), nil, &branch); e != nil {
		return upstream(e)
	}
	if branch.Protected == nil || *branch.Protected || branch.Name != s.Branch {
		return we(403, "FEATURE_ONLY", "Protected or unexpected branch")
	}
	if branch.Commit.SHA != s.Head {
		return we(409, "STALE_HEAD", "Branch changed; reconcile the snapshot rather than overwriting it")
	}
	return nil
}

// Persist an in-flight marker before a write. If the connection or server dies
// after GitHub accepts it, do not repeat it, even across a process restart.
func (a *App) remoteWrite(ctx context.Context, u user, s gitState, action string, mutate func() (any, error)) (any, *gitWorkflowErr) {
	marker := action + ":" + id()
	tag, e := a.db.Exec(ctx, `UPDATE git_workspaces SET workflow_pending=$1 WHERE user_id=$2 AND chat_id=$3 AND repo=$4 AND branch=$5 AND head=$6 AND workflow_mode=$7 AND workflow_auto_issues=$8 AND workflow_pending=''`, marker, u.ID, s.ChatID, s.Repo, s.Branch, s.Head, s.WorkflowMode, s.AutoIssues)
	if e != nil || tag.RowsAffected() != 1 {
		return nil, we(409, "RECONCILE_FIRST", "Workspace changed or a previous GitHub write needs reconciliation")
	}
	result, e := mutate()
	clear := e == nil
	var h gitHTTPError
	if errors.As(e, &h) && int(h) >= 400 && int(h) < 500 && int(h) != 408 {
		clear = true
	}
	if clear {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		tag, err := a.db.Exec(c, `UPDATE git_workspaces SET workflow_pending='' WHERE user_id=$1 AND chat_id=$2 AND workflow_pending=$3`, u.ID, s.ChatID, marker)
		if err != nil || tag.RowsAffected() != 1 {
			return nil, we(409, "RECONCILE_FIRST", "Check GitHub before retrying; could not save the final operation status")
		}
		if e != nil {
			return nil, upstream(e)
		}
		return result, nil
	}
	return nil, we(409, "RECONCILE_FIRST", "GitHub write outcome needs reconciliation. Check branches, PRs, issues and commits before clearing the pending operation; do not retry automatically.")
}

func (a *App) runGitWorkflow(ctx context.Context, u user, s gitState, in workflowInput, human bool) (any, *gitWorkflowErr) {
	if !workflowAction(in.Action) {
		return nil, we(400, "INVALID_ACTION", "Unknown GitHub workflow action")
	}
	if in.Action == "workflow" {
		return a.workflowInfo(ctx, u, s)
	}
	if e := a.gitPublic(ctx, s.Repo); e != nil {
		return nil, upstream(e)
	}
	path := "/repos/" + s.Repo
	if in.Page == 0 {
		in.Page = 1
	}
	if in.Page < 1 || in.Page > 100 {
		return nil, we(400, "INVALID_PAGE", "Page must be 1..100")
	}
	query := "?per_page=25&page=" + strconv.Itoa(in.Page)
	switch in.Action {
	case "issues", "issue_view":
		return a.readIssues(ctx, s, in)
	case "branches":
		var rows []workflowBranch
		if e := a.gitJSON(ctx, "", "GET", path+"/branches"+query, nil, &rows); e != nil {
			return nil, upstream(e)
		}
		out := []map[string]any{}
		for _, r := range rows {
			if gitBranchValid(r.Name) && gitSHA.MatchString(r.Commit.SHA) {
				out = append(out, map[string]any{"name": r.Name, "sha": r.Commit.SHA, "protected": r.Protected})
			}
			if len(out) >= 25 {
				break
			}
		}
		return map[string]any{"branches": out, "page": in.Page}, nil
	case "prs":
		var rows []ghPull
		if e := a.gitJSON(ctx, "", "GET", path+"/pulls"+query+"&state=open", nil, &rows); e != nil {
			return nil, upstream(e)
		}
		out := []shortPull{}
		for _, r := range rows {
			if v, ok := r.summary(s.Repo, s.WorkflowBase); ok {
				out = append(out, v)
			}
			if len(out) >= 25 {
				break
			}
		}
		return map[string]any{"prs": out, "page": in.Page}, nil
	case "pr_files":
		_, before, err := a.pull(ctx, s, in.Number)
		if err != nil {
			return nil, err
		}
		if !gitSHA.MatchString(in.Head) || in.Head != before.SHA {
			return nil, we(409, "STALE_PR", "Read pr_view and supply its exact head SHA")
		}
		var rows []struct {
			Filename, Status, Patch string
			Additions, Deletions    int
		}
		if e := a.gitJSON(ctx, "", "GET", fmt.Sprintf("%s/pulls/%d/files?per_page=6&page=%d", path, in.Number, in.Page), nil, &rows); e != nil {
			return nil, upstream(e)
		}
		_, after, err := a.pull(ctx, s, in.Number)
		if err != nil {
			return nil, err
		}
		if after.SHA != before.SHA || after.Base != before.Base {
			return nil, we(409, "STALE_PR", "PR changed while reading files; reload details")
		}
		out := []map[string]any{}
		for _, r := range rows {
			if len(out) >= 6 {
				break
			}
			row := map[string]any{"path": gitSubject(r.Filename), "status": gitSubject(r.Status), "additions": r.Additions, "deletions": r.Deletions}
			// Path protection matches the source tools; do not dump secrets or binary data.
			if sourcePath(r.Filename) && r.Patch != "" {
				run := []rune(r.Patch)
				row["patch"] = string(run[:min(len(run), 480)])
				row["truncated"] = len(run) > 480
			}
			out = append(out, row)
		}
		return map[string]any{"files": out, "head": before.SHA, "page": in.Page}, nil
	case "pr_view":
		_, pr, err := a.pull(ctx, s, in.Number)
		if err != nil {
			return nil, err
		}
		return map[string]any{"pr": pr}, nil
	}
	if !s.Isolated || !a.workflowRepo(s.Repo) || (s.WorkflowMode != "manual" && s.WorkflowMode != "auto") {
		return nil, we(403, "GRANT_REQUIRED", "Enable GitHub workflow for this repository in the chat's GitHub panel")
	}
	if in.Action == "create_issue" {
		return a.createIssue(ctx, u, s, in, human)
	}
	if !human && (in.Confirm || s.WorkflowMode != "auto" || in.Action == "ready_pr" || in.Action == "review_pr" || in.Action == "merge_pr") || human && !in.Confirm {
		return nil, we(403, "HUMAN_CONFIRMATION_REQUIRED", "Have the user review and confirm this operation in the GitHub panel")
	}
	if s.WorkflowPending != "" {
		return nil, we(409, "RECONCILE_FIRST", "A previous write needs verification in GitHub; do not retry it")
	}
	if !gitSHA.MatchString(in.Head) {
		return nil, we(400, "EXPECTED_HEAD_REQUIRED", "Supply the exact reviewed head SHA")
	}
	if in.Action != "ready_pr" && in.Action != "review_pr" && in.Action != "merge_pr" && in.Head != s.Head {
		return nil, we(409, "STALE_HEAD", "Workspace changed; review its current head")
	}
	if in.Action == "switch_branch" {
		return a.switchGitBranch(ctx, u, s, in)
	}
	key, e := a.gitKey(ctx, u.ID)
	if e != nil || key == "" {
		return nil, we(403, "TOKEN_REQUIRED", "Save a GitHub access token with repository permissions in settings")
	}
	switch in.Action {
	case "create_branch":
		var origin struct{ Object struct{ SHA, Type string } }
		if e := a.gitJSON(ctx, "", "GET", path+"/git/ref/heads/"+s.Branch, nil, &origin); e != nil {
			return nil, upstream(e)
		}
		if origin.Object.Type != "commit" || origin.Object.SHA != s.Head {
			return nil, we(409, "STALE_HEAD", "Branch moved; refresh its snapshot before creating a new branch")
		}
		var repo struct {
			Default string `json:"default_branch"`
		}
		if e := a.gitJSON(ctx, "", "GET", path, nil, &repo); e != nil {
			return nil, upstream(e)
		}
		if repo.Default == "" || in.Branch == repo.Default {
			return nil, we(403, "FEATURE_ONLY", "Cannot create or adopt the repository default branch")
		}
		if len(s.WorkflowBranches) >= 32 || !gitBranchValid(in.Branch) || len(in.Branch) > 160 || in.Branch == s.WorkflowBase || !strings.HasPrefix(in.Branch, branchPrefix(s.ChatID)) || slices.Contains(s.WorkflowBranches, in.Branch) {
			return nil, we(400, "INVALID_BRANCH", "Use a new feature branch under "+branchPrefix(s.ChatID)+" (32 per chat)")
		}
		return a.remoteWrite(ctx, u, s, in.Action, func() (any, error) {
			var ref struct {
				Ref    string
				Object struct{ SHA, Type string }
			}
			full := "refs/heads/" + in.Branch
			if e := a.gitJSON(ctx, key, "POST", path+"/git/refs", map[string]string{"ref": full, "sha": s.Head}, &ref); e != nil {
				return nil, e
			}
			if ref.Ref != full || ref.Object.SHA != s.Head || ref.Object.Type != "commit" {
				return nil, errors.New("invalid branch creation result")
			}
			tag, e := a.db.Exec(ctx, `UPDATE git_workspaces SET branch=$1,workflow_branches=array_append(workflow_branches,$1) WHERE chat_id=$2 AND user_id=$3 AND head=$4 AND branch=$5`, in.Branch, s.ChatID, u.ID, s.Head, s.Branch)
			if e != nil || tag.RowsAffected() != 1 {
				return nil, errors.New("branch created; local state not saved")
			}
			return map[string]string{"branch": in.Branch, "sha": s.Head}, nil
		})
	case "push":
		if !oneLine(in.Message, 120) {
			return nil, we(400, "INVALID_MESSAGE", "Provide a one-line commit message of up to 120 bytes")
		}
		if p := a.featureCheck(ctx, s); p != nil {
			return nil, p
		}
		preview, e := a.previewGit(ctx, u.ID, s.ChatID, s)
		if e != nil {
			return nil, we(400, "PREVIEW_ERROR", e.Error())
		}
		if len(preview.Changes) == 0 {
			return nil, we(409, "NO_CHANGES", "No changed files to publish")
		}
		if !hmac.Equal([]byte(in.Preview), []byte(preview.PreviewID)) {
			return nil, we(409, "STALE_PREVIEW", "Read status and review the exact current diff before publishing")
		}
		for _, c := range preview.Changes {
			if _, e := a.gitChangeDiff(ctx, s, c); e != nil {
				return nil, we(422, "UNREVIEWABLE_CHANGE", e.Error())
			}
		}
		return a.remoteWrite(ctx, u, s, in.Action, func() (any, error) {
			head, e := a.commitGit(ctx, key, s, in.Message, preview.Changes)
			if e != nil {
				return nil, e
			}
			if e = a.saveCommitResult(ctx, u, s.ChatID, s, preview, head); e != nil {
				return nil, e
			}
			return map[string]string{"commit": head}, nil
		})
	case "open_pr":
		if !oneLine(in.Title, 240) || !allowedBody(in.Body) {
			return nil, we(400, "INVALID_PR", "Provide a one-line title and body up to 6000 bytes")
		}
		if p := a.featureCheck(ctx, s); p != nil {
			return nil, p
		}
		if !gitBranchValid(s.WorkflowBase) {
			return nil, we(400, "INVALID_BASE", "Original branch unavailable")
		}
		return a.remoteWrite(ctx, u, s, in.Action, func() (any, error) {
			var created ghPull
			e := a.gitJSON(ctx, key, "POST", path+"/pulls", map[string]any{"head": s.Branch, "base": s.WorkflowBase, "title": in.Title, "body": in.Body, "draft": true}, &created)
			if e != nil {
				return nil, e
			}
			v, ok := created.summary(s.Repo, s.WorkflowBase)
			if !ok || !v.Draft || v.Head != s.Branch || v.Base != s.WorkflowBase || v.SHA != s.Head || created.Head.Repo == nil || !strings.EqualFold(created.Head.Repo.FullName, s.Repo) {
				return nil, errors.New("unexpected draft PR result")
			}
			return map[string]any{"pr": v}, nil
		})
	case "ready_pr", "review_pr", "merge_pr":
		p, v, problem := a.pull(ctx, s, in.Number)
		if problem != nil {
			return nil, problem
		}
		if v.State != "open" || v.SHA != in.Head || v.Base != s.WorkflowBase {
			return nil, we(409, "STALE_PR", "PR changed, was closed, or targets another base; reopen its details")
		}
		if p.Head.Repo == nil || !strings.EqualFold(p.Head.Repo.FullName, s.Repo) {
			return nil, we(403, "FOREIGN_HEAD", "Use GitHub to act on a pull request from a fork")
		}
		if in.Action == "ready_pr" && (!v.Draft || p.Node == "" || len(p.Node) > 256) {
			return nil, we(409, "NOT_DRAFT", "Only an identified draft can be marked ready")
		}
		if in.Action == "merge_pr" && v.Draft {
			return nil, we(409, "PR_IS_DRAFT", "Mark the PR ready for review before merging")
		}
		if in.Action == "review_pr" && (!slices.Contains([]string{"COMMENT", "APPROVE", "REQUEST_CHANGES"}, in.Event) || !allowedBody(in.Body) || (in.Event != "APPROVE" && strings.TrimSpace(in.Body) == "")) {
			return nil, we(400, "INVALID_REVIEW", "Choose COMMENT, APPROVE or REQUEST_CHANGES and include the review text")
		}
		prPath := fmt.Sprintf("%s/pulls/%d", path, in.Number)
		return a.remoteWrite(ctx, u, s, in.Action, func() (any, error) {
			if in.Action == "ready_pr" {
				const query = `mutation GoLoomReady($id: ID!) { markPullRequestReadyForReview(input:{pullRequestId:$id}) { pullRequest { id isDraft headRefOid baseRefName } } }`
				var decision struct {
					Errors []json.RawMessage
					Data   struct {
						MarkPullRequestReadyForReview struct {
							PullRequest struct {
								ID, HeadRefOid, BaseRefName string
								IsDraft                     bool
							}
						}
					}
				}
				if e := a.gitJSON(ctx, key, "POST", "/graphql", map[string]any{"query": query, "variables": map[string]string{"id": p.Node}}, &decision); e != nil {
					return nil, e
				}
				updated := decision.Data.MarkPullRequestReadyForReview.PullRequest
				if len(decision.Errors) > 0 || updated.ID != p.Node || updated.HeadRefOid != v.SHA || updated.BaseRefName != v.Base || updated.IsDraft {
					return nil, errors.New("readiness not confirmed")
				}
				v.Draft = false
				return map[string]any{"pr": v}, nil
			}
			if in.Action == "review_pr" {
				var posted struct {
					ID     int64
					Commit string `json:"commit_id"`
				}
				if e := a.gitJSON(ctx, key, "POST", prPath+"/reviews", map[string]string{"commit_id": in.Head, "event": in.Event, "body": in.Body}, &posted); e != nil {
					return nil, e
				}
				if posted.ID <= 0 || posted.Commit != in.Head {
					return nil, errors.New("unexpected review result")
				}
				return map[string]int64{"review_id": posted.ID}, nil
			}
			var merged struct {
				Merged bool
				SHA    string
			}
			if e := a.gitJSON(ctx, key, "PUT", prPath+"/merge", map[string]string{"sha": in.Head, "merge_method": "merge"}, &merged); e != nil {
				return nil, e
			}
			if !merged.Merged || !gitSHA.MatchString(merged.SHA) {
				return nil, errors.New("merge not confirmed")
			}
			return map[string]any{"merged": true, "sha": merged.SHA}, nil
		})
	}
	return nil, we(400, "INVALID_ACTION", "Unknown action")
}

func (a *App) switchGitBranch(ctx context.Context, u user, s gitState, in workflowInput) (any, *gitWorkflowErr) {
	if !gitBranchValid(in.Branch) || (in.Branch != s.WorkflowBase && !ownedFeature(s, in.Branch)) {
		return nil, we(403, "UNKNOWN_BRANCH", "Choose the original base or a feature branch created by this chat")
	}
	p, e := a.previewGit(ctx, u.ID, s.ChatID, s)
	if e != nil || len(p.Changes) != 0 {
		return nil, we(409, "DIRTY_WORKSPACE", "Commit changes before switching branches")
	}
	head, entries, e := a.fetchGitSnapshot(ctx, s.Repo, in.Branch)
	if e != nil {
		return nil, upstream(e)
	}
	if !gitSHA.MatchString(in.Target) || in.Target != head {
		return nil, we(409, "STALE_TARGET", "Choose the current target SHA from the branch list")
	}
	manifest := map[string]string{}
	for _, f := range entries {
		if sourcePath(f.Path) && !strings.Contains(f.Path, "/") {
			manifest[f.Path] = ""
			if sourceBlob(f) && codingPath(f.Path) {
				manifest[f.Path] = f.SHA
			}
		}
	}
	raw, _ := json.Marshal(manifest)
	tx, e := a.db.Begin(ctx)
	if e != nil {
		return nil, we(500, "STORAGE", "Could not synchronize branch")
	}
	defer tx.Rollback(ctx)
	tag, e := tx.Exec(ctx, `UPDATE git_workspaces SET branch=$1,head=$2,manifest=$3 WHERE user_id=$4 AND chat_id=$5 AND branch=$6 AND head=$7 AND workflow_mode=$8 AND workflow_pending=''`, in.Branch, head, raw, u.ID, s.ChatID, s.Branch, s.Head, s.WorkflowMode)
	if e != nil || tag.RowsAffected() != 1 {
		return nil, we(409, "STATE_CHANGED", "Workspace changed; check status")
	}
	if _, e = tx.Exec(ctx, `DELETE FROM git_source_edits WHERE chat_id=$1`, s.ChatID); e != nil || tx.Commit(ctx) != nil {
		return nil, we(500, "STORAGE", "Could not save clean branch switch")
	}
	return map[string]string{"branch": in.Branch, "sha": head}, nil
}
