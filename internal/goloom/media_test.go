package goloom

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"testing"
)

func TestPulseVisionFixture(t *testing.T) {
	a := dummy(t)
	im := image.NewRGBA(image.Rect(0, 0, 50, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 50; x++ {
			c := color.RGBA{R: 220, A: 255}
			if x >= 25 {
				c = color.RGBA{B: 210, A: 255}
			}
			im.SetRGBA(x, y, c)
		}
	}
	var src bytes.Buffer
	_ = png.Encode(&src, im)
	_, e := a.writeWorkspace("owner/chat", "contrast.png", &src, false)
	if e != nil {
		t.Fatal(e)
	}
	f, p, e := a.prepareMessageFiles(t.Context(), "owner", "chat", []string{"contrast.png"}, true)
	if e != nil || len(f) != 1 || len(p) != 2 || p[1].Type != "image" || p[1].MimeType != "image/jpeg" {
		t.Fatal(e)
	}
	d, e := base64.StdEncoding.DecodeString(p[1].Data)
	if e != nil {
		t.Fatal(e)
	}
	out, e := jpeg.Decode(bytes.NewReader(d))
	if e != nil {
		t.Fatal(e)
	}
	red, _, blue, _ := out.At(4, 4).RGBA()
	if red <= blue {
		t.Fatal("left panel changed")
	}
	red, _, blue, _ = out.At(41, 4).RGBA()
	if blue <= red {
		t.Fatal("right panel changed")
	}
	raw, _ := json.Marshal(p)
	if len(raw) > 1<<20 {
		t.Fatal("MCP envelope exceeded")
	}
	if _, _, e = a.prepareMessageFiles(t.Context(), "other", "chat", []string{"contrast.png"}, true); e == nil {
		t.Fatal("cross owner")
	}
	if _, _, e = a.prepareMessageFiles(t.Context(), "owner", "chat", []string{"../contrast.png"}, true); e == nil {
		t.Fatal("unsafe name")
	}
}
func TestVideoFixtureStoryboard(t *testing.T) {
	if _, e := exec.LookPath("ffmpeg"); e != nil {
		t.Skip("ffmpeg unavailable")
	}
	if _, e := exec.LookPath("ffprobe"); e != nil {
		t.Skip("ffprobe unavailable")
	}
	dest := t.TempDir() + "/sample.mp4"
	cmd := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=64x32:rate=8", "-t", "2", "-threads", "1", "-c:v", "mpeg4", dest)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("fixture %v %s", e, b)
	}
	f, e := os.Open(dest)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	parts, e := storyboard(t.Context(), f, "mov", 128<<10)
	if e != nil || len(parts) != 8 {
		t.Fatalf("storyboard %v %d", e, len(parts))
	}
	for i := 0; i < 8; i += 2 {
		if parts[i].Type != "text" || parts[i+1].Type != "image" {
			t.Fatal("missing frame/timestamp")
		}
	}
}
