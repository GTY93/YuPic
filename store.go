package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type Settings struct {
	SiteName            string   `json:"siteName"`
	SiteSubtitle        string   `json:"siteSubtitle"`
	SiteLogo            string   `json:"siteLogo"`
	SiteIcon            string   `json:"siteIcon"`
	FooterText          string   `json:"footerText"`
	DefaultTheme        string   `json:"defaultTheme"`
	PublicUpload        bool     `json:"publicUpload"`
	UploadClosedMessage string   `json:"uploadClosedMessage"`
	MaxSizeMB           int      `json:"maxSizeMB"`
	MaxFiles            int      `json:"maxFiles"`
	MaxConcurrency      int      `json:"maxConcurrency"`
	IPPerMinute         int      `json:"ipPerMinute"`
	IPDailyMB           int      `json:"ipDailyMB"`
	SiteDailyMB         int      `json:"siteDailyMB"`
	MaxPixelsMP         int      `json:"maxPixelsMP"`
	MinFreeMB           int      `json:"minFreeMB"`
	AllowedFormats      []string `json:"allowedFormats"`
	AutoCompress        bool     `json:"autoCompress"`
	CompressQuality     int      `json:"compressQuality"`
	AutoWebP            bool     `json:"autoWebP"`
	MaxWidth            int      `json:"maxWidth"`
	HEICConvert         bool     `json:"heicConvert"`
	SessionHours        int      `json:"sessionHours"`
	RememberDays        int      `json:"rememberDays"`
	DefaultStorage      string   `json:"defaultStorage"`
	R2AccountID         string   `json:"r2AccountId"`
	R2AccessKeyID       string   `json:"r2AccessKeyId"`
	R2SecretKeyEnc      string   `json:"r2SecretKeyEnc,omitempty"`
	R2Bucket            string   `json:"r2Bucket"`
	R2Endpoint          string   `json:"r2Endpoint"`
	R2PublicDomain      string   `json:"r2PublicDomain"`
	R2Prefix            string   `json:"r2Prefix"`
	BackupEnabled       bool     `json:"backupEnabled"`
	BackupIntervalHours int      `json:"backupIntervalHours"`
	BackupKeep          int      `json:"backupKeep"`
}

func defaultSettings() Settings {
	return Settings{
		SiteName:            "YuPic",
		SiteSubtitle:        "宇见图床",
		SiteLogo:            "/icons/logo.png",
		SiteIcon:            "/icons/favicon.ico",
		FooterText:          "© 2026 YuPic · 宇见图床",
		DefaultTheme:        "system",
		PublicUpload:        true,
		UploadClosedMessage: "当前已关闭公开上传，暂不接受新图片。",
		MaxSizeMB:           20,
		MaxFiles:            30,
		MaxConcurrency:      3,
		IPPerMinute:         10,
		IPDailyMB:           200,
		SiteDailyMB:         1024,
		MaxPixelsMP:         24,
		MinFreeMB:           1024,
		AllowedFormats:      []string{"jpg", "jpeg", "png", "gif", "webp", "heic", "heif", "avif"},
		AutoCompress:        false,
		CompressQuality:     85,
		AutoWebP:            false,
		MaxWidth:            0,
		HEICConvert:         true,
		SessionHours:        12,
		RememberDays:        30,
		DefaultStorage:      "local",
		R2Prefix:            "yupic",
		BackupEnabled:       false,
		BackupIntervalHours: 24,
		BackupKeep:          7,
	}
}

