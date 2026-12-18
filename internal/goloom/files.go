package goloom

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxFile = 20 << 20
const maxWorkspace = 100 << 20
const maxFiles = 50

type fileEntry struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

func fileName(n string) bool {
	if n == "" || n == "." || n == ".." || len(n) > 180 || !utf8.ValidString(n) || strings.HasPrefix(n, ".") || strings.ContainsAny(n, "/\\:\x00") || strings.TrimSpace(n) != n {
		return false
	}
	for _, r := range n {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return false
		}
	}
	return true
}
func (a *App) fileEntries(dir string) ([]fileEntry, error) {
	f, e := a.workspace.Open(dir)
	if errors.Is(e, os.ErrNotExist) {
		return []fileEntry{}, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	entries, e := f.ReadDir(maxFiles + 1)
	if e != nil && e != io.EOF {
		return nil, e
	}
	out := []fileEntry{}
	for _, p := range entries {
		if !fileName(p.Name()) || !p.Type().IsRegular() {
			continue
		}
		v, e := p.Info()
		if e != nil {
			return nil, e
		}
		out = append(out, fileEntry{p.Name(), v.Size()})
	}
	return out, nil
}
func (a *App) files(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	unlock := a.lockWorkspace(chat)
	defer unlock()
	out, e := a.fileEntries(u.ID + "/" + chat)
	if e != nil {
		fail(w, 500, "Could not list files")
		return
	}
	reply(w, 200, out)
}
func (a *App) writeWorkspace(dir, name string, reader io.Reader, overwrite bool) (fileEntry, error) {
	var out fileEntry
	if !fileName(name) {
		return out, errors.New("Invalid file name")
	}
	entries, e := a.fileEntries(dir)
	if e != nil {
		return out, errors.New("Could not inspect workspace")
	}
	var used int64
	var existing bool
	for _, f := range entries {
		if f.Name == name {
			existing = true
			if !overwrite {
				return out, errors.New("File already exists")
			}
			continue
		}
		used += f.Size
	}
	if !existing && len(entries) >= maxFiles || used >= maxWorkspace {
		return out, errors.New("Workspace limit reached")
	}
	limit := int64(maxFile)
	if maxWorkspace-used < limit {
		limit = maxWorkspace - used
	}
	if e = a.workspace.MkdirAll(dir, 0700); e != nil {
		return out, errors.New("Could not open workspace")
	}
	tmp := path.Join(dir, ".upload-"+id())
	f, e := a.workspace.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if e != nil {
		return out, errors.New("Could not save file")
	}
	defer a.workspace.Remove(tmp)
	n, e := io.Copy(f, io.LimitReader(reader, limit+1))
	closeErr := f.Close()
	if e != nil || closeErr != nil {
		return out, errors.New("Could not write file")
	}
	if n > limit {
		return out, errors.New("File or workspace size limit reached")
	}
	if e = a.workspace.Rename(tmp, path.Join(dir, name)); e != nil {
		return out, errors.New("Could not finalize file")
	}
	return fileEntry{name, n}, nil
}
func (a *App) upload(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFile+(64<<10))
	reader, e := r.MultipartReader()
	if e != nil {
		fail(w, 415, "Expected a multipart file")
		return
	}
	p, e := reader.NextPart()
	if e != nil || p.FormName() != "file" || p.FileName() == "" {
		fail(w, 400, "Expected a file field")
		return
	}
	defer p.Close()
	unlock := a.lockWorkspace(chat)
	defer unlock()
	out, e := a.writeWorkspace(u.ID+"/"+chat, p.FileName(), p, r.URL.Query().Get("replace") == "1")
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	reply(w, 201, out)
}
func (a *App) openFile(dir, name string) (*os.File, os.FileInfo, error) {
	if !fileName(name) {
		return nil, nil, errors.New("Invalid file name")
	}
	p := path.Join(dir, name)
	l, e := a.workspace.Lstat(p)
	if e != nil || !l.Mode().IsRegular() {
		return nil, nil, errors.New("Not a regular file")
	}
	f, e := a.workspace.Open(p)
	if e != nil {
		return nil, nil, e
	}
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, nil, errors.New("Not a regular file")
	}
	return f, st, nil
}
func (a *App) download(w http.ResponseWriter, r *http.Request, u user) {
	chat, ok := a.ownsChat(w, r, u)
	if !ok {
		return
	}
	name := r.PathValue("name")
	unlock := a.lockWorkspace(chat)
	f, st, e := a.openFile(u.ID+"/"+chat, name)
	unlock()
	if e != nil {
		fail(w, 404, "File not found")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	http.ServeContent(w, r, name, st.ModTime(), f)
}
