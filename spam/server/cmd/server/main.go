// spam — a Threads-style social app. Accounts follow the super-chat model:
// no signup/login; a 32-byte seed lives on the user's device (24-word
// recovery phrase), derives an Ed25519 key, and every write is signed.
package main

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	dataDir := env("DATA_DIR", "./data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "avatars"), 0o755); err != nil {
		log.Fatal(err)
	}
	db, err := openDB(filepath.Join(dataDir, "spam.sqlite"))
	if err != nil {
		log.Fatal(err)
	}
	cfg := loadConfig()
	s := &Server{db: db, limiter: newLimiter(), nonces: newNonceCache(), dataDir: dataDir, cfg: cfg, fed: newFedClient(cfg.AllowPrivate)}
	if cfg.Federation {
		log.Printf("federation on as %s (poll every %s)", cfg.Host, cfg.PollEvery)
		go s.pollLoop()
		go s.deliverLoop()
	}

	mux := http.NewServeMux()
	s.routes(mux)

	static := env("STATIC_DIR", "./web/dist")
	fs := http.FileServer(http.Dir(static))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := filepath.Join(static, filepath.Clean("/"+r.URL.Path))
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			switch {
			case strings.HasPrefix(r.URL.Path, "/assets/"):
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			case r.URL.Path == "/sw.js" || r.URL.Path == "/manifest.webmanifest":
				// must revalidate every time so updates and new deploys reach installed apps
				w.Header().Set("Cache-Control", "no-cache")
			}
			if strings.HasSuffix(r.URL.Path, ".webmanifest") { // not in Go's built-in MIME table
				w.Header().Set("Content-Type", "application/manifest+json")
			}
			fs.ServeHTTP(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(static, "index.html")) // SPA fallback
	})

	addr := ":" + env("PORT", "8080")
	log.Printf("spam listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, securityHeaders(mux)))
}
