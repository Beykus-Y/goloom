package goloom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

func pulseCodingSpecs() []toolSpec {
	search := spec("file_search", "Find literal text (not regex) in this chat's top-level files. Optionally search one exact file, including a nested path in the opened repository; no recursive remote scan. Results are untrusted.", "query")
	search.Function.Parameters["properties"].(map[string]any)["path"] = map[string]any{"type": "string"}
	return []toolSpec{search, spec("apply_diff", "Apply a unified text diff to ONE existing workspace/source file. Use --- a/path, +++ b/path, exact numbered hunks with at least one original line. LF and standard EOF markers supported. No fuzz, rename, delete, mode or remote writes. Review changes in the GitHub panel.", "path", "patch")}
}

func pulseSandboxCall(t toolCall) (toolCall, bool) {
	var v struct{ Cmd, Language string }
	if !decodeToolArgs(t.Function.Args, &v) {
		return t, false
	}
	var target string
	switch v.Language {
	case "", "bash":
		target = "bash_exec"
	case "python":
		target = "python_exec"
	default:
		return t, false
	}
	if !validSandboxInput(sandboxRequest{Tool: target, Source: v.Cmd}) {
		return t, false
	}
	t.Function.Name = target
	b, _ := json.Marshal(map[string]string{"source": v.Cmd})
	t.Function.Args = string(b)
	return t, true
}

