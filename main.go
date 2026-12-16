package main

import (
	"context"
	"embed"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"strings"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

//go:embed dist
var assets embed.FS

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	dataDir := strings.TrimSpace(os.Getenv("YP_DATA"))
	if dataDir == "" {
		dataDir = "data"
	}
	app := &App{}
	if err := app.init(dataDir); err != nil {
		log.Fatalf("启动失败：%v", err)
	}
	log.Printf("YuPic %s 已加载数据目录 %s", Version, dataDir)
	if strings.TrimSpace(os.Getenv("YP_UPLOAD")) != "" {
		log.Printf("提示：检测到旧版 YP_UPLOAD 环境变量；Alpha.2 已改为后台“公开上传”开关，该变量将被忽略")
	}

	root, err := fs.Sub(assets, "dist")
	if err != nil {
		log.Fatal(err)
	}
	indexHTML, err := fs.ReadFile(root, "index.html")
	if err != nil {
		log.Fatal(err)
	}
	staticFS := http.FileServer(http.FS(root))

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")

		p := r.URL.Path
		if p == "/theme.js" {
			app.handleThemeJS(w, r)
			return
		}
		if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/i/") || strings.HasPrefix(p, "/t/") || strings.HasPrefix(p, "/branding/") {
			app.api(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		clean := strings.TrimPrefix(path.Clean("/"+p), "/")
		if clean == "" {
			serveIndex(w, r, indexHTML)
			return
		}
		if st, err := fs.Stat(root, clean); err == nil && !st.IsDir() {
			switch {
			case strings.HasPrefix(clean, "assets/"):
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			case strings.HasPrefix(clean, "icons/"):
				w.Header().Set("Cache-Control", "public, max-age=604800")
			default:
				w.Header().Set("Cache-Control", "no-cache")
			}
			staticFS.ServeHTTP(w, r)
			return
		}
		// SPA fallback for non-asset paths only.
		if strings.Contains(path.Base(clean), ".") {
			http.NotFound(w, r)
			return
		}
		serveIndex(w, r, indexHTML)
	})

	addr := strings.TrimSpace(os.Getenv("YP_ADDR"))
	if addr == "" {
		addr = "127.0.0.1:8097"
	}
	srv := &http.Server{
		Addr:              addr,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second,
		WriteTimeout:      180 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
		Handler:           handler,
	}

	stop := make(chan struct{})
	go janitor(app, stop)
	app.startBackupScheduler(stop)

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		close(stop)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	log.Printf("监听 %s", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	_ = app.db.Close()
}

func serveIndex(w http.ResponseWriter, r *http.Request, html []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(html)
	}
}

func janitor(app *App, stop <-chan struct{}) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			app.pruneJanitor()
			app.loginMu.Lock()
			now := time.Now()
			for k, lf := range app.loginFails {
				if now.Sub(lf.First) > time.Hour && now.After(lf.LockedUntil) {
					delete(app.loginFails, k)
				}
			}
			app.loginMu.Unlock()
		case <-stop:
			return
		}
	}
}