type Pic struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	Size           int64  `json:"size"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	Stamp          int64  `json:"stamp"`
	CreatedAt      int64  `json:"createdAt"`
	UpdatedAt      int64  `json:"updatedAt"`
	Path           string `json:"-"`
	ThumbPath      string `json:"-"`
	SHA256         string `json:"sha256"`
	Storage        string `json:"storage"`
	MetadataStatus string `json:"metadataStatus"`
}

type Admin struct {
	ID           int
	Username     string
	PasswordHash string
	UpdatedAt    int64
}

type Token struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Prefix     string `json:"prefix"`
	CreatedAt  int64  `json:"createdAt"`
	ExpiresAt  int64  `json:"expiresAt"`
	LastUsedAt int64  `json:"lastUsedAt"`
	Disabled   bool   `json:"disabled"`
	LastIP     string `json:"lastIp"`
}

type loginFail struct {
	Count       int
	First       time.Time
	LockedUntil time.Time
}

type App struct {
	dataDir string
	db      *sql.DB

	// mu guards file/storage mutations against backup and restore. Backup and
	// restore take the write lock; mutating handlers take the read lock.
	mu sync.RWMutex

	// dataMu isolates every HTTP data operation from a restore: normal data
	// requests hold RLock for their whole lifetime, while restore takes the
	// write lock after rejecting new requests via restoring.
	dataMu sync.RWMutex

	settingsMu sync.RWMutex
	settings   Settings

	trusted []*net.IPNet
	trustCF bool

	loginMu    sync.Mutex
	loginFails map[string]*loginFail

	minuteMu sync.Mutex
	minute   map[string][]time.Time

	uploadMu   sync.Mutex
	active     int
	activeAnon int

	// quotaMu serialises anonymous daily quota reservations, final checks and
	// usage-log inserts so concurrent uploads can never overshoot the limit.
	quotaMu           sync.Mutex
	quotaSeq          uint64
	quotaReservations map[uint64]quotaReservation

	secretKey []byte

	backupMu     sync.Mutex
	backupActive bool

	// restoring rejects new data operations while a restore is swapping files;
	// mu (write lock) waits for all in-flight data operations to finish first.
	restoring atomic.Bool

	httpClient *http.Client
	startedAt  time.Time
}

func (a *App) init(dataDir string) error {
	a.dataDir = dataDir
	a.startedAt = time.Now()
	if h, err := bcrypt.GenerateFromPassword([]byte("yupic-dummy-password-for-timing"), 12); err == nil {
		dummyBcryptHash = string(h)
	}
	a.loginFails = map[string]*loginFail{}
	a.minute = map[string][]time.Time{}
	a.quotaReservations = map[uint64]quotaReservation{}
	a.httpClient = &http.Client{Timeout: 60 * time.Second}
	a.trusted = parseTrustedProxies(os.Getenv("YP_TRUSTED_PROXIES"))
	a.trustCF = parseBool(os.Getenv("YP_TRUST_CLOUDFLARE"))
	for _, d := range []string{"", "uploads", "thumbnails", "backups", "temp", "branding"} {
		p := filepath.Join(dataDir, d)
		if err := os.MkdirAll(p, 0700); err != nil {
			return err
		}
	}
	if err := a.initSecretKey(); err != nil {
		return err
	}
	dsn := "file:" + filepath.Join(dataDir, "yupic.db") + "?_busy_timeout=8000&_journal_mode=WAL&_foreign_keys=on"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(4)
	a.db = db
	if err := a.prepareDatabase(); err != nil {
		return err
	}
	if err := a.loadSettings(); err != nil {
		return err
	}
	return nil
}

func (a *App) initSecretKey() error {
	p := filepath.Join(a.dataDir, "secret.key")
	if b, err := os.ReadFile(p); err == nil {
		if len(b) == 32 {
			a.secretKey = b
			return nil
		}
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	if err := os.WriteFile(p, key, 0600); err != nil {
		return err
	}
	a.secretKey = key
	return nil
}

func (a *App) encryptSecret(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	block, err := aes.NewCipher(a.secretKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := gcm.Seal(nil, nonce, []byte(plain), nil)
	return base64.StdEncoding.EncodeToString(append(nonce, ct...)), nil
}

func (a *App) decryptSecret(enc string) (string, error) {
	if enc == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(a.secretKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("invalid encrypted secret")
	}
	pt, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

func (a *App) loadSettings() error {
	s := defaultSettings()
	var raw string
	err := a.db.QueryRow(`SELECT value FROM settings WHERE key='config'`).Scan(&raw)
	if err == nil {
		if e := json.Unmarshal([]byte(raw), &s); e != nil {
			return fmt.Errorf("parse settings: %w", e)
		}
	} else if errors.Is(err, sql.ErrNoRows) {
		if e := a.persistSettings(s); e != nil {
			return e
		}
	} else {
		return err
	}
	if len(s.AllowedFormats) == 0 {
		s.AllowedFormats = defaultSettings().AllowedFormats
	}
	a.settingsMu.Lock()
	a.settings = s
	a.settingsMu.Unlock()
	return nil
}

func (a *App) persistSettings(s Settings) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(`INSERT INTO settings(key,value) VALUES('config',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(b))
	return err
}

