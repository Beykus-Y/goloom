// Package sandbox serves human-confirmed, offline workspace scripts. The API
// server does not have a Docker socket; only this separately configured broker does.
package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxFiles  = 50
	maxFile   = 12 << 20
	maxTotal  = 24 << 20
	maxSource = 32 << 10
	maxOutput = 24 << 10
)

var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

type Request struct {
	User    string `json:"user_id"`
	Chat    string `json:"chat_id"`
	Tool    string `json:"tool"`
	Source  string `json:"source"`
	Sources []File `json:"sources,omitempty"`
	Clone   *Clone `json:"clone,omitempty"`
}
type File struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}
type Input struct {
	Tool    string `json:"tool"`
	Source  string `json:"source"`
	Files   []File `json:"files"`
	Sources []File `json:"sources,omitempty"`
	Clone   *Clone `json:"clone,omitempty"`
}
type FileInfo struct {
	Name string `json:"name"`
	Size int    `json:"size"`
}
type Result struct {
	Stdout        string        `json:"stdout"`
	Stderr        string        `json:"stderr"`
	ExitCode      int           `json:"exit_code"`
	Truncated     bool          `json:"truncated"`
	Files         []File        `json:"files,omitempty"`
	Changed       []FileInfo    `json:"changed_files,omitempty"`
	SourcesLoaded int           `json:"source_files_loaded,omitempty"`
	CloneLoaded   *CloneReceipt `json:"clone_loaded,omitempty"`
}
type Runner interface {
	Run(context.Context, Input) (Result, error)
}
type Broker struct {
	root  *os.Root
	token [32]byte
	run   Runner
	slots chan struct{}
}

func New(root, token string, run Runner) (*Broker, error) {
	if !filepath.IsAbs(root) || len(token) < 32 || len(token) > 256 || strings.IndexFunc(token, func(r rune) bool { return r < 33 || r > 126 }) >= 0 || run == nil {
		return nil, errors.New("invalid broker settings")
	}
	x, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	return &Broker{x, sha256.Sum256([]byte("Bearer " + token)), run, make(chan struct{}, 1)}, nil
}
func (b *Broker) Close() error { return b.root.Close() }

func allowedName(n string) bool {
	if n == "" || len(n) > 180 || !utf8.ValidString(n) || strings.HasPrefix(n, ".") || strings.ContainsAny(n, "/\\:\x00") || strings.TrimSpace(n) != n {
		return false
	}
	for _, r := range n {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return false
		}
	}
	return true
}
func readInputs(root *os.Root) ([]File, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(maxFiles + 1)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(entries) > maxFiles {
		return nil, errors.New("too many files for sandbox")
	}
	out := make([]File, 0, len(entries))
	total := 0
	for _, entry := range entries {
		if !allowedName(entry.Name()) || !entry.Type().IsRegular() {
			continue
		}
		f, err := root.Open(entry.Name())
		if err != nil {
			return nil, err
		}
		st, e := f.Stat()
		if e != nil || !st.Mode().IsRegular() || st.Size() > maxFile {
			f.Close()
			return nil, errors.New("invalid or oversized sandbox input")
		}
		data, err := io.ReadAll(io.LimitReader(f, int64(maxFile)+1))
		f.Close()
		total += len(data)
		if err != nil || len(data) > maxFile || total > maxTotal {
			return nil, errors.New("sandbox input budget exceeded")
		}
		out = append(out, File{entry.Name(), data})
	}
	return out, nil
}

