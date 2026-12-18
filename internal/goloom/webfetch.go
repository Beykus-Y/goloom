package goloom

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

const webpageMax = 1 << 20
const markdownMax = 64 << 10

func (a *App) webTarget(raw string) (*url.URL, error) {
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || len(raw) > 1500 || u.Scheme != "https" || !a.cfg.webHosts[strings.ToLower(u.Hostname())] || u.Port() != "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("URL is not an approved HTTPS site")
	}
	return u, nil
}
func (a *App) fetchPage(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	var in struct {
		URL  string `json:"url"`
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	target, e := a.webTarget(in.URL)
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	if !fileName(in.Name) || !strings.HasSuffix(strings.ToLower(in.Name), ".md") {
		fail(w, 400, "Choose a workspace Markdown file name")
		return
	}
	if _, loaded := a.chatRuns.LoadOrStore(chat, true); loaded {
		fail(w, 409, "Chat has a request in progress")
		return
	}
	defer a.chatRuns.Delete(chat)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, "GET", target.String(), nil)
	if e != nil {
		fail(w, 400, "Invalid URL")
		return
	}
	req.Header.Set("Accept", "text/html, text/plain;q=0.9, text/markdown;q=0.9")
	res, e := a.client.Do(req)
	if e != nil {
		fail(w, 502, "Could not fetch page")
		return
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		fail(w, 502, "Page did not return 200 OK")
		return
	}
	typ, _, e := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if e != nil || (typ != "text/html" && typ != "text/plain" && typ != "text/markdown") {
		fail(w, 415, "Page must be HTML, plain text, or Markdown")
		return
	}
	content, e := io.ReadAll(io.LimitReader(res.Body, webpageMax+1))
	if e != nil || len(content) > webpageMax {
		fail(w, 413, "Page is too large or could not be read")
		return
	}
	var out string
	if typ == "text/html" {
		out = extractPage(content)
	} else {
		out = string(content)
	}
	if len(out) == 0 || len(out) > markdownMax {
		fail(w, 413, "Extracted content is empty or too large")
		return
	}
	unlock := a.lockWorkspace(chat)
	defer unlock()
	f, e := a.writeWorkspace(u.ID+"/"+chat, in.Name, strings.NewReader(out), false)
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	reply(w, 201, f)
}
func extractPage(content []byte) string {
	t := html.NewTokenizer(bytes.NewReader(content))
	t.SetMaxBuf(128 << 10)
	var out strings.Builder
	skip := ""
	headings := map[string]string{"h1": "# ", "h2": "## ", "h3": "### ", "h4": "#### ", "h5": "##### ", "h6": "###### "}
	for out.Len() <= markdownMax {
		switch t.Next() {
		case html.ErrorToken:
			return strings.TrimSpace(out.String())
		case html.StartTagToken:
			name, _ := t.TagName()
			n := string(name)
			if skip != "" {
				continue
			}
			switch n {
			case "script", "style", "head", "noscript", "svg", "iframe", "template":
				skip = n
				continue
			}
			if mark := headings[n]; mark != "" {
				out.WriteString("\n\n" + mark)
				continue
			}
			switch n {
			case "p", "blockquote", "section", "article", "div", "pre":
				out.WriteString("\n\n")
			case "li":
				out.WriteString("\n- ")
			case "br":
				out.WriteByte('\n')
			}
		case html.EndTagToken:
			name, _ := t.TagName()
			n := string(name)
			if skip != "" {
				if n == skip {
					skip = ""
				}
				continue
			}
			if headings[n] != "" {
				out.WriteString("\n\n")
			}
		case html.TextToken:
			if skip != "" {
				continue
			}
			s := strings.Join(strings.Fields(string(t.Text())), " ")
			if s != "" {
				out.WriteString(s + " ")
			}
		}
	}
	return out.String()
}