func (a *App) getSettings() Settings {
	a.settingsMu.RLock()
	defer a.settingsMu.RUnlock()
	s := a.settings
	s.AllowedFormats = append([]string(nil), s.AllowedFormats...)
	return s
}

func (a *App) updateSettings(fn func(*Settings) error) error {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	next := a.settings
	next.AllowedFormats = append([]string(nil), a.settings.AllowedFormats...)
	if err := fn(&next); err != nil {
		return err
	}
	if err := validateSettings(&next); err != nil {
		return err
	}
	if err := a.persistSettings(next); err != nil {
		return err
	}
	a.settings = next
	return nil
}

func validateSettings(s *Settings) error {
	if strings.TrimSpace(s.SiteName) == "" || len([]rune(s.SiteName)) > 40 {
		return errors.New("网站名称需为 1-40 个字符")
	}
	if len([]rune(s.SiteSubtitle)) > 60 {
		return errors.New("网站副标题过长")
	}
	if len([]rune(s.FooterText)) > 120 {
		return errors.New("页脚版权过长")
	}
	if s.DefaultTheme != "system" && s.DefaultTheme != "light" && s.DefaultTheme != "dark" {
		return errors.New("默认主题无效")
	}
	if s.MaxSizeMB < 1 || s.MaxSizeMB > 200 {
		return errors.New("单张图片大小限制需在 1-200 MiB")
	}
	if s.MaxFiles < 1 || s.MaxFiles > 100 {
		return errors.New("单次上传数量需在 1-100")
	}
	if s.MaxConcurrency < 1 || s.MaxConcurrency > 20 {
		return errors.New("上传并发数需在 1-20")
	}
	if s.IPPerMinute < 1 || s.IPPerMinute > 1000 {
		return errors.New("每 IP 每分钟上传数量需在 1-1000")
	}
	if s.IPDailyMB < 1 || s.IPDailyMB > 102400 {
		return errors.New("每 IP 每日容量需在 1-102400 MiB")
	}
	if s.SiteDailyMB < 1 || s.SiteDailyMB > 1048576 {
		return errors.New("全站每日容量需在 1-1048576 MiB")
	}
	if s.MaxPixelsMP < 1 || s.MaxPixelsMP > 200 {
		return errors.New("最大图片像素需在 1-200 百万")
	}
	if s.MinFreeMB < 0 || s.MinFreeMB > 1048576 {
		return errors.New("最低剩余磁盘空间无效")
	}
	if s.CompressQuality < 1 || s.CompressQuality > 100 {
		return errors.New("压缩质量需在 1-100")
	}
	if s.MaxWidth < 0 || s.MaxWidth > 20000 {
		return errors.New("最大图片宽度需在 0-20000")
	}
	if s.SessionHours < 1 || s.SessionHours > 720 {
		return errors.New("登录有效期需在 1-720 小时")
	}
	if s.RememberDays < 1 || s.RememberDays > 365 {
		return errors.New("记住登录天数需在 1-365")
	}
	if s.DefaultStorage != "local" && s.DefaultStorage != "r2" {
		return errors.New("默认存储方式无效")
	}
	if s.BackupIntervalHours < 1 || s.BackupIntervalHours > 168 {
		return errors.New("备份间隔需在 1-168 小时")
	}
	if s.BackupKeep < 1 || s.BackupKeep > 100 {
		return errors.New("备份保留数量需在 1-100")
	}
	seen := map[string]bool{}
	clean := make([]string, 0, len(s.AllowedFormats))
	for _, f := range s.AllowedFormats {
		f = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(f, ".")))
		if f == "jpeg" {
			f = "jpg"
		}
		switch f {
		case "jpg", "png", "gif", "webp", "heic", "heif", "avif":
			if !seen[f] {
				seen[f] = true
				clean = append(clean, f)
			}
		case "svg":
			return errors.New("SVG 默认禁止上传，无法启用")
		default:
			return errors.New("不支持的图片格式设置：" + f)
		}
	}
	if len(clean) == 0 {
		return errors.New("至少需要启用一种图片格式")
	}
	s.AllowedFormats = clean
	if s.DefaultStorage == "r2" {
		if s.R2Bucket == "" || s.R2AccessKeyID == "" || s.R2SecretKeyEnc == "" || (s.R2AccountID == "" && s.R2Endpoint == "") {
			return errors.New("启用 R2 默认存储前请先完整配置并保存 R2 信息")
		}
	}
	return nil
}

