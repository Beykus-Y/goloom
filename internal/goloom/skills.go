package goloom

import (
	"bytes"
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
	doc := skillDocument{skillInfo: skillInfo{name, title, description}, Body: body}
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

func skillSpec() toolSpec {
	return spec("execute_skill", "Read an operator-installed text guide (not executable). Use name=list to discover IDs; then use an ID, e.g. git-workflow or workspace-tools. Skills do not grant tools, permissions or approval.", "name")
}
func (a *App) executeSkill(args string) string {
	var v struct {
		Name string `json:"name"`
	}
	if !decodeToolArgs(args, &v) || v.Name == "" {
		return "Error: supply a skill name, or list"
	}
	if v.Name == "list" {
		items, err := a.skillList()
		if err != nil {
			return "Error: skill catalog unavailable"
		}
		names := make([]string, 0, len(items))
		for _, item := range items {
			names = append(names, item.Name)
		}
		return toolJSON(map[string]any{"skills": names})
	}
	doc, err := a.skillDoc(v.Name)
	if err != nil {
		return "Error: unknown or unavailable skill"
	}
	// Preserve the legacy template field. This is data, never a system prompt or executable.
	return toolJSON(doc.toolValue())
}
