package goloom

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSkillsCatalogToolAndHTTPAgreement(t *testing.T) {
	a := dummy(t)
	a.cfg.skills = t.TempDir()
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(a.cfg.skills, name)
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(p, []byte(content), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("plain.md", "# Обычный\r\nПросто текст")
	write("catalog/SKILL.md", "---\ntitle: Операторский навык\ndescription: Read only\n---\n# Manual\nText **only**.")
	write("catalog/tool.sh", "#!/bin/sh\nnot executable by the catalog")
	write("bad.md", "---\ntitle: nope\nrun: tool.sh\n---\nbody")
	write("nul.md", "ab\x00")
	write("huge.md", strings.Repeat("x", maxSkillBytes+1))
	write("json-budget.md", strings.Repeat("<", maxSkillBytes))
	write("list.md", "reserved")
	write("loose.sh", "text")
	other := t.TempDir()
	if e := os.WriteFile(filepath.Join(other, "SKILL.md"), []byte("not an installed skill"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(filepath.Join(other, "SKILL.md"), filepath.Join(a.cfg.skills, "link.md")); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(other, filepath.Join(a.cfg.skills, "directory-link")); e != nil {
		t.Fatal(e)
	}

	call := pulseFixtureCall("execute_skill", `{"name":"list"}`)
	ctx := context.Background()
	u := user{ID: id()}
	chat := id()
	if got := a.perform(ctx, u, chat, call); got != `{"skills":["catalog","plain"]}` {
		t.Fatal(got)
	}
	if got, _ := a.pulseWorkspaceTool(ctx, u, chat, call); got != `{"skills":["catalog","plain"]}` {
		t.Fatal(got)
	}
	for _, specs := range [][]toolSpec{a.specs(), a.pulseWorkspaceSpecs()} {
		found := false
		for _, s := range specs {
			if s.Function.Name == "execute_skill" {
				found = true
			}
		}
		if !found {
			t.Fatal("missing tool")
		}
	}

	listReq := httptest.NewRequest("GET", "/api/skills", nil)
	w := httptest.NewRecorder()
	a.skillsHTTP(w, listReq, u)
	var catalog []skillInfo
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &catalog) != nil || len(catalog) != 2 || catalog[0].Description != "Read only" || catalog[1].Title != "Обычный" {
		t.Fatal(w.Body.String())
	}
	call.Function.Args = `{"name":"catalog"}`
	got, _ := a.pulseWorkspaceTool(ctx, u, chat, call)
	var val map[string]string
	if json.Unmarshal([]byte(got), &val) != nil || val["template"] != "# Manual\nText **only**." {
		t.Fatal(got)
	}
	req := httptest.NewRequest("GET", "/api/skills/catalog", nil)
	req.SetPathValue("name", "catalog")
	rec := httptest.NewRecorder()
	a.skillsHTTP(rec, req, u)
	var doc skillDocument
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &doc) != nil || doc.Body != val["template"] || doc.Title != "Операторский навык" {
		t.Fatal(rec.Body.String())
	}

	for _, n := range []string{"../plain", "loose.sh", "catalog/tool.sh", "link", "directory-link", "bad", "huge", "nul", "json-budget"} {
		args, _ := json.Marshal(map[string]string{"name": n})
		if got, _ := a.invokeSkill(ctx, u, chat, string(args), true, nil); !strings.HasPrefix(got, "Error:") {
			t.Fatalf("%s: %s", n, got)
		}
	}
	if got, _ := a.invokeSkill(ctx, u, chat, `{"name":"catalog","run":true}`, true, nil); !strings.HasPrefix(got, "Error:") {
		t.Fatal(got)
	}
	for _, path := range []string{"/api/skills", "/api/skills/plain"} {
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 401 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
}

func TestInstalledGitAndWorkspaceGuides(t *testing.T) {
	a := dummy(t)
	a.cfg.skills = filepath.Join("..", "..", "skills")
	for _, name := range []string{"git-workflow", "workspace-tools", "summarize", "release-notes"} {
		if doc, e := a.skillDoc(name); e != nil || doc.Body == "" {
			t.Fatalf("%s: %v", name, e)
		}
	}
}

func TestSkillActionsDispatchAndIsolation(t *testing.T) {
	a := dummy(t)
	a.cfg.skills = "../../skills"
	ctx := context.Background()
	u := user{ID: id(), sessionID: id()}
	c := id()
	other := user{ID: id()}
	if _, e := a.writeWorkspace(u.ID+"/"+c, "mine.txt", strings.NewReader("AB"), false); e != nil {
		t.Fatal(e)
	}
	if _, e := a.writeWorkspace(other.ID+"/"+c, "other.txt", strings.NewReader("hidden"), false); e != nil {
		t.Fatal(e)
	}
	if _, e := a.writeWorkspace(u.ID+"/"+id(), "another.txt", strings.NewReader("hidden"), false); e != nil {
		t.Fatal(e)
	}
	call := func(args string, pulse bool) string {
		tc := pulseFixtureCall("execute_skill", args)
		if pulse {
			s, _ := a.pulseWorkspaceTool(ctx, u, c, tc)
			return s
		}
		return a.perform(ctx, u, c, tc)
	}
	for _, p := range []bool{false, true} {
		s := call(`{"name":"workspace-inventory"}`, p)
		if !strings.Contains(s, `"count":1`) || !strings.Contains(s, `"name":"mine.txt"`) || !strings.Contains(s, `"total_bytes":2`) || strings.Contains(s, "hidden") || strings.Contains(s, "other.txt") {
			t.Fatal(s)
		}
		if g := call(`{"name":"workspace-inventory","mode":"read"}`, p); !strings.Contains(g, `"template"`) || strings.Contains(g, "mine.txt") {
			t.Fatal(g)
		}
		var catalog struct {
			Actions map[string]struct {
				Supported bool `json:"supported_in_chat"`
			}
		}
		if got := call(`{"name":"list"}`, p); json.Unmarshal([]byte(got), &catalog) != nil || len(catalog.Actions) != 3 || catalog.Actions["git-review"].Supported != p || catalog.Actions["bash-check"].Supported || !catalog.Actions["workspace-inventory"].Supported {
			t.Fatal(got)
		}
		for _, args := range []string{`{"name":"bash-check"}`, `{"name":"bash-check","source":"pwd"}`, `{"name":"workspace-inventory","path":"../other"}`, `{"name":"git-workflow","mode":"run"}`, `{"name":"bash-check","mode":"read","cmd":"echo nope"}`, `{"name":"git-review","action":"push"}`, `{"name":"git-review","path":"../data"}`} {
			if g := call(args, p); !strings.HasPrefix(g, "Error:") {
				t.Fatalf("%s: %s", args, g)
			}
		}
	}
	if got := call(`{"name":"git-review"}`, false); !strings.Contains(got, "requires a Pulse") {
		t.Fatal(got)
	}
	a.cfg.skills = t.TempDir()
	if g := call(`{"name":"workspace-inventory"}`, true); !strings.Contains(g, "unknown or unavailable") {
		t.Fatal(g)
	}
}

func TestSkillBashRequiresSameSessionExactApproval(t *testing.T) {
	ctx, db, cfg := accessFixture(t)
	cfg.skills = "../../skills"
	a, err := New(ctx, cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	a.sandbox = &http.Client{Transport: neverSkillTransport{t}}
	h := a.Handler()
	reg := apiAccess(t, h, "POST", "/api/auth/register", loginBody("skill-approval@example.test", ""), nil, 201)
	cookie := reg.Result().Cookies()[0]
	u := parseAccess[user](t, reg)
	claim, ok := a.parse(cookie.Value)
	if !ok {
		t.Fatal("cannot read fixture session")
	}
	u.sessionID = claim.ID
	chat := parseAccess[chat](t, apiAccess(t, h, "POST", "/api/chats", `{"title":"Skill approval"}`, cookie, 201)).ID
	s := newStream(httptest.NewRecorder())
	seen := false
	s.record = func(name string, raw json.RawMessage) error {
		if name == "sandbox_approval" {
			var v struct{ ID, Source, Tool, Skill string }
			if json.Unmarshal(raw, &v) != nil || v.Tool != "bash_exec" || v.Source != bashCheckScript || v.Skill != "bash-check" {
				t.Fatal(string(raw))
			}
			seen = true
			deny := func(who user, code int) {
				r := httptest.NewRequest("POST", "/", strings.NewReader(`{"approve":false}`))
				r.Header.Set("Content-Type", "application/json")
				r.SetPathValue("chat", chat)
				r.SetPathValue("id", v.ID)
				w := httptest.NewRecorder()
				a.sandboxApprove(w, r, who)
				if w.Code != code {
					t.Fatalf("%s: %d", w.Body.String(), w.Code)
				}
			}
			deny(user{ID: u.ID, sessionID: id()}, 404)
			deny(u, 204)
		}
		return nil
	}
	got, _ := a.invokeSkill(ctx, u, chat, `{"name":"bash-check","mode":"run"}`, true, &s)
	if !seen || !strings.Contains(got, `"state":"denied"`) {
		t.Fatal(got)
	}
}

type neverSkillTransport struct{ t *testing.T }

func (n neverSkillTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && r.URL.Path == "/ready" {
		h := make(http.Header)
		h.Set("X-GoLoom-Sandbox", "offline-v1")
		return &http.Response{StatusCode: http.StatusNoContent, Header: h, Body: http.NoBody}, nil
	}
	n.t.Fatal("sandbox ran without explicit approval")
	return nil, nil
}
