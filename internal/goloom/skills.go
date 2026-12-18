package goloom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const maxSkillBytes = 12 << 10

// Operator-installed text only. Never discover skills relative to a user, home,
// chat workspace, Git checkout or tool invocation.
var skillID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

type skillInfo struct {
	Kind        string `json:"kind"`
	Requires    string `json:"requires,omitempty"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
}
type skillDocument struct {
	skillInfo
	Body string `json:"body"`
}

func (doc skillDocument) toolValue() map[string]string {
	return map[string]string{"name": doc.Name, "template": doc.Body}
}

func validSkillID(name string) bool { return skillID.MatchString(name) && name != "list" }

func readSkill(root *os.Root, name string) (skillDocument, error) {
	if !validSkillID(name) {
		return skillDocument{}, os.ErrNotExist
	}
	file := name + ".md"
	st, err := root.Lstat(file)
	if errors.Is(err, os.ErrNotExist) {
		// In directory format read only SKILL.md, never scripts or siblings.
		dir, e := root.Lstat(name)
		if e != nil || !dir.IsDir() {
			return skillDocument{}, os.ErrNotExist
		}
		file = name + "/SKILL.md"
		st, err = root.Lstat(file)
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxSkillBytes {
		return skillDocument{}, os.ErrNotExist
	}
	f, err := root.Open(file)
	if err != nil {
		return skillDocument{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(st, info) || !info.Mode().IsRegular() {
		return skillDocument{}, os.ErrNotExist
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSkillBytes+1))
	if err != nil || len(raw) > maxSkillBytes || !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return skillDocument{}, os.ErrInvalid
	}
	return parseSkill(name, string(raw))
}

func parseSkill(name, data string) (skillDocument, error) {
	body := strings.ReplaceAll(data, "\r\n", "\n")
	meta := struct {
		Title       string `yaml:"title"`
		Description string `yaml:"description"`
	}{}
	if strings.HasPrefix(body, "---\n") {
		header, rest, found := strings.Cut(body[4:], "\n---\n")
		if !found || len(header) > 2048 {
			return skillDocument{}, os.ErrInvalid
		}
		dec := yaml.NewDecoder(strings.NewReader(header))
		dec.KnownFields(true)
		if dec.Decode(&meta) != nil || dec.Decode(&struct{}{}) != io.EOF {
			return skillDocument{}, os.ErrInvalid
		}
		body = rest
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return skillDocument{}, os.ErrInvalid
	}
	title := strings.TrimSpace(meta.Title)
	if title == "" {
		first, _, _ := strings.Cut(body, "\n")
		title = name
		if heading, ok := strings.CutPrefix(first, "# "); ok && strings.TrimSpace(heading) != "" {
			title = strings.TrimSpace(heading)
		}
	}
	description := strings.TrimSpace(meta.Description)
	if utf8.RuneCountInString(title) > 120 || utf8.RuneCountInString(description) > 280 || strings.ContainsAny(title, "\r\n\t") {
		return skillDocument{}, os.ErrInvalid
	}
	info := skillInfo{Name: name, Title: title, Description: description, Kind: "guide"}
	if requirement, ok := actionRequirements[name]; ok {
		info.Kind, info.Requires = "action", requirement
	}
	doc := skillDocument{skillInfo: info, Body: body}
	if raw, _ := json.Marshal(doc.toolValue()); len(raw) > pulseToolBudget {
		return skillDocument{}, os.ErrInvalid
	}
	return doc, nil
}

// Keep even a misconfigured operator directory bounded. The same reader and
// validation supply the model and the UI; partial/invalid files are not advertised.
func (a *App) skillList() ([]skillInfo, error) {
	root, err := os.OpenRoot(a.cfg.skills)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(257)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > 256 {
		return nil, errors.New("skill directory is too large")
	}
	result := []skillInfo{}
	seen := map[string]bool{}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() {
			var ok bool
			name, ok = strings.CutSuffix(name, ".md")
			if !ok {
				continue
			}
		}
		if !validSkillID(name) || seen[name] {
			continue
		}
		seen[name] = true
		doc, e := readSkill(root, name)
		if e != nil {
			continue
		}
		result = append(result, doc.skillInfo)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func (a *App) skillDoc(name string) (skillDocument, error) {
	if !validSkillID(name) {
		return skillDocument{}, os.ErrNotExist
	}
	root, err := os.OpenRoot(a.cfg.skills)
	if err != nil {
		return skillDocument{}, err
	}
	defer root.Close()
	return readSkill(root, name)
}

func (a *App) skillsHTTP(w http.ResponseWriter, r *http.Request, _ user) {
	if name := r.PathValue("name"); name != "" {
		doc, err := a.skillDoc(name)
		if err != nil {
			fail(w, 404, "Skill not found")
			return
		}
		reply(w, 200, doc)
		return
	}
	items, err := a.skillList()
	if err != nil {
		fail(w, 503, "Skill catalog unavailable")
		return
	}
	reply(w, 200, items)
}

// Installed Markdown can describe an action, but it never supplies its handler,
// command, permissions, or arguments. Only compiled IDs can dispatch anything.
var actionRequirements = map[string]string{
	"workspace-inventory": "workspace", "git-review": "pulse_repo", "bash-check": "approved_sandbox",
}

const bashCheckScript = "set -euo pipefail\npwd\ngit --version\ngrep --version | sed -n '1p'\nsed --version | sed -n '1p'"

func skillSpec() toolSpec {
	s := spec("execute_skill", "Discover guides and runnable actions with name=list. A guide returns its text. A built-in action returns real scoped tool output; mode=read only shows documentation. workspace-inventory lists chat files, git-review inspects a pinned Pulse snapshot (optional path for diff), bash-check runs a fixed diagnostic under this chat’s sandbox approval policy. No arbitrary commands or permissions from Markdown.", "name")
	p := s.Function.Parameters["properties"].(map[string]any)
	p["mode"] = map[string]any{"type": "string", "enum": []string{"read", "run"}}
	p["path"] = map[string]any{"type": "string", "description": "Optional changed path for git-review only."}
	return s
}

func (a *App) invokeSkill(ctx context.Context, u user, chat, args string, pulse bool, stream *streamEvent) (string, []fileEntry) {
	var v struct {
		Name string `json:"name"`
		Mode string `json:"mode"`
		Path string `json:"path"`
	}
	if !decodeToolArgs(args, &v) || v.Name == "" || (v.Mode != "" && v.Mode != "run" && v.Mode != "read") || len(v.Path) > 1024 {
		return "Error: supply a skill name and optional mode read or run", nil
	}
	if v.Path != "" && (v.Name != "git-review" || v.Mode == "read") {
		return "Error: path applies only when running git-review", nil
	}
	if v.Name == "list" {
		if v.Mode == "run" {
			return "Error: list is a catalog, not an action", nil
		}
		items, err := a.skillList()
		if err != nil {
			return "Error: skill catalog unavailable", nil
		}
		names := make([]string, 0, len(items))
		actions := map[string]any{}
		for _, i := range items {
			names = append(names, i.Name)
			if i.Kind == "action" {
				available := i.Requires == "workspace" || (i.Requires == "pulse_repo" && pulse) || (i.Requires == "approved_sandbox" && a.sandbox != nil && u.sessionID != "" && a.checkSandbox(ctx).Ready)
				actions[i.Name] = map[string]any{"requires": i.Requires, "supported_in_chat": available}
			}
		}
		out := map[string]any{"skills": names}
		if len(actions) > 0 {
			out["actions"] = actions
		}
		return toolJSON(out), nil
	}
	doc, err := a.skillDoc(v.Name)
	if err != nil {
		return "Error: unknown or unavailable skill", nil
	}
	if v.Mode == "read" || doc.Kind == "guide" {
		if v.Mode == "run" {
			return "Error: this is a guide, not an action; use mode=read then the tools available in this chat", nil
		}
		return toolJSON(doc.toolValue()), nil
	}
	if !idValid(u.ID) || !idValid(chat) {
		return "Error: invalid workspace", nil
	}
	switch v.Name {
	case "workspace-inventory":
		unlock := a.lockWorkspace(chat)
		defer unlock()
		files, e := a.fileEntries(u.ID + "/" + chat)
		if e != nil {
			return "Error: workspace unavailable", nil
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
		var total int64
		for _, f := range files {
			total += f.Size
		}
		return toolJSON(map[string]any{"cwd": "/workspace", "files": files, "count": len(files), "total_bytes": total}), nil
	case "git-review":
		if !pulse {
			return "Error: git-review requires a Pulse chat with a pinned repository", nil
		}
		input := map[string]string{"action": "status"}
		if v.Path != "" {
			input = map[string]string{"action": "diff", "path": v.Path}
		}
		raw, _ := json.Marshal(input)
		return a.gitInspect(ctx, u, chat, string(raw)), nil
	case "bash-check":
		if a.sandbox == nil || u.sessionID == "" || stream == nil {
			return "Error: bash-check requires an enabled sandbox and an interactive approval in this chat; no code ran", nil
		}
		if status := a.checkSandbox(ctx); !status.Ready {
			return "Error: " + status.Detail, nil
		}
		raw, _ := json.Marshal(map[string]string{"source": bashCheckScript})
		var call toolCall
		call.Function.Name, call.Function.Args = "bash_exec", string(raw)
		return a.sandboxToolForSkill(ctx, *stream, u, chat, call, v.Name)
	}
	return "Error: unknown built-in action", nil
}
