package goloom

import (
	"context"
	"encoding/json"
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
		if got := a.executeSkill(string(args)); !strings.HasPrefix(got, "Error:") {
			t.Fatalf("%s: %s", n, got)
		}
	}
	if got := a.executeSkill(`{"name":"catalog","run":true}`); !strings.HasPrefix(got, "Error:") {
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
