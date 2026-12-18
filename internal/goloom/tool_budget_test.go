package goloom

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAgentToolBudgetDefaultAndOperatorLimit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		limit     int
		processed int
	}{
		{name: "default allows 12 serial calls", processed: 12},
		{name: "configured limit checkpoints", limit: 3, processed: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := dummy(t)
			a.cfg.toolCallLimit = tc.limit
			uid, chat := id(), id()
			turn := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				turn++
				var req struct {
					Messages []completionMessage
					Tools    []toolSpec
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if turn == tc.processed+1 && tc.limit == 0 || turn == tc.processed+2 && tc.limit != 0 {
					if tc.limit != 0 {
						if len(req.Tools) != 0 || !strings.Contains(req.Messages[len(req.Messages)-1].Content, "Not executed") {
							t.Error("summary did not receive rejected receipt without tool schemas")
						}
					}
					io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
					return
				}
				call := map[string]any{"index": 0, "id": fmt.Sprint(turn), "type": "function", "function": map[string]string{
					"name": "file_write", "arguments": fmt.Sprintf(`{"name":"file-%d.txt","content":"externally unmodified"}`, turn)}}
				payload, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{call}}, "finish_reason": "tool_calls"}}})
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
			}))
			defer server.Close()
			a.client = server.Client()
			authorize := func(context.Context) (string, string, string, string, error) {
				return server.URL, "fake-key", "fake-model", "openai", nil
			}
			rc := httptest.NewRecorder()
			var assets []fileEntry
			answer, err := a.runAgent(context.Background(), newStream(rc), authorize, user{ID: uid}, chat, []completionMessage{{Role: "user", Content: "run the test"}}, agentOptions{}, &assets)
			files, fileErr := a.fileEntries(uid + "/" + chat)
			if err != nil || fileErr != nil || len(files) != tc.processed || len(assets) != tc.processed || !strings.HasPrefix(answer, "done") {
				t.Fatalf("answer=%q err=%v files=%v assets=%v fileErr=%v", answer, err, files, assets, fileErr)
			}
			if (tc.limit > 0) != strings.Contains(answer, "лимит инструментов") {
				t.Fatalf("unexpected checkpoint: %s", answer)
			}
		})
	}
}
