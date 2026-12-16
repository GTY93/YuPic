package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/bcrypt"
	_ "golang.org/x/image/webp"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

//go:embed dist
var assets embed.FS
var db *sql.DB
var hashes = map[string][]byte{}
var lock sync.Mutex
var sessions = map[string]time.Time{}
var attempts = map[string]int{}
var slots = make(chan bool, 2)

func token() string {
	b := make([]byte, 18)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func fail(e error) {
	if e != nil {
		log.Fatal(e)
	}
}
func main() {
	for _, role := range []string{"admin", "upload"} {
		p := os.Getenv("YP_" + strings.ToUpper(role))
		if len(p) < 12 || p == os.Getenv("YP_ADMIN") && role == "upload" {
			log.Fatal("Set distinct YP_ADMIN and YP_UPLOAD passwords (12-72 bytes)")
		}
		h, e := bcrypt.GenerateFromPassword([]byte(p), 11)
		fail(e)
		hashes[role] = h
	}
	fail(os.MkdirAll("data", 0700))
	var e error
	db, e = sql.Open("sqlite3", "data/yupic.db?_busy_timeout=5000&_journal_mode=WAL")
	fail(e)
	db.SetMaxOpenConns(3)
	_, e = db.Exec("CREATE TABLE IF NOT EXISTS pics(id TEXT PRIMARY KEY,name TEXT,kind TEXT,stamp INTEGER,content BLOB)")
	fail(e)
	go func() {
		for now := range time.Tick(time.Minute) {
			lock.Lock()
			clear(attempts)
			for k, v := range sessions {
				if now.After(v) {
					delete(sessions, k)
				}
			}
			lock.Unlock()
		}
	}()
	root, _ := fs.Sub(assets, "dist")
	static := http.FileServer(http.FS(root))
	addr := os.Getenv("YP_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8097"
	}
	srv := http.Server{Addr: addr, ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 120 * time.Second, WriteTimeout: 150 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/i/") {
			api(w, r)
			return
		}
		static.ServeHTTP(w, r)
	})}
	log.Fatal(srv.ListenAndServe())
}
func api(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	errout := func(n int) { http.Error(w, http.StatusText(n), n) }
	send := func(x any) { w.Header().Set("Content-Type", "application/json"); json.NewEncoder(w).Encode(x) }
	if path == "/api/health" {
		send(map[string]any{"ok": true, "version": "1.0.0-alpha.1.1"})
		return
	}
	if strings.HasPrefix(path, "/i/") {
		var data []byte
		var kind string
		if db.QueryRow("SELECT kind,content FROM pics WHERE id=?", path[3:]).Scan(&kind, &data) != nil {
			errout(404)
			return
		}
		w.Header().Set("Content-Type", "image/"+kind)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", fmt.Sprintf("\"%x\"", sha256.Sum256(data)))
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
		return
	}
	if r.Method != "POST" || r.Header.Get("X-YuPic") != "1" {
		errout(403)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 21<<20)
	cookie := func(role string) string {
		c, _ := r.Cookie("yp" + role)
		if c == nil {
			return ""
		}
		return role + c.Value
	}
	lock.Lock()
	admin := time.Now().Before(sessions[cookie("admin")])
	upload := admin || time.Now().Before(sessions[cookie("upload")])
	lock.Unlock()
	switch path {
	case "/api/login":
		role := r.URL.Query().Get("role")
		if hashes[role] == nil {
			errout(400)
			return
		}
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		lock.Lock()
		attempts[ip]++
		n := attempts[ip]
		lock.Unlock()
		if n > 12 {
			errout(429)
			return
		}
		p, _ := io.ReadAll(io.LimitReader(r.Body, 73))
		if len(p) > 72 || bcrypt.CompareHashAndPassword(hashes[role], p) != nil {
			errout(401)
			return
		}
		k := token()
		lock.Lock()
		sessions[role+k] = time.Now().Add(12 * time.Hour)
		lock.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "yp" + role, Value: k, Path: "/api", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
		send(true)
		return
	case "/api/logout":
		lock.Lock()
		delete(sessions, cookie("admin"))
		delete(sessions, cookie("upload"))
		lock.Unlock()
		send(true)
		return
	case "/api/session":
		send(map[string]bool{"admin": admin, "upload": upload})
		return
	}
	if !admin && (path != "/api/upload" || !upload) {
		errout(401)
		return
	}
	id := r.URL.Query().Get("id")
	switch path {
	case "/api/list":
		rows, e := db.Query("SELECT id,name,length(content),stamp FROM pics ORDER BY stamp DESC")
		if e != nil {
			errout(500)
			return
		}
		defer rows.Close()
		out := []any{}
		for rows.Next() {
			var k, name string
			var size, stamp int64
			if rows.Scan(&k, &name, &size, &stamp) != nil {
				errout(500)
				return
			}
			out = append(out, map[string]any{"id": k, "name": name, "size": size, "stamp": stamp})
		}
		send(out)
	case "/api/delete":
		_, e := db.Exec("DELETE FROM pics WHERE id=?", id)
		if e != nil {
			errout(500)
			return
		}
		send(true)
	case "/api/upload", "/api/replace":
		select {
		case slots <- true:
			defer func() { <-slots }()
		default:
			errout(429)
			return
		}
		f, h, e := r.FormFile("image")
		if e != nil {
			errout(400)
			return
		}
		defer f.Close()
		if h.Size > 20<<20 {
			errout(413)
			return
		}
		b, e := io.ReadAll(f)
		if e != nil {
			errout(400)
			return
		}
		c, kind, e := image.DecodeConfig(bytes.NewReader(b))
		if e != nil || c.Width < 1 || c.Height < 1 || c.Width > 24000000/c.Height {
			errout(415)
			return
		}
		if _, _, e = image.Decode(bytes.NewReader(b)); e != nil {
			errout(415)
			return
		}
		if path == "/api/upload" {
			id = token()
			_, e = db.Exec("INSERT INTO pics VALUES(?,?,?,?,?)", id, h.Filename, kind, time.Now().UnixMilli(), b)
		} else {
			var res sql.Result
			res, e = db.Exec("UPDATE pics SET name=?,kind=?,stamp=?,content=? WHERE id=?", h.Filename, kind, time.Now().UnixMilli(), b, id)
			if e == nil {
				if n, _ := res.RowsAffected(); n == 0 {
					errout(404)
					return
				}
			}
		}
		if e != nil {
			errout(500)
			return
		}
		send(map[string]string{"id": id, "name": h.Filename})
	default:
		errout(404)
	}
}
