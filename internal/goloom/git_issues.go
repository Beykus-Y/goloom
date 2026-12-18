package goloom

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

type issueDraft struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

func (d *issueDraft) digest() string {
	if d == nil {
		return ""
	}
	b, _ := json.Marshal(d)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}
func (a *App) discardIssueDraft(ctx context.Context, u user, s gitState, in workflowInput) (any, *gitWorkflowErr) {
	if !in.Confirm || s.IssueDraft == nil || in.Preview != s.IssueDraft.digest() {
		return nil, we(409, "STALE_DRAFT", "Reopen the issue draft before discarding it")
	}
	raw, _ := json.Marshal(s.IssueDraft)
	tag, e := a.db.Exec(ctx, `UPDATE git_workspaces SET issue_draft=NULL WHERE user_id=$1 AND chat_id=$2 AND repo=$3 AND issue_draft=$4`, u.ID, s.ChatID, s.Repo, raw)
	if e != nil || tag.RowsAffected() != 1 {
		return nil, we(409, "STALE_DRAFT", "Issue draft changed; refresh it")
	}
	return map[string]bool{"discarded": true}, nil
}

type ghIssue struct {
	Number             int
	Title, Body, State string
	RepoURL            string           `json:"repository_url"`
	Pull               *json.RawMessage `json:"pull_request"`
}
type issueResult struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Body      string `json:"body,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	State     string `json:"state"`
	URL       string `json:"url"`
}

func (g ghIssue) result(repo string, detail bool) (issueResult, bool) {
	if g.Number <= 0 || g.Pull != nil || !strings.EqualFold(g.RepoURL, gitHost+"/repos/"+repo) || (g.State != "open" && g.State != "closed") {
		return issueResult{}, false
	}
	v := issueResult{Number: g.Number, Title: gitSubject(g.Title), State: g.State, URL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, g.Number)}
	if detail {
		r := []rune(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) && r != '\n' && r != '\t' {
				return -1
			}
			return r
		}, g.Body))
		const maxBody = 3000
		v.Truncated = len(r) > maxBody
		v.Body = string(r[:min(len(r), maxBody)])
	}
	return v, true
}
func (a *App) readIssues(ctx context.Context, s gitState, in workflowInput) (any, *gitWorkflowErr) {
	path := "/repos/" + s.Repo + "/issues"
	if in.Action == "issue_view" {
		if in.Number < 1 {
			return nil, we(400, "INVALID_ISSUE", "Supply a positive issue number")
		}
		var row ghIssue
		if e := a.gitJSON(ctx, "", "GET", path+"/"+strconv.Itoa(in.Number), nil, &row); e != nil {
			return nil, upstream(e)
		}
		if row.Pull != nil {
			return nil, we(422, "IS_PULL_REQUEST", "This number is a pull request; use pr_view")
		}
		v, ok := row.result(s.Repo, true)
		if !ok || v.Number != in.Number {
			return nil, we(502, "INVALID_GITHUB_RESPONSE", "Unexpected issue identity")
		}
		return map[string]any{"issue": v}, nil
	}
	var rows []ghIssue
	if e := a.gitJSON(ctx, "", "GET", fmt.Sprintf("%s?state=open&per_page=25&page=%d", path, in.Page), nil, &rows); e != nil {
		return nil, upstream(e)
	}
	out := []issueResult{}
	for _, r := range rows[:min(len(rows), 25)] {
		if v, ok := r.result(s.Repo, false); ok {
			out = append(out, v)
		}
	}
	return map[string]any{"issues": out, "page": in.Page, "may_have_more": len(rows) >= 25 && in.Page < 100}, nil
}
func (a *App) createIssue(ctx context.Context, u user, s gitState, in workflowInput, human bool) (any, *gitWorkflowErr) {
	if !gitSHA.MatchString(in.Head) || in.Head != s.Head {
		return nil, we(409, "STALE_HEAD", "Use the exact SHA from workflow for the bound repository")
	}
	if s.WorkflowPending != "" {
		return nil, we(409, "RECONCILE_FIRST", "Check the previous write on GitHub before retrying")
	}
	if !oneLine(in.Title, 240) || !allowedBody(in.Body) {
		return nil, we(400, "INVALID_ISSUE", "Supply a one-line title (up to 240 bytes) and body up to 6000 bytes")
	}
	if (human && !in.Confirm) || (!human && in.Confirm) {
		return nil, we(403, "HUMAN_CONFIRMATION_REQUIRED", "Confirm in the chat's GitHub panel")
	}
	if human && in.Preview != s.IssueDraft.digest() {
		return nil, we(409, "STALE_DRAFT", "Issue draft changed; review its current contents")
	}
	draft := issueDraft{strings.TrimSpace(in.Title), in.Body}
	if !human && (s.WorkflowMode != "auto" || !s.AutoIssues) {
		// Stage locally; never send the draft or a credential to GitHub.
		raw, e := json.Marshal(draft)
		if e != nil {
			return nil, we(500, "STORAGE", "Could not prepare issue draft")
		}
		tag, e := a.db.Exec(ctx, `UPDATE git_workspaces SET issue_draft=$1 WHERE user_id=$2 AND chat_id=$3 AND repo=$4 AND head=$5 AND workflow_mode=$6 AND workflow_auto_issues=$7 AND workflow_pending='' AND (issue_draft IS NULL OR issue_draft=$1)`, raw, u.ID, s.ChatID, s.Repo, s.Head, s.WorkflowMode, s.AutoIssues)
		if e != nil || tag.RowsAffected() != 1 {
			return nil, we(409, "DRAFT_PENDING", "Review or discard the current draft in the GitHub panel before submitting another")
		}
		return map[string]any{"needs_confirmation": true, "published": false, "message": "Issue draft saved, not published. Review it in this chat's GitHub panel."}, nil
	}
	// Switching grants must not silently publish an already staged draft twice.
	if !human && s.IssueDraft != nil {
		return nil, we(409, "DRAFT_PENDING", "Review or discard the saved draft in the GitHub panel before publishing another issue")
	}
	key, e := a.gitKey(ctx, u.ID)
	if e != nil || key == "" {
		return nil, we(403, "TOKEN_REQUIRED", "Save a GitHub access token with Issues: write for this repository")
	}
	return a.remoteWrite(ctx, u, s, "create_issue", func() (any, error) {
		var result ghIssue
		if e := a.gitJSON(ctx, key, "POST", "/repos/"+s.Repo+"/issues", draft, &result); e != nil {
			return nil, e
		}
		v, ok := result.result(s.Repo, false)
		if !ok || v.State != "open" {
			return nil, errors.New("unexpected created issue identity")
		}
		// Do not discard another user's edit/draft after a successful creation.
		if human && s.IssueDraft != nil {
			old, _ := json.Marshal(s.IssueDraft)
			if _, e := a.db.Exec(ctx, `UPDATE git_workspaces SET issue_draft=NULL WHERE user_id=$1 AND chat_id=$2 AND issue_draft=$3`, u.ID, s.ChatID, old); e != nil {
				return nil, errors.New("created issue; check GitHub before retry")
			}
		}
		return map[string]any{"issue": v, "published": true}, nil
	})
}