func (a *App) maxPixels() int64 {
	return int64(a.getSettings().MaxPixelsMP) * 1_000_000
}

func (a *App) formatAllowed(kind string, s Settings) bool {
	ext := kind
	if kind == "jpeg" {
		ext = "jpg"
	}
	for _, f := range s.AllowedFormats {
		if f == ext || (f == "heic" && kind == "heif") || (f == "heif" && kind == "heic") {
			return true
		}
	}
	return false
}

func (a *App) prepareDatabase() error {
	var picsSQL string
	err := a.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='pics'`).Scan(&picsSQL)
	hasPics := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if hasPics && strings.Contains(strings.ToLower(picsSQL), "content") {
		if err := a.migrateLegacy(); err != nil {
			return err
		}
		return a.ensureAdmin()
	}
	if err := a.createSchema(); err != nil {
		return err
	}
	if !hasPics {
		if err := a.setMeta("schema_version", "2"); err != nil {
			return err
		}
	}
	if err := a.ensureAdmin(); err != nil {
		return err
	}
	return nil
}

func (a *App) createSchema() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS pics(
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			kind TEXT NOT NULL,
			size INTEGER NOT NULL,
			width INTEGER NOT NULL,
			height INTEGER NOT NULL,
			stamp INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL,
			path TEXT NOT NULL,
			thumb_path TEXT NOT NULL DEFAULT '',
			sha256 TEXT NOT NULL,
			storage TEXT NOT NULL DEFAULT 'local',
			metadata_status TEXT NOT NULL DEFAULT 'clean'
		)`,
		`CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS admins(
			id INTEGER PRIMARY KEY CHECK(id=1),
			username TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS sessions(
			token_hash TEXT PRIMARY KEY,
			created_at INTEGER NOT NULL,
			expires_at INTEGER NOT NULL,
			ip TEXT NOT NULL DEFAULT '',
			user_agent TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS tokens(
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,
			prefix TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			expires_at INTEGER NOT NULL DEFAULT 0,
			last_used_at INTEGER NOT NULL DEFAULT 0,
			disabled INTEGER NOT NULL DEFAULT 0,
			last_ip TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS usage_log(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			ip TEXT NOT NULL,
			ts INTEGER NOT NULL,
			bytes INTEGER NOT NULL,
			anon INTEGER NOT NULL DEFAULT 1
		)`,
		`CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_pics_stamp ON pics(stamp DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_ts ON usage_log(ts)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_ip_ts ON usage_log(ip, ts)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_exp ON sessions(expires_at)`,
	}
	for _, s := range stmts {
		if _, err := a.db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) getMeta(key string) string {
	var v string
	_ = a.db.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	return v
}

