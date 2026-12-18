package goloom

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Reserve space for the text, tool schemas, relay framing and JSON envelope.
// No untrusted source bytes or URLs are forwarded: raster media is decoded and re-encoded.
const maxMediaRaw = 28 << 10
const maxPreviewRaw = 500 << 10
const maxPixels = 12_000_000

var mediaSlots = make(chan struct{}, 2)

type mediaPart struct {
	Type     string `json:"type"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
}

func raster(r io.ReadSeeker, budget int) ([]byte, error) {
	cfg, fmtName, e := image.DecodeConfig(r)
	if e != nil || (fmtName != "png" && fmtName != "jpeg") || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return nil, errors.New("Unsupported or oversized raster")
	}
	if _, e = r.Seek(0, 0); e != nil {
		return nil, e
	}
	src, _, e := image.Decode(r)
	if e != nil {
		return nil, errors.New("Invalid raster")
	}
	b := src.Bounds()
	for side := 1568; side >= 98; side = side * 3 / 4 {
		scale := math.Min(1, float64(side)/float64(max(b.Dx(), b.Dy())))
		w, h := max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale))
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				r, g, bb, a := src.At(b.Min.X+x*b.Dx()/w, b.Min.Y+y*b.Dy()/h).RGBA()
				bg := uint32(65535) - a
				dst.SetRGBA(x, y, color.RGBA{R: uint8((r + bg) >> 8), G: uint8((g + bg) >> 8), B: uint8((bb + bg) >> 8), A: 255})
			}
		}
		var out bytes.Buffer
		if e = jpeg.Encode(&out, dst, &jpeg.Options{Quality: 80}); e != nil {
			return nil, e
		}
		if out.Len() <= budget {
			return out.Bytes(), nil
		}
	}
	return nil, errors.New("Image exceeds Pulse media budget")
}
func asImage(data []byte) mediaPart {
	return mediaPart{Type: "image", MimeType: "image/jpeg", Data: base64.StdEncoding.EncodeToString(data)}
}
func (a *App) mediaPreview(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	select {
	case mediaSlots <- struct{}{}:
		defer func() { <-mediaSlots }()
	default:
		fail(w, 429, "Media processing busy")
		return
	}
	f, _, e := a.openFile(u.ID+"/"+chat, r.PathValue("name"))
	if e != nil {
		fail(w, 404, "File not found")
		return
	}
	defer f.Close()
	data, e := raster(f, maxPreviewRaw)
	if e != nil {
		fail(w, 415, "Unsupported raster")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Write(data)
}

type cappedMediaBuffer struct {
	buf bytes.Buffer
	cap int
}

func (w *cappedMediaBuffer) Write(p []byte) (int, error) {
	if len(p) > w.cap-w.buf.Len() {
		return 0, errors.New("Media output exceeds limit")
	}
	return w.buf.Write(p)
}
func mediaCommand(ctx context.Context, f *os.File, name string, limit int, args ...string) ([]byte, error) {
	// Restrict input to the descriptor of the already-authorized regular uploaded file.
	// No shell, external tracks, URLs/playlists, workspace paths or inherited credentials.
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.ExtraFiles = []*os.File{f}
	cmd.Env = []string{"LC_ALL=C"}
	var out = cappedMediaBuffer{cap: limit}
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, errors.New("Video extraction failed (ffmpeg/ffprobe required)")
	}
	return out.buf.Bytes(), nil
}
func storyboard(ctx context.Context, f *os.File, demux string, budget int) ([]mediaPart, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	base := []string{"-v", "error", "-max_alloc", "33554432", "-protocol_whitelist", "file", "-format_whitelist", demux, "-f", demux}
	if demux == "mov" {
		base = append(base, "-enable_drefs", "0", "-use_absolute_path", "0")
	}
	info, err := mediaCommand(ctx, f, "ffprobe", 1024, append(append([]string{}, base...), "-show_entries", "format=duration", "-of", "default=nw=1:nk=1", "-i", "/proc/self/fd/3")...)
	if err != nil {
		return nil, err
	}
	dur, e := strconv.ParseFloat(strings.TrimSpace(string(info)), 64)
	if e != nil || math.IsNaN(dur) || math.IsInf(dur, 0) || dur <= 0 || dur > 4*3600 {
		return nil, errors.New("Unsupported video duration")
	}
	var out []mediaPart
	for i := 0; i < 4; i++ {
		at := fmt.Sprintf("%.3f", dur*float64(2*i+1)/8)
		args := append(append([]string{}, base...), "-nostdin", "-threads", "1", "-max_pixels", "12000000", "-ss", at, "-i", "/proc/self/fd/3", "-map", "0:v:0", "-frames:v", "1", "-an", "-sn", "-dn", "-vf", "scale=w=960:h=960:force_original_aspect_ratio=decrease", "-threads", "1", "-f", "image2pipe", "-c:v", "mjpeg", "pipe:1")
		img, e := mediaCommand(ctx, f, "ffmpeg", 2<<20, args...)
		if e != nil {
			return nil, e
		}
		d, e := raster(bytes.NewReader(img), budget/4)
		if e != nil {
			return nil, e
		}
		out = append(out, mediaPart{Type: "text", Text: "Video frame at " + at + " s"}, asImage(d))
	}
	return out, nil
}
func (a *App) prepareMessageFiles(ctx context.Context, uid, chat string, names []string, pulse bool) ([]fileEntry, []mediaPart, error) {
	if len(names) > 12 {
		return nil, nil, errors.New("Too many attachments")
	}
	if len(names) == 0 {
		return []fileEntry{}, nil, nil
	}
	files := []fileEntry{}
	var parts []mediaPart
	transcriptLeft := 4096
	seen := map[string]bool{}
	if pulse {
		select {
		case mediaSlots <- struct{}{}:
			defer func() { <-mediaSlots }()
		default:
			return nil, nil, errors.New("Media processing busy; retry")
		}
	}
	count := 0
	for _, n := range names {
		switch strings.ToLower(filepath.Ext(n)) {
		case ".png", ".jpg", ".jpeg":
			count++
		case ".mp4", ".mov", ".webm", ".mkv":
			count += 4
		}
	}
	if pulse && count > 8 {
		return nil, nil, errors.New("At most eight images or video frames per turn")
	}
	for _, n := range names {
		if !fileName(n) || seen[n] {
			return nil, nil, errors.New("Invalid or duplicate attachment")
		}
		seen[n] = true
		f, st, e := a.openFile(uid+"/"+chat, n)
		if e != nil {
			return nil, nil, errors.New("Attachment not available")
		}
		if st.Size() > maxFile {
			f.Close()
			return nil, nil, errors.New("Attachment too large")
		}
		files = append(files, fileEntry{n, st.Size()})
		if pulse {
			switch ext := strings.ToLower(filepath.Ext(n)); ext {
			case ".png", ".jpeg", ".jpg":
				data, x := raster(f, maxMediaRaw/max(1, count))
				e = x
				if e == nil {
					parts = append(parts, mediaPart{Type: "text", Text: "Image: " + n}, asImage(data))
				}
			case ".mov", ".mp4", ".mkv", ".webm":
				demux := "mov"
				if ext == ".mkv" || ext == ".webm" {
					demux = "matroska"
				}
				frames, x := storyboard(ctx, f, demux, 4*maxMediaRaw/count)
				e = x
				if e == nil {
					parts = append(parts, mediaPart{Type: "text", Text: "Storyboard: " + n})
					parts = append(parts, frames...)
				}
			case ".vtt", ".srt":
				// Explicit attachment only; no automatic reads of adjacent private files.
				var b []byte
				b, e = io.ReadAll(io.LimitReader(f, int64(transcriptLeft)))
				if e == nil && len(b) > 0 {
					transcriptLeft -= len(b)
					parts = append(parts, mediaPart{Type: "text", Text: "Attached transcript (" + n + ", first 4 KiB): " + strings.ToValidUTF8(string(b[:min(4096, len(b))]), "�")})
				}
			}
		}
		f.Close()
		if e != nil {
			return nil, nil, e
		}
	}
	return files, parts, nil
}
