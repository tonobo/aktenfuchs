package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

const (
	indexFile = "index.html"
	wellKnown = "/.well-known"
	// consentPage asks whether an app may read the documents. No page may show
	// it in a frame, and its address is nobody's business.
	consentPage = "/mcp/connect"
)

// spa serves the built user interface. Paths that are no file get index.html,
// so that links into the application work. Vite puts a hash into the names
// below assets/, so these never change.
func spa(files fs.FS) http.Handler {
	etags := map[string]string{}
	_ = fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && path.Base(name) != ".gitkeep" {
			if b, err := fs.ReadFile(files, name); err == nil {
				sum := sha256.Sum256(b)
				etags[name] = `"` + hex.EncodeToString(sum[:12]) + `"`
			}
		}
		return nil
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Programs look for descriptions here and must not take a page for one.
		if p := path.Clean("/" + r.URL.Path); p == wellKnown || strings.HasPrefix(p, wellKnown+"/") {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		h := w.Header()
		if "/"+name == consentPage {
			h.Set("Content-Security-Policy", strings.Replace(contentSecurityPolicy, "frame-ancestors 'self'", "frame-ancestors 'none'", 1))
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "no-referrer")
		}
		switch _, ok := etags[name]; {
		case ok && strings.HasPrefix(name, "assets/"):
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		case strings.HasPrefix(name, "assets/"):
			http.NotFound(w, r) // an old page asks for a file of an old build
			return
		default:
			if !ok {
				name = indexFile
			}
			h.Set("Cache-Control", "no-cache")
		}
		if etags[name] == "" {
			http.Error(w, "The user interface is not part of this build. Run: npm --prefix web run build", http.StatusNotFound)
			return
		}
		if strings.HasSuffix(name, ".webmanifest") {
			h.Set("Content-Type", "application/manifest+json")
		}
		h.Set("ETag", etags[name])
		b, err := fs.ReadFile(files, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		// Not ServeFileFS: it redirects index.html to the directory.
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
	})
}