func (a *App) setMeta(key, val string) error {
	_, err := a.db.Exec(`INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, val)
	return err
}

func (a *App) ensureAdmin() error {
	var n int
	if err := a.db.QueryRow(`SELECT count(*) FROM admins`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	pw := os.Getenv("YP_ADMIN")
	if pw == "" {
		return errors.New("首次启动需要设置 YP_ADMIN 环境变量以初始化管理员密码")
	}
	if len([]byte(pw)) > 72 {
		return errors.New("YP_ADMIN 不能超过 72 字节")
	}
	user := strings.TrimSpace(os.Getenv("YP_ADMIN_USER"))
	if user == "" {
		user = "admin"
	}
	if !usernameRe.MatchString(user) {
		return errors.New("YP_ADMIN_USER 需为 3-32 位字母、数字、点、下划线或连字符")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), 12)
	if err != nil {
		return err
	}
	if _, err := a.db.Exec(`INSERT INTO admins(id,username,password_hash,updated_at) VALUES(1,?,?,?)`, user, string(hash), nowMillis()); err != nil {
		return err
	}
	return a.setMeta("admin_initialized", "1")
}

func (a *App) getAdmin() (Admin, error) {
	var ad Admin
	err := a.db.QueryRow(`SELECT id,username,password_hash,updated_at FROM admins WHERE id=1`).Scan(&ad.ID, &ad.Username, &ad.PasswordHash, &ad.UpdatedAt)
	return ad, err
}

func (a *App) updateAdmin(username, hash string) error {
	_, err := a.db.Exec(`UPDATE admins SET username=?,password_hash=?,updated_at=? WHERE id=1`, username, hash, nowMillis())
	return err
}

func (a *App) queryPics(where string, args ...any) ([]Pic, error) {
	q := `SELECT id,name,kind,size,width,height,stamp,created_at,updated_at,path,thumb_path,sha256,storage,metadata_status FROM pics`
	if where != "" {
		q += " WHERE " + where
	}
	q += " ORDER BY stamp DESC, created_at DESC"
	rows, err := a.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Pic
	for rows.Next() {
		var p Pic
		if err := rows.Scan(&p.ID, &p.Name, &p.Kind, &p.Size, &p.Width, &p.Height, &p.Stamp, &p.CreatedAt, &p.UpdatedAt, &p.Path, &p.ThumbPath, &p.SHA256, &p.Storage, &p.MetadataStatus); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (a *App) getPic(id string) (Pic, error) {
	var p Pic
	err := a.db.QueryRow(`SELECT id,name,kind,size,width,height,stamp,created_at,updated_at,path,thumb_path,sha256,storage,metadata_status FROM pics WHERE id=?`, id).
		Scan(&p.ID, &p.Name, &p.Kind, &p.Size, &p.Width, &p.Height, &p.Stamp, &p.CreatedAt, &p.UpdatedAt, &p.Path, &p.ThumbPath, &p.SHA256, &p.Storage, &p.MetadataStatus)
	return p, err
}

func (a *App) insertPic(p Pic) error {
	_, err := a.db.Exec(`INSERT INTO pics(id,name,kind,size,width,height,stamp,created_at,updated_at,path,thumb_path,sha256,storage,metadata_status)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.ID, p.Name, p.Kind, p.Size, p.Width, p.Height, p.Stamp, p.CreatedAt, p.UpdatedAt, p.Path, p.ThumbPath, p.SHA256, p.Storage, p.MetadataStatus)
	return err
}

func (a *App) updatePicContent(p Pic) error {
	_, err := a.db.Exec(`UPDATE pics SET name=?,kind=?,size=?,width=?,height=?,stamp=?,updated_at=?,path=?,thumb_path=?,sha256=?,storage=?,metadata_status=? WHERE id=?`,
		p.Name, p.Kind, p.Size, p.Width, p.Height, p.Stamp, p.UpdatedAt, p.Path, p.ThumbPath, p.SHA256, p.Storage, p.MetadataStatus, p.ID)
	return err
}

func (a *App) updatePicStatus(id, status string, updatedAt int64) error {
	_, err := a.db.Exec(`UPDATE pics SET metadata_status=?,updated_at=? WHERE id=?`, status, updatedAt, id)
	return err
}

func (a *App) deletePicRow(id string) error {
	_, err := a.db.Exec(`DELETE FROM pics WHERE id=?`, id)
	return err
}

func (a *App) countPics() (int, error) {
	var n int
	err := a.db.QueryRow(`SELECT count(*) FROM pics`).Scan(&n)
	return n, err
}