// Sources are untrusted bytes copied to the ephemeral runner, never read from a
// client-controlled host path or published back to the server by the broker.
func validSourceSelection(top, sources []File) bool {
	if len(sources) > 48 {
		return false
	}
	total, extra := 0, 0
	roots := map[string]bool{}
	used := map[string]bool{}
	for _, f := range top {
		total += len(f.Data)
		roots[f.Name] = true
	}
	for _, f := range sources {
		artifact := strings.HasPrefix(f.Name, "goloom-deps/") && strings.Count(f.Name, "/") == 1
		if len(f.Name) > 360 || (artifact && len(f.Data) > 1<<20) || (!artifact && (len(f.Data) > 256<<10 || !utf8.Valid(f.Data) || bytes.IndexByte(f.Data, 0) >= 0)) {
			return false
		}
		parts := strings.Split(f.Name, "/")
		if len(parts) < 2 || len(parts) > 8 || roots[parts[0]] || used[f.Name] {
			return false
		}
		for _, p := range parts {
			if len(p) > 96 || !allowedName(p) || strings.HasSuffix(p, ".") {
				return false
			}
		}
		used[f.Name] = true
		extra += len(f.Data)
	}
	for n := range used {
		parts := strings.Split(n, "/")
		for i := 1; i < len(parts); i++ {
			if used[strings.Join(parts[:i], "/")] {
				return false
			}
		}
	}
	return extra <= 4<<20 && total+extra <= maxTotal
}
func publish(root *os.Root, prior, result []File) error {
	if len(result) > maxFiles {
		return errors.New("too many sandbox outputs")
	}
	seen := map[string]bool{}
	total := 0
	for _, f := range result {
		total += len(f.Data)
		if !allowedName(f.Name) || seen[f.Name] || len(f.Data) > maxFile || total > maxTotal {
			return errors.New("invalid sandbox output")
		}
		seen[f.Name] = true
	}
	before := map[string][32]byte{}
	for _, f := range prior {
		before[f.Name] = sha256.Sum256(f.Data)
	}
	// The API serializes file operations with this request. Outside changes still
	// cannot overwrite newly created inputs or card files: check the old digest.
	for _, out := range result {
		hash := sha256.Sum256(out.Data)
		old, existed := before[out.Name]
		if existed && hash == old {
			continue
		}
		st, err := root.Lstat(out.Name)
		if existed {
			if err != nil || !st.Mode().IsRegular() || st.Size() > maxFile {
				return errors.New("workspace changed before publish")
			}
			orig, e := root.Open(out.Name)
			if e != nil {
				return e
			}
			data, e := io.ReadAll(io.LimitReader(orig, int64(maxFile)+1))
			orig.Close()
			if e != nil || len(data) > maxFile || sha256.Sum256(data) != old {
				return errors.New("workspace changed before publish")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return errors.New("workspace changed before publish")
		}
	}
	// Deleted files are not propagated. Combine retained + new/changed budgets.
	remaining := 0
	count := len(prior)
	for _, old := range prior {
		if !seen[old.Name] {
			remaining += len(old.Data)
		}
	}
	for _, out := range result {
		if _, ok := before[out.Name]; !ok {
			count++
		}
	}
	if remaining+total > maxTotal || count > maxFiles {
		return errors.New("combined sandbox output budget exceeded")
	}
	for _, out := range result {
		hash := sha256.Sum256(out.Data)
		old, existed := before[out.Name]
		if existed && hash == old {
			continue
		}
		var nonce [16]byte
		// Temporary name has a hidden prefix, never shown to the model or file UI.
		if _, err := rand.Read(nonce[:]); err != nil {
			return err
		}
		tmp := ".sandbox-" + hex.EncodeToString(nonce[:])
		f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(out.Data)
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err == nil {
			err = root.Rename(tmp, out.Name)
		}
		if err != nil {
			_ = root.Remove(tmp)
			return err
		}
	}
	return nil
}
func (b *Broker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	probe := r.Method == http.MethodGet && r.URL.Path == "/ready"
	if !probe && (r.Method != "POST" || r.URL.Path != "/run") {
		http.NotFound(w, r)
		return
	}
	got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	if subtle.ConstantTimeCompare(got[:], b.token[:]) != 1 {
		http.Error(w, "Unauthorized", 401)
		return
	}
	if probe {
		w.Header().Set("X-GoLoom-Sandbox", "offline-v1")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	select {
	case b.slots <- struct{}{}:
		defer func() { <-b.slots }()
	default:
		http.Error(w, "Sandbox busy", 429)
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 18<<20))
	dec.DisallowUnknownFields()
	var q Request
	if dec.Decode(&q) != nil || dec.Decode(&struct{}{}) != io.EOF || !idPattern.MatchString(q.User) || !idPattern.MatchString(q.Chat) || (q.Tool != "python_exec" && q.Tool != "bash_exec") || len(q.Source) == 0 || len(q.Source) > maxSource || strings.ContainsRune(q.Source, 0) {
		http.Error(w, "Invalid sandbox request", 400)
		return
	}
	accountInfo, err := b.root.Lstat(q.User)
	if err != nil || !accountInfo.IsDir() || accountInfo.Mode()&os.ModeSymlink != 0 {
		http.Error(w, "Workspace unavailable", http.StatusForbidden)
		return
	}
	account, err := b.root.OpenRoot(q.User)
	if err != nil {
		http.Error(w, "Workspace unavailable", http.StatusForbidden)
		return
	}
	defer account.Close()
	chatInfo, err := account.Lstat(q.Chat)
	if err != nil || !chatInfo.IsDir() || chatInfo.Mode()&os.ModeSymlink != 0 {
		http.Error(w, "Workspace unavailable", http.StatusForbidden)
		return
	}
	dir, err := account.OpenRoot(q.Chat)
	if err != nil {
		http.Error(w, "Workspace unavailable", 403)
		return
	}
	defer dir.Close()
	in, err := readInputs(dir)
	if err != nil {
		http.Error(w, "Workspace unavailable or exceeds the sandbox budget", 422)
		return
	}
	if !validSourceSelection(in, q.Sources) {
		http.Error(w, "Invalid sandbox source selection", 422)
		return
	}
	if err := validateClone(q.Clone, in, q.Sources); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 70*time.Second)
	defer cancel()
	res, err := b.run.Run(ctx, Input{Tool: q.Tool, Source: q.Source, Files: in, Sources: q.Sources, Clone: q.Clone})
	if err != nil || ctx.Err() != nil {
		http.Error(w, "Sandbox execution failed or expired", 502)
		return
	}
	if len(q.Sources) > 0 && res.SourcesLoaded != len(q.Sources) {
		// Older worker images silently discard the new input field.
		http.Error(w, "Pinned sandbox image did not load selected repository sources", http.StatusConflict)
		return
	}
	if q.Clone != nil && (res.CloneLoaded == nil || *res.CloneLoaded != q.Clone.CloneReceipt) {
		http.Error(w, "Pinned sandbox image did not verify the selected repository bundle", http.StatusConflict)
		return
	}
	if q.Clone == nil {
		res.CloneLoaded = nil
	} else {
		for _, f := range res.Files {
			if f.Name == "repo" {
				http.Error(w, "Reserved repository output", 422)
				return
			}
		}
	}
	res.SourcesLoaded = 0
	if len(res.Stdout) > maxOutput {
		res.Stdout = res.Stdout[:maxOutput]
		res.Truncated = true
	}
	// Only the broker reports published file paths, never the child.
	res.Changed = nil
	if len(res.Stderr) > maxOutput {
		res.Stderr = res.Stderr[:maxOutput]
		res.Truncated = true
	}
	if res.ExitCode == 0 {
		if publish(dir, in, res.Files) != nil {
			http.Error(w, "Sandbox output rejected", 422)
			return
		}
		before := map[string][32]byte{}
		for _, f := range in {
			before[f.Name] = sha256.Sum256(f.Data)
		}
		for _, f := range res.Files {
			old, exists := before[f.Name]
			if !exists || old != sha256.Sum256(f.Data) {
				res.Changed = append(res.Changed, FileInfo{f.Name, len(f.Data)})
			}
		}
	}
	res.Files = nil
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}
