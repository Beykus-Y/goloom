package goloom

// The remote is always GitHub's fixed API. This worker surface is read-only;
// neither commit author identities nor a user's GitHub credential are needed.
import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
)

func gitInspectSpec() toolSpec {
	s := spec("github_sync", "Inspect the chat's pinned public Git snapshot: status (working changes), diff (one changed path), log (latest 10 reachable commits), show (commit metadata at HEAD or SHA from log), ci_status (checks at HEAD). Read only; publication is a separate manual action.", "action")
	p := s.Function.Parameters["properties"].(map[string]any)
	p["action"] = map[string]any{"type": "string", "enum": []string{"status", "diff", "log", "show", "ci_status"}}
	p["path"] = map[string]any{"type": "string"}
	p["sha"] = map[string]any{"type": "string"}
	return s
}

type inspectCommit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
	Date    string `json:"date,omitempty"`
}

func gitSubject(message string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	rr := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, line))
	if len(rr) > 160 {
		return string(rr[:159]) + "…"
	}
	return string(rr)
}
func (a *App) historyAt(ctx context.Context, s gitState) ([]inspectCommit, error) {
	var data []struct {
		SHA    string
		Commit struct {
			Message string
			Author  struct{ Date string }
		}
	}
	if err := a.gitJSON(ctx, "", http.MethodGet, "/repos/"+s.Repo+"/commits?sha="+s.Head+"&per_page=10", nil, &data); err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > 10 || data[0].SHA != s.Head {
		return nil, fmt.Errorf("invalid history at pinned commit")
	}
	out := make([]inspectCommit, 0, len(data))
	for _, v := range data {
		if !gitSHA.MatchString(v.SHA) {
			return nil, fmt.Errorf("invalid commit ID")
		}
		date := ""
		if tm, err := time.Parse(time.RFC3339, v.Commit.Author.Date); err == nil {
			date = tm.UTC().Format(time.RFC3339)
		}
		out = append(out, inspectCommit{v.SHA, gitSubject(v.Commit.Message), date})
	}
	return out, nil
}
func (a *App) gitInspect(ctx context.Context, u user, chat, raw string) string {
	var in struct{ Action, Path, SHA string }
	if !decodeToolArgs(raw, &in) {
		return "Error: invalid GitHub action"
	}
	if in.Action == "push" || in.Action == "open_pr" {
		return "Error: GitHub publication requires the user's separate review; use the workspace panel"
	}
	switch in.Action {
	case "status", "diff", "log", "show", "ci_status":
	default:
		return "Error: unknown GitHub action"
	}
	if in.Action == "diff" {
		in.Path, _ = splitRepoToolPath(in.Path)
		if (!fileName(in.Path) && !sourcePath(in.Path)) || !sourceVisible(in.Path) {
			return "Error: diff requires a valid changed path"
		}
	} else if in.Path != "" {
		return "Error: path applies only to diff"
	}
	if in.SHA != "" && (in.Action != "show" || !gitSHA.MatchString(in.SHA)) {
		return "Error: show accepts a SHA from the pinned history"
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if in.Action == "status" || in.Action == "diff" {
		unlock := a.lockWorkspace(chat)
		defer unlock()
	}
	s, err := a.gitBase(ctx, u, chat)
	if err != nil {
		return "Error: no authorized workspace snapshot"
	}
	if in.Action == "status" || in.Action == "diff" {
		p, e := a.previewGit(ctx, u.ID, chat, s)
		if e != nil {
			return "Error: " + e.Error()
		}
		if in.Action == "status" {
			return toolJSON(map[string]any{"repo": p.Repo, "ref": p.Branch, "sha": p.ExpectedHead, "can_write": p.CanWrite, "changes": p.Changes})
		}
		for _, ch := range p.Changes {
			if ch.Name != in.Path {
				continue
			}
			d, e := a.gitChangeDiff(ctx, s, ch)
			if e != nil {
				return "Error: " + e.Error()
			}
			return toolJSON(map[string]string{"path": ch.Name, "diff": d})
		}
		return "Error: no local diff for that path"
	}
	if e := a.gitPublic(ctx, s.Repo); e != nil {
		return "Error: " + e.Error()
	}
	if in.Action == "log" {
		v, e := a.historyAt(ctx, s)
		if e != nil {
			return "Error: " + e.Error()
		}
		return toolJSON(v)
	}
	if in.Action == "show" {
		sha := s.Head
		if in.SHA != "" && in.SHA != s.Head {
			history, e := a.historyAt(ctx, s)
			if e != nil {
				return "Error: " + e.Error()
			}
			found := false
			for _, v := range history {
				if v.SHA == in.SHA {
					found = true
					break
				}
			}
			if !found {
				return "Error: choose a commit returned by log in this workspace"
			}
			sha = in.SHA
		}
		var c struct {
			SHA, Message string
			Tree         struct{ SHA string }
			Parents      []struct{ SHA string }
		}
		if e := a.gitJSON(ctx, "", http.MethodGet, "/repos/"+s.Repo+"/git/commits/"+sha, nil, &c); e != nil {
			return "Error: " + e.Error()
		}
		if c.SHA != sha || !gitSHA.MatchString(c.Tree.SHA) || len(c.Parents) > 16 {
			return "Error: invalid Git commit response"
		}
		parents := []string{}
		for _, p := range c.Parents {
			if !gitSHA.MatchString(p.SHA) {
				return "Error: invalid parent ID"
			}
			parents = append(parents, p.SHA)
		}
		return toolJSON(map[string]any{"sha": sha, "subject": gitSubject(c.Message), "tree": c.Tree.SHA, "parents": parents})
	}
	var data struct {
		Total int `json:"total_count"`
		Runs  []struct {
			Name, Status, Conclusion string
			URL                      string `json:"html_url"`
		} `json:"workflow_runs"`
	}
	endpoint := "/repos/" + s.Repo + "/actions/runs?head_sha=" + s.Head + "&per_page=10"
	if e := a.gitJSON(ctx, "", http.MethodGet, endpoint, nil, &data); e != nil {
		return "Error: GitHub CI status unavailable: " + e.Error()
	}
	return toolJSON(data)
}