// Sessions

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func (a *App) createSession(w http.ResponseWriter, r *http.Request, remember bool) error {
	s := a.getSettings()
	ttl := time.Duration(s.SessionHours) * time.Hour
	if remember {
		ttl = time.Duration(s.RememberDays) * 24 * time.Hour
	}
	raw := randomHex(32)
	now := time.Now()
	exp := now.Add(ttl)
	ip := a.clientIP(r).String()
	if _, err := a.db.Exec(`INSERT INTO sessions(token_hash,created_at,expires_at,ip,user_agent) VALUES(?,?,?,?,?)`,
		hashToken(raw), now.Unix(), exp.Unix(), ip, truncate(r.UserAgent(), 200)); err != nil {
		return err
	}
	c := &http.Cookie{
		Name:     "yp_admin",
		Value:    raw,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   a.isHTTPS(r),
	}
	if remember {
		c.MaxAge = int(ttl.Seconds())
		c.Expires = exp
	}
	http.SetCookie(w, c)
	return nil
}

func (a *App) sessionToken(r *http.Request) (string, bool) {
	c, err := r.Cookie("yp_admin")
	if err != nil || len(c.Value) < 20 || len(c.Value) > 200 {
		return "", false
	}
	h := hashToken(c.Value)
	var exp int64
	if err := a.db.QueryRow(`SELECT expires_at FROM sessions WHERE token_hash=?`, h).Scan(&exp); err != nil {
		return "", false
	}
	if time.Now().Unix() >= exp {
		_, _ = a.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, h)
		return "", false
	}
	return h, true
}

func (a *App) isAdmin(r *http.Request) bool {
	_, ok := a.sessionToken(r)
	return ok
}

func (a *App) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     "yp_admin",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   a.isHTTPS(r),
	})
}

func (a *App) cleanupSessions() {
	_, _ = a.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().Unix())
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// Tokens

