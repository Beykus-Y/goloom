package goloom

import (
	"context"
	"path/filepath"
	"strings"
)

// Caps the encoded JPEG + base64 + framing comfortably below the 16 KiB
// per-tool budget. The normal 64 KiB cap still applies to the whole request.
const workspaceImageBytes = 10 << 10

func (a *App) workspaceImage(ctx context.Context, u user, chat, args string) (string, []mediaPart) {
	var in struct {
		Path string `json:"path"`
	}
	if !idValid(u.ID) || !idValid(chat) || !decodeToolArgs(args, &in) || !fileName(in.Path) {
		return "Error: pass a PNG/JPEG basename from this chat's /workspace", nil
	}
	switch strings.ToLower(filepath.Ext(in.Path)) {
	case ".png", ".jpg", ".jpeg":
	default:
		return "Error: expected a PNG or JPEG", nil
	}
	select {
	case <-ctx.Done():
		return "Error: workspace check cancelled", nil
	default:
	}
	select {
	case mediaSlots <- struct{}{}:
		defer func() { <-mediaSlots }()
	default:
		return "Error: image processing busy; retry", nil
	}
	unlock := a.lockWorkspace(chat)
	f, st, err := a.openFile(u.ID+"/"+chat, in.Path)
	unlock()
	if err != nil {
		return "Error: image not available in this chat", nil
	}
	defer f.Close()
	if st.Size() > maxFile {
		return "Error: image file too large", nil
	}
	d, err := raster(f, workspaceImageBytes)
	if err != nil {
		return "Error: unsupported, malformed or oversized image", nil
	}
	return "Workspace image: inspect the accompanying image block, not the filename.", []mediaPart{asImage(d)}
}

// Only the active call receives pixels. Do not retain or serialize image bytes in
// history, the run journal, assistant file cards, or other provider requests.
func packPulseImageReceipts(body map[string]any, messages []completionMessage) {
	var mixed []any
	for i := len(messages) - 1; i >= 0 && messages[i].Role == "tool"; i-- {
		m := messages[i]
		if len(m.media) == 0 || m.ToolCallID == "" {
			continue
		}
		if mixed == nil {
			mixed, _ = body["messages"].([]any)
			if mixed == nil {
				mixed = make([]any, len(messages))
				for j := range messages {
					mixed[j] = messages[j]
				}
			}
		}
		mixed[i] = map[string]any{"role": "tool", "tool_call_id": m.ToolCallID, "content": append([]mediaPart{{Type: "text", Text: m.Content}}, m.media...)}
	}
	if mixed != nil {
		body["messages"] = mixed
	}
}
