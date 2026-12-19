// Canonical, credential-free source bundles. The caller selected the commit;
// the worker verifies the bundle digest before an unprivileged command runs.
package sandbox

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxCloneZIP   = 8 << 20
	maxCloneSize  = 20 << 20
	maxCloneFiles = 3000
	maxCloneNodes = 7500
	// A tmpfs small file still consumes a page. Leave at least 4MiB for outputs.
	maxInputPagesBytes = 28 << 20
)

type CloneReceipt struct {
	SHA256 string `json:"sha256"`
	Commit string `json:"commit"`
	Files  int    `json:"files"`
	Bytes  int    `json:"bytes"`
}

type Clone struct {
	CloneReceipt
	Archive []byte `json:"archive"`
}

var commitID = regexp.MustCompile(`^[a-f0-9]{40}$`)

func clonePathOK(name string) bool {
	parts := strings.Split(name, "/")
	if len(name) > 512 || len(parts) > 32 || !utf8.ValidString(name) {
		return false
	}
	for _, s := range parts {
		if s == "" || len(s) > 255 || strings.TrimSpace(s) != s || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.ContainsAny(s, "\\:") {
			return false
		}
		for _, c := range s {
			if unicode.IsControl(c) || unicode.In(c, unicode.Cf) {
				return false
			}
		}
		s = strings.ToLower(s)
		switch s {
		case "secrets", "secret", "ssh", "private-keys", "passwd", "shadow", "password", "passwords", "tokens":
			return false
		}
		switch path.Ext(s) {
		case ".pem", ".key", ".p12", ".pfx", ".jks", ".kdbx", ".sqlite", ".db", ".env":
			return false
		}
		if strings.Contains(s, "credentials") || strings.Contains(s, "keystore") {
			return false
		}
		for _, prefix := range []string{"id_rsa", "id_ed25519", "secret.", "secrets.", "passwords.", "access_token.", "tokens."} {
			if strings.HasPrefix(s, prefix) {
				return false
			}
		}
	}
	return true
}
func inputPages(n int) int { return (n + 4095) / 4096 * 4096 }

func validateClone(c *Clone, top, sources []File) error {
	if c == nil {
		return nil
	}
	bad := errors.New("invalid or oversized repository bundle")
	if len(c.Archive) == 0 || len(c.Archive) > maxCloneZIP || c.Files < 0 || c.Files > maxCloneFiles || c.Bytes < 0 || c.Bytes > maxCloneSize || !commitID.MatchString(c.Commit) {
		return bad
	}
	digest := sha256.Sum256(c.Archive)
	if c.SHA256 != hex.EncodeToString(digest[:]) {
		return bad
	}
	data, pages := 0, 0
	for _, group := range [][]File{top, sources} {
		for _, f := range group {
			if strings.SplitN(f.Name, "/", 2)[0] == "repo" {
				return errors.New("repository bundle conflicts with existing repo input")
			}
			data += len(f.Data)
			pages += inputPages(len(f.Data))
		}
	}
	if data+c.Bytes > maxTotal {
		return errors.New("combined sandbox input budget exceeded")
	}
	z, err := zip.NewReader(bytes.NewReader(c.Archive), int64(len(c.Archive)))
	if err != nil || len(z.File) != c.Files {
		return bad
	}
	regular, dirs := map[string]bool{}, map[string]bool{}
	total := 0
	for _, f := range z.File {
		if !clonePathOK(f.Name) || regular[f.Name] || dirs[f.Name] || !f.Mode().IsRegular() || f.Flags&1 != 0 || (f.Method != zip.Store && f.Method != zip.Deflate) || f.UncompressedSize64 > uint64(c.Bytes-total) {
			return bad
		}
		regular[f.Name] = true
		for p := path.Dir(f.Name); p != "."; p = path.Dir(p) {
			if regular[p] {
				return bad
			}
			dirs[p] = true
		}
		if len(regular)+len(dirs) > maxCloneNodes {
			return bad
		}
		n := int(f.UncompressedSize64)
		total += n
		pages += inputPages(n)
		if pages > maxInputPagesBytes {
			return errors.New("combined sandbox input page budget exceeded")
		}
		rd, e := f.Open()
		if e != nil {
			return bad
		}
		got, e := io.Copy(io.Discard, io.LimitReader(rd, int64(n)+1))
		closeErr := rd.Close()
		if e != nil || closeErr != nil || got != int64(n) {
			return bad
		}
	}
	if total != c.Bytes {
		return bad
	}
	return nil
}