func (a *App) listTokens() ([]Token, error) {
	rows, err := a.db.Query(`SELECT id,name,prefix,created_at,expires_at,last_used_at,disabled,last_ip FROM tokens ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var t Token
		var dis int
		if err := rows.Scan(&t.ID, &t.Name, &t.Prefix, &t.CreatedAt, &t.ExpiresAt, &t.LastUsedAt, &dis, &t.LastIP); err != nil {
			return nil, err
		}
		t.Disabled = dis != 0
		out = append(out, t)
	}
	return out, rows.Err()
}

func (a *App) createToken(name string, expiresAt int64) (Token, string, error) {
	raw := "yp_" + randomHex(24)
	id := newID()
	prefix := raw[:11]
	now := nowMillis()
	_, err := a.db.Exec(`INSERT INTO tokens(id,name,token_hash,prefix,created_at,expires_at,disabled) VALUES(?,?,?,?,?,?,0)`,
		id, name, hashToken(raw), prefix, now, expiresAt)
	if err != nil {
		return Token{}, "", err
	}
	return Token{ID: id, Name: name, Prefix: prefix, CreatedAt: now, ExpiresAt: expiresAt}, raw, nil
}

func (a *App) authBearer(r *http.Request) (Token, bool) {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) < 8 || !strings.EqualFold(h[:7], "Bearer ") {
		return Token{}, false
	}
	raw := strings.TrimSpace(h[7:])
	if !strings.HasPrefix(raw, "yp_") || len(raw) > 128 {
		return Token{}, false
	}
	var t Token
	var dis int
	err := a.db.QueryRow(`SELECT id,name,prefix,created_at,expires_at,last_used_at,disabled,last_ip FROM tokens WHERE token_hash=?`, hashToken(raw)).
		Scan(&t.ID, &t.Name, &t.Prefix, &t.CreatedAt, &t.ExpiresAt, &t.LastUsedAt, &dis, &t.LastIP)
	if err != nil {
		// constant-ish work to avoid trivial timing differences
		_ = subtle.ConstantTimeCompare([]byte(hashToken(raw)), []byte(hashToken("none")))
		return Token{}, false
	}
	t.Disabled = dis != 0
	if t.Disabled {
		return Token{}, false
	}
	if t.ExpiresAt > 0 && time.Now().UnixMilli() >= t.ExpiresAt {
		return Token{}, false
	}
	return t, true
}

// Usage log

func (a *App) usageSince(ip string, sinceMs int64, anonOnly bool) int64 {
	var sum sql.NullInt64
	if ip != "" {
		_ = a.db.QueryRow(`SELECT COALESCE(SUM(bytes),0) FROM usage_log WHERE ip=? AND ts>=? AND anon=1`, ip, sinceMs).Scan(&sum)
	} else if anonOnly {
		_ = a.db.QueryRow(`SELECT COALESCE(SUM(bytes),0) FROM usage_log WHERE ts>=? AND anon=1`, sinceMs).Scan(&sum)
	} else {
		_ = a.db.QueryRow(`SELECT COALESCE(SUM(bytes),0) FROM usage_log WHERE ts>=?`, sinceMs).Scan(&sum)
	}
	return sum.Int64
}

func (a *App) logUsage(ip string, bytes int64, anon bool) {
	v := 0
	if anon {
		v = 1
	}
	_, _ = a.db.Exec(`INSERT INTO usage_log(ip,ts,bytes,anon) VALUES(?,?,?,?)`, ip, nowMillis(), bytes, v)
}

func startOfDay() time.Time {
	now := time.Now()
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, now.Location())
}

func (a *App) checkMinuteLimit(ip string, limit int) bool {
	if limit <= 0 {
		return true
	}
	a.minuteMu.Lock()
	defer a.minuteMu.Unlock()
	cut := time.Now().Add(-time.Minute)
	arr := a.minute[ip]
	keep := arr[:0]
	for _, t := range arr {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	if len(keep) >= limit {
		a.minute[ip] = keep
		return false
	}
	keep = append(keep, time.Now())
	a.minute[ip] = keep
	return true
}

func (a *App) pruneJanitor() {
	// Janitor DB/temp work must not overlap backup/restore swaps.
	a.mu.RLock()
	defer a.mu.RUnlock()
	cut := time.Now().Add(-72 * time.Hour).UnixMilli()
	_, _ = a.db.Exec(`DELETE FROM usage_log WHERE ts < ?`, cut)
	a.cleanupSessions()
	// Remove stale temp files older than 6h.
	tempDir := filepath.Join(a.dataDir, "temp")
	if entries, err := os.ReadDir(tempDir); err == nil {
		for _, e := range entries {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 6*time.Hour {
				_ = os.RemoveAll(filepath.Join(tempDir, e.Name()))
			}
		}
	}
	a.minuteMu.Lock()
	for k, arr := range a.minute {
		if len(arr) == 0 {
			delete(a.minute, k)
		}
	}
	a.minuteMu.Unlock()
}

// Upload concurrency limiter.

// anonConcurrencyLimit keeps at least half of the total upload slots available
// for authenticated admin/token uploads, so anonymous traffic can never occupy
// every processing slot. With MaxConcurrency=1 an anonymous upload may use the
// single slot; with 2 it gets 1; with 3 it gets 2.
func anonConcurrencyLimit(max int) int {
	if max < 1 {
		return 1
	}
	if max == 1 {
		return 1
	}
	limit := (max + 1) / 2
	if limit >= max {
		limit = max - 1
	}
	return limit
}

func (a *App) tryAcquireUpload(anon bool) bool {
	a.uploadMu.Lock()
	defer a.uploadMu.Unlock()
	s := a.getSettings()
	max := s.MaxConcurrency
	if max < 1 {
		max = 1
	}
	if a.active >= max {
		return false
	}
	if anon && a.activeAnon >= anonConcurrencyLimit(max) {
		return false
	}
	a.active++
	if anon {
		a.activeAnon++
	}
	return true
}

func (a *App) releaseUpload(anon bool) {
	a.uploadMu.Lock()
	if a.active > 0 {
		a.active--
	}
	if anon && a.activeAnon > 0 {
		a.activeAnon--
	}
	a.uploadMu.Unlock()
}

type quotaReservation struct {
	ip    string
	bytes int64
}

// reserveAnonQuota atomically reserves the uploaded file size against both the
// per-IP and site-wide daily anonymous quotas. The reservation is converted to
// a usage_log row by commitAnonQuota, or dropped by releaseAnonQuota on any
// failure/cancellation path.
func (a *App) reserveAnonQuota(ip string, size, ipLimit, siteLimit int64) (uint64, string) {
	if size < 0 {
		size = 0
	}
	a.quotaMu.Lock()
	defer a.quotaMu.Unlock()
	if a.quotaReservations == nil {
		a.quotaReservations = map[uint64]quotaReservation{}
	}
	dayStart := startOfDay().UnixMilli()
	var ipReserved, siteReserved int64
	for _, r := range a.quotaReservations {
		siteReserved += r.bytes
		if r.ip == ip {
			ipReserved += r.bytes
		}
	}
	if a.usageSince(ip, dayStart, true)+ipReserved+size > ipLimit {
		return 0, "ip"
	}
	if a.usageSince("", dayStart, true)+siteReserved+size > siteLimit {
		return 0, "site"
	}
	a.quotaSeq++
	id := a.quotaSeq
	a.quotaReservations[id] = quotaReservation{ip: ip, bytes: size}
	return id, ""
}

func (a *App) releaseAnonQuota(id uint64) {
	if id == 0 {
		return
	}
	a.quotaMu.Lock()
	delete(a.quotaReservations, id)
	a.quotaMu.Unlock()
}

// commitAnonQuota replaces the reservation with the actual processed size and
// writes the usage row while holding quotaMu. Concurrent commits are therefore
// strictly serialised: the daily capacity check and usage accounting are one
// atomic step. Return values: "" ok, "ip"/"site" quota exceeded, "missing"
// reservation lost, "log" database failure.
func (a *App) commitAnonQuota(id uint64, actual, ipLimit, siteLimit int64) string {
	if actual < 0 {
		actual = 0
	}
	a.quotaMu.Lock()
	defer a.quotaMu.Unlock()
	r, ok := a.quotaReservations[id]
	if !ok {
		return "missing"
	}
	delete(a.quotaReservations, id)
	dayStart := startOfDay().UnixMilli()
	var ipReserved, siteReserved int64
	for _, other := range a.quotaReservations {
		siteReserved += other.bytes
		if other.ip == r.ip {
			ipReserved += other.bytes
		}
	}
	if a.usageSince(r.ip, dayStart, true)+ipReserved+actual > ipLimit {
		return "ip"
	}
	if a.usageSince("", dayStart, true)+siteReserved+actual > siteLimit {
		return "site"
	}
	if _, err := a.db.Exec(`INSERT INTO usage_log(ip,ts,bytes,anon) VALUES(?,?,?,1)`, r.ip, nowMillis(), actual); err != nil {
		log.Printf("usage log insert failed: %v", err)
		return "log"
	}
	return ""
}

func (a *App) loginAllowed(key string) (bool, int) {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	lf := a.loginFails[key]
	if lf == nil {
		return true, 0
	}
	now := time.Now()
	if now.Before(lf.LockedUntil) {
		return false, int(math.Ceil(lf.LockedUntil.Sub(now).Seconds()))
	}
	if now.Sub(lf.First) > 15*time.Minute {
		delete(a.loginFails, key)
		return true, 0
	}
	return true, 0
}

func (a *App) loginFailed(key string) {
	a.loginMu.Lock()
	defer a.loginMu.Unlock()
	now := time.Now()
	lf := a.loginFails[key]
	if lf == nil || now.Sub(lf.First) > 15*time.Minute {
		lf = &loginFail{First: now}
		a.loginFails[key] = lf
	}
	lf.Count++
	if lf.Count >= 8 {
		lf.LockedUntil = now.Add(15 * time.Minute)
		lf.Count = 0
		lf.First = now
	}
}

func (a *App) loginSucceeded(key string) {
	a.loginMu.Lock()
	delete(a.loginFails, key)
	a.loginMu.Unlock()
}

// Logging helper that never includes request bodies or secrets.

func logf(format string, args ...any) {
	log.Printf(format, args...)
}
