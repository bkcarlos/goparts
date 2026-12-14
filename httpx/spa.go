package httpx

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

// SPAConfig configures SPAHandler. Zero values select the defaults shown.
type SPAConfig struct {
	// Index is the entry document, default "index.html".
	Index string
	// ImmutablePrefixes are path prefixes (relative to the FS root) whose files
	// are content-hashed build output and get a one-year immutable cache.
	// Default {"assets/"}.
	ImmutablePrefixes []string
	// NoFallbackPrefixes never fall back to the index, so unknown API paths
	// return a real 404 instead of HTML, e.g. {"api/", "healthz"}.
	NoFallbackPrefixes []string
}

const maxSPAFileBytes = 32 << 20

// SPAHandler serves an embedded or on-disk single-page app from fsys (use
// fs.Sub to select the dist directory):
//
//   - existing files are served with ETag and Range support; files under
//     ImmutablePrefixes get "public, max-age=31536000, immutable", everything else
//     (including the index) gets "no-cache" so deployments take effect at once;
//   - extensionless unknown paths fall back to the index (History API routing);
//   - unknown paths that look like files (have an extension), and paths under
//     NoFallbackPrefixes, return 404 rather than HTML;
//   - only GET and HEAD are accepted.
func SPAHandler(fsys fs.FS, cfg SPAConfig) http.Handler {
	if cfg.Index == "" {
		cfg.Index = "index.html"
	}
	if cfg.ImmutablePrefixes == nil {
		cfg.ImmutablePrefixes = []string{"assets/"}
	}
	h := &spa{fsys: fsys, cfg: cfg}
	return h
}

type spa struct {
	fsys  fs.FS
	cfg   SPAConfig
	etags sync.Map // path -> string
}

func (s *spa) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = s.cfg.Index
	}
	if !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}
	if s.serve(w, r, name) {
		return
	}
	if hasPrefix(name, s.cfg.NoFallbackPrefixes) || path.Ext(name) != "" {
		http.NotFound(w, r)
		return
	}
	if !s.serve(w, r, s.cfg.Index) {
		http.NotFound(w, r)
	}
}

func hasPrefix(name string, prefixes []string) bool {
	for _, p := range prefixes {
		p = strings.TrimPrefix(p, "/")
		if p != "" && (name == strings.TrimSuffix(p, "/") || strings.HasPrefix(name, p)) {
			return true
		}
	}
	return false
}

// serve writes the file and reports whether it existed as a regular file.
func (s *spa) serve(w http.ResponseWriter, r *http.Request, name string) bool {
	f, err := s.fsys.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return false
	}
	var rs io.ReadSeeker
	if seeker, ok := f.(io.ReadSeeker); ok {
		rs = seeker
	} else {
		if info.Size() > maxSPAFileBytes {
			http.Error(w, "file too large", http.StatusInternalServerError)
			return true
		}
		data, err := io.ReadAll(io.LimitReader(f, maxSPAFileBytes+1))
		if err != nil {
			return false
		}
		rs = bytes.NewReader(data)
	}
	h := w.Header()
	if hasPrefix(name, s.cfg.ImmutablePrefixes) {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	if tag := s.etag(name, rs, info.ModTime()); tag != "" {
		h.Set("Etag", tag)
	}
	http.ServeContent(w, r, name, info.ModTime(), rs)
	return true
}

// etag hashes content once per path (embed.FS has no modification times).
func (s *spa) etag(name string, rs io.ReadSeeker, mod time.Time) string {
	if !mod.IsZero() {
		return "" // real mtimes: ServeContent's Last-Modified validation suffices
	}
	if v, ok := s.etags.Load(name); ok {
		return v.(string)
	}
	hash := sha256.New()
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return ""
	}
	if _, err := io.Copy(hash, rs); err != nil {
		return ""
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return ""
	}
	tag := `"` + hex.EncodeToString(hash.Sum(nil))[:32] + `"`
	s.etags.Store(name, tag)
	return tag
}
