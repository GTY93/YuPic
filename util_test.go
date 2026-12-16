package main

import (
	"database/sql"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClientIPTrustedProxyAndCloudflare(t *testing.T) {
	app := &App{
		trusted: parseTrustedProxies("127.0.0.1,10.0.0.0/8"),
		trustCF: true,
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("X-Forwarded-For", "198.51.100.9, 203.0.113.5")
	if got := app.clientIP(r).String(); got != "203.0.113.5" {
		t.Fatalf("trusted proxy chain: got %s", got)
	}
	r.Header.Set("CF-Connecting-IP", "192.0.2.77")
	if got := app.clientIP(r).String(); got != "192.0.2.77" {
		t.Fatalf("CF-Connecting-IP should win: got %s", got)
	}
	// Untrusted peer: proxy headers must be ignored completely.
	r2 := httptest.NewRequest("GET", "/", nil)
	r2.RemoteAddr = "198.51.100.200:12345"
	r2.Header.Set("X-Forwarded-For", "203.0.113.5")
	r2.Header.Set("CF-Connecting-IP", "192.0.2.77")
	r2.Header.Set("X-Real-IP", "192.0.2.88")
	if got := app.clientIP(r2).String(); got != "198.51.100.200" {
		t.Fatalf("untrusted peer must use remote addr: got %s", got)
	}
}

func TestUploadConcurrencyLimiter(t *testing.T) {
	app := &App{}
	app.settings = Settings{MaxConcurrency: 2}
	if !app.tryAcquireUpload(false) || !app.tryAcquireUpload(true) {
		t.Fatal("first two uploads should be accepted")
	}
	if app.tryAcquireUpload(false) {
		t.Fatal("third upload should be rejected at MaxConcurrency=2")
	}
	app.releaseUpload(true)
	if !app.tryAcquireUpload(false) {
		t.Fatal("slot should be reusable after release")
	}
	app.releaseUpload(false)
	app.releaseUpload(false)
	if app.active != 0 || app.activeAnon != 0 {
		t.Fatalf("counters not balanced: active=%d anon=%d", app.active, app.activeAnon)
	}
}

func TestAnonConcurrencyLimitReservesCapacity(t *testing.T) {
	app := &App{}
	app.settings = Settings{MaxConcurrency: 3}
	if !app.tryAcquireUpload(true) || !app.tryAcquireUpload(true) {
		t.Fatal("two anonymous slots should be available at MaxConcurrency=3")
	}
	if app.tryAcquireUpload(true) {
		t.Fatal("third anonymous upload must be rejected (anonymous cap is 2)")
	}
	if !app.tryAcquireUpload(false) {
		t.Fatal("admin/token upload must still get the reserved third slot")
	}
	if app.tryAcquireUpload(false) {
		t.Fatal("total concurrency must not exceed MaxConcurrency")
	}
	app.releaseUpload(true)
	app.releaseUpload(true)
	app.releaseUpload(false)
	if app.active != 0 || app.activeAnon != 0 {
		t.Fatalf("counters not balanced: active=%d anon=%d", app.active, app.activeAnon)
	}
}

func TestQuotaReservationCommitIsAtomic(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE usage_log(id INTEGER PRIMARY KEY AUTOINCREMENT, ip TEXT NOT NULL, ts INTEGER NOT NULL, bytes INTEGER NOT NULL, anon INTEGER NOT NULL DEFAULT 1)`); err != nil {
		t.Fatal(err)
	}
	app := &App{db: db, quotaReservations: map[uint64]quotaReservation{}}

	id1, reason := app.reserveAnonQuota("198.51.100.1", 80, 100, 150)
	if reason != "" {
		t.Fatalf("first reservation rejected: %s", reason)
	}
	if _, reason := app.reserveAnonQuota("198.51.100.2", 80, 100, 150); reason != "site" {
		t.Fatalf("second reservation should hit site limit, got %q", reason)
	}
	if reason := app.commitAnonQuota(id1, 70, 100, 150); reason != "" {
		t.Fatalf("first commit failed: %s", reason)
	}
	// Site now has 70 used; a second 80-byte reservation fits exactly (150).
	id2, reason := app.reserveAnonQuota("198.51.100.2", 80, 100, 150)
	if reason != "" {
		t.Fatalf("second reservation should fit after first commit: %s", reason)
	}
	// Actual output is larger than reserved: the final atomic check must reject.
	if reason := app.commitAnonQuota(id2, 81, 100, 150); reason != "site" {
		t.Fatalf("oversized actual output should hit site limit, got %q", reason)
	}
	if used := app.usageSince("", startOfDay().UnixMilli(), true); used != 70 {
		t.Fatalf("usage log must only contain committed bytes, got %d", used)
	}
	if len(app.quotaReservations) != 0 {
		t.Fatalf("reservations leaked: %d", len(app.quotaReservations))
	}
}

func TestRestoreIsolationRejectsDataRequests(t *testing.T) {
	app := &App{startedAt: time.Now()}
	app.restoring.Store(true)
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/list"},
		{"GET", "/i/abcdef123456"},
		{"GET", "/t/abcdef123456"},
		{"POST", "/api/upload"},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, tc.path, nil)
		app.api(w, r)
		if w.Code != 503 {
			t.Fatalf("%s %s during restore: got %d, want 503", tc.method, tc.path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	app.api(w, httptest.NewRequest("GET", "/api/health", nil))
	if w.Code != 200 {
		t.Fatalf("health during restore: got %d, want 200", w.Code)
	}
}
