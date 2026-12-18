package goloom

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

func TestPrivateMediaJournal(t *testing.T) {
	var statuses []string
	sink := streamEvent{mu: &sync.Mutex{}, record: func(name string, v json.RawMessage) error {
		if name != "status" {
			t.Fatal(name)
		}
		var data map[string]string
		if err := json.Unmarshal(v, &data); err != nil {
			t.Fatal(err)
		}
		if len(data) != 2 || data["name"] != "Изображения Pulse" {
			t.Fatal(data)
		}
		statuses = append(statuses, data["state"])
		return nil
	}}
	if newMediaAudit(sink, []mediaPart{{Type: "text", Text: "private-filename.png"}}) != nil {
		t.Fatal("text obtained media trace")
	}
	parts := []mediaPart{{Type: "text", Text: "private-filename.png"}, asImage([]byte("abcd")), asImage([]byte("xy"))}
	a := newMediaAudit(sink, parts)
	if a.bytes != 6 || a.count != 2 {
		t.Fatal("incorrect raw byte accounting")
	}
	if err := a.dispatchedNote(); err != nil {
		t.Fatal(err)
	}
	frames := []string{
		`{"stage":"untrusted-provider-prompt","count":2,"bytes":6,"mimeType":"image/jpeg"}`,
		`{"stage":"mcp_built","count":1,"bytes":9,"mimeType":"image/jpeg"}`,
		`{"stage":"mcp_built","count":2,"bytes":6,"mimeType":"other-private-value"}`,
		`{"stage":"mcp_built","count":2,"bytes":6,"mimeType":"image/jpeg"}`,
		`{"stage":"mcp_built","count":2,"bytes":6,"mimeType":"image/jpeg"}`,
		`{"stage":"mcp_reread","count":1,"bytes":4,"mimeType":"image/jpeg"}`,
	}
	var body strings.Builder
	for _, f := range frames {
		body.WriteString("data: {\"goloom_media\":" + f + "}\n\n")
	}
	body.WriteString("data: [DONE]\n\n")
	if _, err := readCompletionWithMedia(strings.NewReader(body.String()), func(string) error { t.Fatal("visual receipt shouldn't become text"); return nil }, a); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 3 || !a.assembled || !a.reread {
		t.Fatal(statuses)
	}
	for _, private := range []string{"private", "untrusted", parts[1].Data, parts[2].Data} {
		if strings.Contains(strings.Join(statuses, "|"), private) {
			t.Fatal("leaked metadata")
		}
	}
}