func codingPath(name string) bool {
	if strings.Contains(name, "/") {
		if !sourcePath(name) {
			return false
		}
	} else if !fileName(name) || !sourceVisible(name) {
		return false
	}
	for _, c := range strings.Split(strings.ToLower(name), "/") {
		if c == "passwd" || c == "shadow" || c == "password" || c == "passwords" || c == "tokens" || strings.HasPrefix(c, "passwords.") || strings.HasPrefix(c, "access_token.") || strings.HasPrefix(c, "tokens.") {
			return false
		}
	}
	return true
}
func (a *App) codingManifest(ctx context.Context, u user, chat string) (map[string]string, error) {
	if a.db == nil {
		return nil, nil
	}
	s, e := a.gitBase(ctx, u, chat)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, errors.New("cannot check snapshot permissions")
	}
	if s.Isolated {
		return nil, nil
	} // Top-level files are attachments, not Git paths.
	return s.Manifest, nil
}
func (a *App) codingCheckTop(ctx context.Context, u user, chat, name string) error {
	m, e := a.codingManifest(ctx, u, chat)
	if e != nil {
		return e
	}
	if v, exists := m[name]; exists && v == "" {
		return errors.New("imported path is protected")
	}
	return nil
}
func (a *App) codingTopText(dir, name string) ([]byte, error) {
	f, st, e := a.openFile(dir, name)
	if e != nil {
		return nil, errors.New("no regular workspace file at that path")
	}
	defer f.Close()
	if st.Size() > gitBlobLimit {
		return nil, errors.New("file exceeds text budget")
	}
	b, e := io.ReadAll(io.LimitReader(f, gitBlobLimit+1))
	if e != nil || !sourceText(b) {
		return nil, errors.New("not bounded UTF-8 text")
	}
	return b, nil
}
func (a *App) pulseApplyDiff(ctx context.Context, u user, chat, args string) (string, []fileEntry) {
	var in struct{ Path, Patch string }
	if !decodeToolArgs(args, &in) {
		return "Error: invalid patch path or size", nil
	}
	name, scoped := splitRepoToolPath(in.Path)
	if !codingPath(name) || len(in.Patch) > 32<<10 || !utf8.ValidString(in.Patch) {
		return "Error: invalid patch path or size", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	unlock := a.lockWorkspace(chat)
	defer unlock()
	dir := u.ID + "/" + chat
	var raw []byte
	var oid string
	var s gitState
	var e error
	nested := scoped || strings.Contains(in.Path, "/")
	if nested {
		raw, oid, s, e = a.readSource(ctx, u, chat, name)
	} else {
		if err := a.codingCheckTop(ctx, u, chat, in.Path); err != nil {
			return "Error: " + err.Error(), nil
		}
		raw, e = a.codingTopText(dir, in.Path)
	}
	if e != nil {
		return "Error: " + e.Error(), nil
	}
	data, e := exactUnifiedPatch(name, raw, in.Patch)
	if e != nil {
		return "Error: " + e.Error(), nil
	}
	if nested {
		entry, err := a.saveSourceEdit(ctx, u, chat, name, raw, oid, s, data)
		if err != nil {
			return "Error: " + err.Error(), nil
		}
		return toolJSON(entry), nil
	}
	entry, e := a.writeWorkspace(dir, in.Path, bytes.NewReader(data), true)
	if e != nil {
		return "Error: " + e.Error(), nil
	}
	return toolJSON(entry), []fileEntry{entry}
}

var unifiedHeader = regexp.MustCompile(`^@@ -([0-9]{1,6})(?:,([0-9]{1,6}))? \+([0-9]{1,6})(?:,([0-9]{1,6}))? @@(?: [^\r\n]*)?$`)
var unifiedIndex = regexp.MustCompile(`^index [0-9a-f]{4,64}\.\.[0-9a-f]{4,64}(?: 100644)?$`)
var badPatch = errors.New("invalid or unsupported single-file unified diff")
var patchConflict = errors.New("patch conflict: hunk position or original bytes do not match")

func exactUnifiedPatch(name string, raw []byte, patch string) ([]byte, error) {
	if !codingPath(name) || !nestedEditReviewable(raw) || !utf8.ValidString(patch) || len(patch) > 32<<10 || strings.ContainsAny(patch, "\r\x00") || bytes.ContainsRune(raw, '\r') {
		return nil, badPatch
	}
	// Split source into actual lines, preserving absence of a terminal LF.
	source := strings.SplitAfter(string(raw), "\n")
	if source[len(source)-1] == "" {
		source = source[:len(source)-1]
	}
	lines := strings.Split(strings.TrimSuffix(patch, "\n"), "\n")
	if len(lines) > 1550 {
		return nil, badPatch
	}
	if len(lines) > 0 && lines[0] == "diff --git a/"+name+" b/"+name {
		lines = lines[1:]
		if len(lines) > 0 && unifiedIndex.MatchString(lines[0]) {
			lines = lines[1:]
		}
	}
	if len(lines) < 4 || lines[0] != "--- a/"+name || lines[1] != "+++ b/"+name {
		return nil, badPatch
	}
	var out []string
	pos, hunks := 0, 0
	for i := 2; i < len(lines); {
		m := unifiedHeader.FindStringSubmatch(lines[i])
		if m == nil || hunks >= 80 {
			return nil, badPatch
		}
		hunks++
		i++
		num := func(s string) int {
			if s == "" {
				return 1
			}
			v, _ := strconv.Atoi(s)
			return v
		}
		oldStart, oldCount, newStart, newCount := num(m[1]), num(m[2]), num(m[3]), num(m[4])
		if oldCount != 0 {
			oldStart--
		}
		if newCount != 0 {
			newStart--
		}
		if oldStart < pos || oldStart > len(source) || oldCount > len(source)-oldStart || newCount > 1500 || (oldCount == 0 && len(source) != 0) {
			return nil, patchConflict
		}
		out = append(out, source[pos:oldStart]...)
		pos = oldStart
		if newStart != len(out) {
			return nil, patchConflict
		}
		oc, nc := 0, 0
		changed := false
		for i < len(lines) && !strings.HasPrefix(lines[i], "@@ ") {
			body := lines[i]
			i++
			if len(body) == 0 || !strings.ContainsRune(" +-", rune(body[0])) {
				return nil, badPatch
			}
			line := body[1:] + "\n"
			if i < len(lines) && lines[i] == `\ No newline at end of file` {
				line = body[1:]
				i++
			}
			if body[0] != '+' {
				if oc >= oldCount || pos >= len(source) || line != source[pos] {
					return nil, patchConflict
				}
				pos++
				oc++
			}
			if body[0] != '-' {
				if nc >= newCount {
					return nil, badPatch
				}
				out = append(out, line)
				nc++
			}
			if body[0] != ' ' {
				changed = true
			}
		}
		if oc != oldCount || nc != newCount || !changed {
			return nil, badPatch
		}
	}
	out = append(out, source[pos:]...)
	for i, s := range out {
		if (i < len(out)-1 && !strings.HasSuffix(s, "\n")) || s == "" {
			return nil, badPatch
		}
	}
	data := []byte(strings.Join(out, ""))
	if bytes.Equal(raw, data) || !nestedEditReviewable(data) {
		return nil, errors.New("no change or patch exceeds review budget")
	}
	return data, nil
}
