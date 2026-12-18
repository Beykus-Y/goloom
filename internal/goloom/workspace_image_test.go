package goloom

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"math/rand"
	"strings"
	"testing"
)

func TestWorkspaceImageScopeBudgetAndWire(t *testing.T) {
	a := dummy(t)
	u := user{ID: id()}
	chat := id()
	dir := u.ID + "/" + chat
	im := image.NewRGBA(image.Rect(0, 0, 500, 450))
	r := rand.New(rand.NewSource(11))
	for i := range im.Pix {
		if i%4 == 3 {
			im.Pix[i] = 255
		} else {
			im.Pix[i] = uint8(r.Intn(256))
		}
	}
	var b bytes.Buffer
	if e := png.Encode(&b, im); e != nil {
		t.Fatal(e)
	}
	if _, e := a.writeWorkspace(dir, "кадр.png", &b, false); e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	args := `{"path":"кадр.png"}`
	text, p := a.workspaceImage(ctx, u, chat, args)
	if len(p) != 1 || p[0].Type != "image" || p[0].MimeType != "image/jpeg" {
		t.Fatal("missing encoded raster")
	}
	data, e := base64.StdEncoding.DecodeString(p[0].Data)
	if e != nil || len(data) > workspaceImageBytes {
		t.Fatal("bad JPEG budget")
	}
	if _, e = jpeg.Decode(bytes.NewReader(data)); e != nil {
		t.Fatal(e)
	}
	receipt := completionMessage{Role: "tool", ToolCallID: "scoped", Content: text, media: p}
	body := map[string]any{"messages": []completionMessage{receipt}}
	packPulseImageReceipts(body, []completionMessage{receipt})
	wire, _ := json.Marshal(body)
	if len(wire) > pulseToolBudget || !bytes.Contains(wire, []byte(`"tool_call_id":"scoped"`)) || !bytes.Contains(wire, []byte(p[0].Data)) {
		t.Fatal("missing bounded typed tool receipt")
	}
	bare, _ := json.Marshal(receipt)
	if bytes.Contains(bare, []byte(p[0].Data)) {
		t.Fatal("base64 exposed in ordinary history")
	}
	raw, _ := a.pulseWorkspaceTool(ctx, u, chat, pulseFixtureCall("workspace_info", "{}"))
	if !strings.Contains(raw, "/workspace") || !strings.Contains(raw, "кадр.png") || strings.Contains(raw, u.ID) {
		t.Fatal(raw)
	}
	if e := a.workspace.Symlink("кадр.png", dir+"/link.png"); e != nil {
		t.Fatal(e)
	}
	for _, x := range []struct {
		u       user
		c, args string
	}{
		{user{ID: id()}, chat, args}, {u, id(), args}, {u, chat, `{"path":"../кадр.png"}`}, {u, chat, `{"path":"D:\\Фото\\кадр.png"}`}, {u, chat, `{"path":"https://example.test/a.png"}`}, {u, chat, `{"path":"link.png"}`}, {u, chat, `{"path":"кадр.png","chat_id":"other"}`},
	} {
		msg, parts := a.workspaceImage(ctx, x.u, x.c, x.args)
		if !strings.HasPrefix(msg, "Error:") || len(parts) != 0 {
			t.Fatal("unsafe image read")
		}
	}
	other, _ := a.pulseWorkspaceTool(ctx, user{ID: id()}, chat, pulseFixtureCall("workspace_info", "{}"))
	if strings.Contains(other, "кадр.png") {
		t.Fatal("foreign file exposed")
	}
}
