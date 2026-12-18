package goloom

import (
	"bytes"
	"context"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type codingSearchHit struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"untrusted_excerpt"`
}
type codingSearchPage struct {
	Hits      []codingSearchHit `json:"matches"`
	Scanned   int               `json:"files_scanned"`
	Skipped   int               `json:"files_skipped"`
	Truncated bool              `json:"truncated"`
}

// Search never interprets user text as a program or pattern and never walks
// the host. A remote path must be named explicitly inside the pinned snapshot.
func (a *App) pulseFileSearch(ctx context.Context, u user, chat, args string) string {
	var in struct{ Query, Path string }
	if !decodeToolArgs(args, &in) {
		return "Error: invalid search arguments"
	}
	name, scoped := splitRepoToolPath(in.Path)
	if len(in.Query) == 0 || len(in.Query) > 256 || !utf8.ValidString(in.Query) || strings.ContainsAny(in.Query, "\x00\n\r") || (in.Path != "" && !codingPath(name)) {
		return "Error: provide a single nonempty literal query (up to 256 bytes) and an optional safe path"
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	unlock := a.lockWorkspace(chat)
	defer unlock()
	dir := u.ID + "/" + chat
	result := codingSearchPage{Hits: []codingSearchHit{}}
	const byteLimit = 1 << 20
	total := 0
	search := func(name string, b []byte) {
		result.Scanned++
		total += len(b)
		for n, line := range bytes.Split(b, []byte{'\n'}) {
			at := bytes.Index(line, []byte(in.Query))
			if at < 0 {
				continue
			}
			// Center long-line excerpts on the match instead of emitting the first
			// characters of a potentially very long line. Never split UTF-8.
			left := max(0, at-45)
			right := min(len(line), at+len(in.Query)+75)
			for left < at && !utf8.RuneStart(line[left]) {
				left++
			}
			for right < len(line) && !utf8.RuneStart(line[right]) {
				right++
			}
			hit := codingSearchHit{name, n + 1, string(line[left:right])}
			result.Hits = append(result.Hits, hit)
			if len(result.Hits) > 40 || strings.HasPrefix(toolJSON(result), "Error:") {
				result.Hits = result.Hits[:len(result.Hits)-1]
				result.Truncated = true
				return
			}
		}
	}
	if scoped || strings.Contains(in.Path, "/") {
		raw, _, _, e := a.readSource(ctx, u, chat, name)
		if e != nil {
			return "Error: " + e.Error()
		}
		search(in.Path, raw)
		return toolJSON(result)
	}
	manifest, e := a.codingManifest(ctx, u, chat)
	if e != nil {
		return "Error: " + e.Error()
	}
	entries := []fileEntry{}
	if in.Path != "" {
		entries = append(entries, fileEntry{Name: in.Path})
	} else {
		entries, e = a.fileEntries(dir)
		if e != nil {
			return "Error: cannot inspect workspace"
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	}
	for _, f := range entries {
		if ctx.Err() != nil {
			return "Error: search timed out"
		}
		if result.Truncated {
			break
		}
		v, exists := manifest[f.Name]
		if !codingPath(f.Name) || (exists && v == "") || f.Size > gitBlobLimit {
			if in.Path != "" {
				return "Error: file unavailable for text search"
			}
			result.Skipped++
			continue
		}
		if total+int(f.Size) > byteLimit {
			result.Truncated = true
			break
		}
		raw, err := a.codingTopText(dir, f.Name)
		if err != nil {
			if in.Path != "" {
				return "Error: " + err.Error()
			}
			result.Skipped++
			continue
		}
		search(f.Name, raw)
	}
	return toolJSON(result)
}
