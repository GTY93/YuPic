package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Constant dummy hash used to equalize timing for unknown usernames.
var dummyBcryptHash = "$2a$12$C6UzMDM.H6dfI/f/IKcEeO7Xk5Z8L7q1s5QeQK5V5e5V5e5V5e5e"

func (a *App) clientIP(r *http.Request) net.IP {
	peer := parseIPValue(r.RemoteAddr)
	if peer == nil {
		return net.IPv4(127, 0, 0, 1)
	}
	if len(a.trusted) == 0 || !ipInNets(peer, a.trusted) {
		return peer
	}
	if a.trustCF {
		if cf := parseIPValue(r.Header.Get("CF-Connecting-IP")); cf != nil {
			return cf
		}
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			ip := parseIPValue(parts[i])
			if ip == nil {
				continue
			}
			if ipInNets(ip, a.trusted) {
				continue
			}
			return ip
		}
	}
	if xr := parseIPValue(r.Header.Get("X-Real-IP")); xr != nil {
		return xr
	}
	return peer
}

func (a *App) isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	peer := parseIPValue(r.RemoteAddr)
	if peer != nil && len(a.trusted) > 0 && ipInNets(peer, a.trusted) {
		if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
			return true
		}
	}
	return false
}

func (a *App) requestOrigin(r *http.Request) string {
	scheme := "http"
	if a.isHTTPS(r) {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "localhost:8097"
	}
	return scheme + "://" + host
}

func (a *App) csrfOK(r *http.Request) bool {
	if r.Header.Get("X-YuPic") != "1" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
		return false
	}
	return true
}

func (a *App) picView(p Pic, origin string) map[string]any {
	return map[string]any{
		"id":             p.ID,
		"name":           p.Name,
		"kind":           p.Kind,
		"mime":           mimeForKind(p.Kind),
		"size":           p.Size,
		"width":          p.Width,
		"height":         p.Height,
		"stamp":          p.Stamp,
		"createdAt":      p.CreatedAt,
		"updatedAt":      p.UpdatedAt,
		"sha256":         p.SHA256,
		"storage":        p.Storage,
		"metadataStatus": p.MetadataStatus,
		"url":            origin + "/i/" + p.ID,
		"thumbUrl":       origin + "/t/" + p.ID + "?v=" + strconv.FormatInt(p.UpdatedAt, 10),
	}
}

func (a *App) publicSite() map[string]any {
	s := a.getSettings()
	return map[string]any{
		"ok":                  true,
		"version":             Version,
		"siteName":            s.SiteName,
		"siteSubtitle":        s.SiteSubtitle,
		"siteLogo":            s.SiteLogo,
		"siteIcon":            s.SiteIcon,
		"footerText":          s.FooterText,
		"defaultTheme":        s.DefaultTheme,
		"publicUpload":        s.PublicUpload,
		"uploadClosedMessage": s.UploadClosedMessage,
		"maxSizeMB":           s.MaxSizeMB,
		"maxSizeBytes":        int64(s.MaxSizeMB) << 20,
		"maxFiles":            s.MaxFiles,
		"maxConcurrency":      s.MaxConcurrency,
		"allowedFormats":      s.AllowedFormats,
		"maxPixelsMP":         s.MaxPixelsMP,
	}
}

func (a *App) settingsView() map[string]any {
	s := a.getSettings()
	raw, _ := json.Marshal(s)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	delete(m, "r2SecretKeyEnc")
	m["r2SecretKeySet"] = s.R2SecretKeyEnc != ""
	m["version"] = Version
	m["ok"] = true
	return m
}

// ---------------- HTTP routing ----------------

func (a *App) api(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "same-origin")

	// Restore is the only endpoint allowed to run while a restore is active;
	// it performs its own auth/CSRF checks below and then takes dataMu.Lock.
	// Every other data request either completes before the swap or is rejected
	// immediately with 503 instead of touching half-restored files/database.
	if path == "/api/backup/restore" && a.restoring.Load() {
		writeErr(w, http.StatusConflict, "已有恢复任务正在进行")
		return
	}
	if path != "/api/backup/restore" {
		if a.restoring.Load() && path != "/api/health" {
			writeErr(w, http.StatusServiceUnavailable, "系统正在恢复备份，请稍后重试")
			return
		}
		a.dataMu.RLock()
		defer a.dataMu.RUnlock()
	}

	// Public image / thumbnail endpoints.
	if strings.HasPrefix(path, "/i/") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		a.handleImage(w, r, strings.TrimPrefix(path, "/i/"))
		return
	}
	if strings.HasPrefix(path, "/t/") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if !a.isAdmin(r) {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		a.handleThumb(w, r, strings.TrimPrefix(path, "/t/"))
		return
	}
	if strings.HasPrefix(path, "/branding/") {
		a.handleBranding(w, r, strings.TrimPrefix(path, "/branding/"))
		return
	}

	if path == "/api/health" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeErr(w, http.StatusMethodNotAllowed, "Method Not Allowed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"version":   Version,
			"time":      time.Now().UTC().Format(time.RFC3339),
			"uptimeSec": int64(time.Since(a.startedAt).Seconds()),
		})
		return
	}
	if path == "/api/site" {
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "Method Not Allowed")
			return
		}
		site := a.publicSite()
		if a.isAdmin(r) {
			site["uploadConcurrency"] = a.getSettings().MaxConcurrency
		} else {
			site["uploadConcurrency"] = anonConcurrencyLimit(a.getSettings().MaxConcurrency)
		}
		writeJSON(w, http.StatusOK, site)
		return
	}

	// API v1 token upload (Bearer auth, no cookie/CSRF header required).
	// /api/upload also accepts Bearer tokens for PicGo-style clients that use it.
	tokenUpload := path == "/api/v1/upload" ||
		(path == "/api/upload" && strings.HasPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer "))
	if tokenUpload {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "Method Not Allowed"})
			return
		}
		tok, ok := a.authBearer(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="YuPic"`)
			writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "error": "API Token 无效、已过期或已禁用"})
			return
		}
		a.handleUpload(w, r, uploadMode{Token: &tok})
		return
	}

	// Download backup allows GET with admin cookie (read-only).
	if path == "/api/backup/download" && r.Method == http.MethodGet {
		if !a.isAdmin(r) {
			writeErr(w, http.StatusUnauthorized, "请先登录管理员账号")
			return
		}
		a.handleBackupDownload(w, r)
		return
	}

	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "Method Not Allowed")
		return
	}
	// Login has no ambient cookie authority to abuse, so it does not require
	// the CSRF header (clients may authenticate before fetching any token).
	if path != "/api/login" && !a.csrfOK(r) {
		writeErr(w, http.StatusForbidden, "请求来源校验失败")
		return
	}

	switch path {
	case "/api/session":
		admin := a.isAdmin(r)
		resp := map[string]any{"ok": true, "admin": admin, "publicUpload": a.getSettings().PublicUpload}
		if admin {
			if ad, err := a.getAdmin(); err == nil {
				resp["username"] = ad.Username
			}
		}
		writeJSON(w, http.StatusOK, resp)
		return
	case "/api/login":
		a.handleLogin(w, r)
		return
	case "/api/logout":
		a.handleLogout(w, r)
		return
	case "/api/upload":
		admin := a.isAdmin(r)
		a.handleUpload(w, r, uploadMode{Admin: admin})
		return
	}

	// Everything below requires an authenticated admin session.
	if !a.isAdmin(r) {
		writeErr(w, http.StatusUnauthorized, "请先登录管理员账号")
		return
	}
	origin := a.requestOrigin(r)
	switch path {
	case "/api/list":
		pics, err := a.queryPics("")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取图片列表失败")
			return
		}
		items := make([]map[string]any, 0, len(pics))
		for _, p := range pics {
			items = append(items, a.picView(p, origin))
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": items, "total": len(items), "origin": origin})
	case "/api/delete":
		id, ok := parseIDParam(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "图片 ID 无效")
			return
		}
		if err := a.deletePic(id); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "/api/replace":
		id, ok := parseIDParam(r)
		if !ok {
			writeErr(w, http.StatusBadRequest, "图片 ID 无效")
			return
		}
		a.handleUpload(w, r, uploadMode{Admin: true, ReplaceID: id})
	case "/api/cleanup/one":
		a.handleCleanupOne(w, r)
	case "/api/cleanup/batch":
		a.handleCleanupBatch(w, r)
	case "/api/settings/get":
		writeJSON(w, http.StatusOK, a.settingsView())
	case "/api/settings/save":
		a.handleSettingsSave(w, r)
	case "/api/branding/upload":
		a.handleBrandingUpload(w, r)
	case "/api/branding/reset":
		a.handleBrandingReset(w, r)
	case "/api/account/update":
		a.handleAccountUpdate(w, r)
	case "/api/account/logout-others":
		a.handleLogoutOthers(w, r)
	case "/api/tokens/list":
		toks, err := a.listTokens()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取 Token 列表失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": toks})
	case "/api/tokens/create":
		a.handleTokenCreate(w, r)
	case "/api/tokens/toggle":
		a.handleTokenToggle(w, r)
	case "/api/tokens/delete":
		a.handleTokenDelete(w, r)
	case "/api/r2/test":
		a.handleR2Test(w, r)
	case "/api/storage/migrate/one":
		a.handleStorageMigrateOne(w, r)
	case "/api/storage/migrate/batch":
		a.handleStorageMigrateBatch(w, r)
	case "/api/backup/list":
		a.handleBackupList(w, r)
	case "/api/backup/create":
		a.handleBackupCreate(w, r)
	case "/api/backup/restore":
		a.handleBackupRestore(w, r)
	case "/api/backup/delete":
		a.handleBackupDelete(w, r)
	case "/api/legacy/status":
		a.handleLegacyStatus(w, r)
	case "/api/legacy/cleanup":
		a.handleLegacyCleanup(w, r)
	default:
		writeErr(w, http.StatusNotFound, "接口不存在")
	}
}

// ---------------- Auth handlers ----------------

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	ipKey := "ip:" + a.clientIP(r).String()
	allowed, retry := a.loginAllowed(ipKey)
	if !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeErr(w, http.StatusTooManyRequests, "登录尝试过于频繁，请稍后再试")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Remember bool   `json:"remember"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "登录请求格式错误")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	ad, err := a.getAdmin()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "管理员账号未初始化")
		return
	}
	hash := ad.PasswordHash
	if hash == "" {
		hash = dummyBcryptHash
	}
	cmpErr := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password))
	if cmpErr != nil || req.Username != ad.Username {
		a.loginFailed(ipKey)
		writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}
	a.loginSucceeded(ipKey)
	if err := a.createSession(w, r, req.Remember); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建登录会话失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": ad.Username})
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	if h, ok := a.sessionToken(r); ok {
		_, _ = a.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, h)
	}
	a.clearCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleLogoutOthers(w http.ResponseWriter, r *http.Request) {
	cur, _ := a.sessionToken(r)
	res, err := a.db.Exec(`DELETE FROM sessions WHERE token_hash<>?`, cur)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "操作失败")
		return
	}
	n, _ := res.RowsAffected()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": n})
}

func passwordStrength(pw string) int {
	score := 0
	if len(pw) >= 8 {
		score++
	}
	if len(pw) >= 12 {
		score++
	}
	kinds := 0
	for _, set := range []string{"abcdefghijklmnopqrstuvwxyz", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "0123456789", "!@#$%^&*()_+-=[]{}|;:,.<>?~`"} {
		if strings.ContainsAny(pw, set) {
			kinds++
		}
	}
	if kinds >= 2 {
		score++
	}
	if kinds >= 3 && len(pw) >= 12 {
		score++
	}
	if score > 4 {
		score = 4
	}
	return score
}

func (a *App) handleAccountUpdate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		Username        string `json:"username"`
		NewPassword     string `json:"newPassword"`
		ConfirmPassword string `json:"confirmPassword"`
	}
	if err := parseJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	ad, err := a.getAdmin()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "管理员账号异常")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(ad.PasswordHash), []byte(req.CurrentPassword)) != nil {
		writeErr(w, http.StatusForbidden, "当前密码不正确")
		return
	}
	newUser := strings.TrimSpace(req.Username)
	if newUser == "" {
		newUser = ad.Username
	}
	if !usernameRe.MatchString(newUser) {
		writeErr(w, http.StatusBadRequest, "用户名需为 3-32 位字母、数字、点、下划线或连字符")
		return
	}
	newHash := ad.PasswordHash
	passwordChanged := false
	if req.NewPassword != "" {
		if len([]byte(req.NewPassword)) < 8 || len([]byte(req.NewPassword)) > 72 {
			writeErr(w, http.StatusBadRequest, "新密码长度需为 8-72 字节")
			return
		}
		if req.NewPassword != req.ConfirmPassword {
			writeErr(w, http.StatusBadRequest, "两次输入的新密码不一致")
			return
		}
		if req.NewPassword == req.CurrentPassword {
			writeErr(w, http.StatusBadRequest, "新密码不能与当前密码相同")
			return
		}
		h, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), 12)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "密码处理失败")
			return
		}
		newHash = string(h)
		passwordChanged = true
	}
	if newUser == ad.Username && !passwordChanged {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": newUser, "passwordChanged": false})
		return
	}
	if err := a.updateAdmin(newUser, newHash); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存管理员信息失败")
		return
	}
	if passwordChanged {
		_, _ = a.db.Exec(`DELETE FROM sessions`)
		if err := a.createSession(w, r, false); err != nil {
			writeErr(w, http.StatusInternalServerError, "密码已修改，请重新登录")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": newUser, "passwordChanged": passwordChanged})
}

// ---------------- Upload ----------------

type uploadMode struct {
	Admin     bool
	Token     *Token
	ReplaceID string
}

func mapProcessErr(err error) (int, string) {
	switch {
	case errors.Is(err, errTooLarge):
		return http.StatusRequestEntityTooLarge, "图片像素超过限制"
	case errors.Is(err, errUnsupported):
		return http.StatusUnsupportedMediaType, "不支持或无法安全处理的图片格式"
	case errors.Is(err, errCorrupt):
		return http.StatusUnsupportedMediaType, "图片文件损坏或格式无效"
	default:
		msg := err.Error()
		if strings.Contains(msg, "HEIC") || strings.Contains(msg, "SVG") || strings.Contains(msg, "格式") {
			return http.StatusUnsupportedMediaType, msg
		}
		return http.StatusUnprocessableEntity, msg
	}
}

func (a *App) processOpts(s Settings, mode string) ProcessOptions {
	allowed := map[string]bool{}
	for _, f := range s.AllowedFormats {
		allowed[f] = true
	}
	return ProcessOptions{
		MaxPixels:    int64(s.MaxPixelsMP) * 1_000_000,
		Allowed:      allowed,
		HEICConvert:  s.HEICConvert,
		AutoCompress: s.AutoCompress,
		Quality:      s.CompressQuality,
		AutoWebP:     s.AutoWebP,
		MaxWidth:     s.MaxWidth,
		Mode:         mode,
		TmpDir:       filepath.Join(a.dataDir, "temp"),
	}
}

func (a *App) handleUpload(w http.ResponseWriter, r *http.Request, mode uploadMode) {
	s := a.getSettings()
	isToken := mode.Token != nil
	isAnon := !mode.Admin && !isToken
	fail := func(status int, msg string) {
		if isToken {
			writeJSON(w, status, map[string]any{"success": false, "error": msg})
		} else {
			writeErr(w, status, msg)
		}
	}
	if isAnon && !s.PublicUpload {
		fail(http.StatusForbidden, s.UploadClosedMessage)
		return
	}
	if batchN := r.Header.Get("X-YuPic-Batch"); batchN != "" {
		if n, err := strconv.Atoi(batchN); err != nil || n < 1 || n > s.MaxFiles {
			fail(http.StatusBadRequest, fmt.Sprintf("单次最多上传 %d 张图片", s.MaxFiles))
			return
		}
	}
	// Acquire a processing slot before reading/parsing the request body, so
	// slow or concurrent anonymous requests cannot bypass the limiter by
	// queueing unbounded multipart bodies. The slot is released only after the
	// processing goroutine (if handed off on cancel/timeout) has exited.
	if !a.tryAcquireUpload(isAnon) {
		fail(http.StatusTooManyRequests, "上传任务繁忙，请稍后重试")
		return
	}
	slotHandedOff := false
	defer func() {
		if !slotHandedOff {
			a.releaseUpload(isAnon)
		}
	}()
	maxSize := int64(s.MaxSizeMB) << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxSize+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) || strings.Contains(err.Error(), "request body too large") {
			fail(http.StatusRequestEntityTooLarge, fmt.Sprintf("图片超过 %d MiB 限制", s.MaxSizeMB))
			return
		}
		fail(http.StatusBadRequest, "上传请求格式错误")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, hdr, err := r.FormFile("image")
	if err != nil {
		file, hdr, err = r.FormFile("file")
	}
	if err != nil {
		fail(http.StatusBadRequest, "未找到上传的图片文件")
		return
	}
	defer file.Close()
	if hdr.Size > maxSize {
		fail(http.StatusRequestEntityTooLarge, fmt.Sprintf("图片超过 %d MiB 限制", s.MaxSizeMB))
		return
	}
	filename := sanitizeFilename(hdr.Filename)
	if filename == "image" || filename == "." {
		filename = "image"
	}

	// Disk space check.
	if free, err := diskFreeBytes(a.dataDir); err == nil {
		if free < uint64(s.MinFreeMB)<<20 {
			fail(http.StatusInsufficientStorage, "服务器磁盘空间不足，暂时无法上传")
			return
		}
	}

	ip := a.clientIP(r).String()
	var quotaID uint64
	if isAnon {
		if !a.checkMinuteLimit(ip, s.IPPerMinute) {
			fail(http.StatusTooManyRequests, "上传过于频繁，请稍后再试")
			return
		}
		ipLimit := int64(s.IPDailyMB) << 20
		siteLimit := int64(s.SiteDailyMB) << 20
		id, reason := a.reserveAnonQuota(ip, hdr.Size, ipLimit, siteLimit)
		switch reason {
		case "ip":
			fail(http.StatusTooManyRequests, "当前 IP 今日上传容量已达上限")
			return
		case "site":
			fail(http.StatusTooManyRequests, "全站今日匿名上传容量已达上限")
			return
		}
		quotaID = id
		// Any failure/cancel before commit returns the reserved capacity.
		defer a.releaseAnonQuota(quotaID)
	}

	var oldPic Pic
	storage := s.DefaultStorage
	if mode.ReplaceID != "" {
		oldPic, err = a.getPic(mode.ReplaceID)
		if err != nil {
			fail(http.StatusNotFound, "要替换的图片不存在")
			return
		}
		storage = oldPic.Storage
	}
	if storage == "r2" {
		if _, err := a.r2Config(s); err != nil {
			fail(http.StatusBadGateway, err.Error())
			return
		}
	}

	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil || int64(len(data)) > maxSize {
		fail(http.StatusRequestEntityTooLarge, fmt.Sprintf("图片超过 %d MiB 限制", s.MaxSizeMB))
		return
	}
	if len(data) == 0 {
		fail(http.StatusBadRequest, "上传的文件为空")
		return
	}
	if r.Context().Err() != nil {
		return
	}

	tmpDir, err := os.MkdirTemp(filepath.Join(a.dataDir, "temp"), "proc-")
	if err != nil {
		fail(http.StatusInternalServerError, "创建临时目录失败")
		return
	}
	procCtx, cancelProc := context.WithCancel(r.Context())
	defer cancelProc()
	opts := a.processOpts(s, "upload")
	opts.TmpDir = tmpDir
	opts.Ctx = procCtx

	type procRes struct {
		p   *Processed
		err error
	}
	ch := make(chan procRes, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if rec := recover(); rec != nil {
				ch <- procRes{err: fmt.Errorf("图片处理异常")}
			}
		}()
		p, e := ProcessImage(data, opts)
		ch <- procRes{p, e}
	}()
	// Remove tmpDir after the processing goroutine has exited, even when the
	// client cancels or the request times out. On cancel/timeout the upload
	// slot is transferred to the cleanup goroutine as well, so the task is not
	// considered released while image processing or subprocesses still run.
	deferredCleanup := false
	defer func() {
		if !deferredCleanup {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	abandonProcessing := func() {
		deferredCleanup = true
		slotHandedOff = true
		cancelProc()
		go func() {
			<-done
			_ = os.RemoveAll(tmpDir)
			a.releaseUpload(isAnon)
		}()
	}
	var proc *Processed
	timer := time.NewTimer(80 * time.Second)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
		abandonProcessing()
		return
	case <-timer.C:
		abandonProcessing()
		fail(http.StatusGatewayTimeout, "图片处理超时，请尝试较小的图片")
		return
	case res := <-ch:
		if res.err != nil {
			code, msg := mapProcessErr(res.err)
			fail(code, msg)
			return
		}
		proc = res.p
	}
	if proc == nil || len(proc.Data) == 0 {
		fail(http.StatusUnprocessableEntity, "图片处理失败")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	// Thumbnail (best effort; failure does not block upload).
	var thumbData []byte
	var thumbExt string
	if tb, ext, err := makeThumb(proc.Data, proc.Format, tmpDir, procCtx); err == nil {
		thumbData, thumbExt = tb, ext
	}

	now := time.Now().UTC()
	id := newID()
	created := nowMillis()
	stamp := created
	if mode.ReplaceID != "" {
		id = oldPic.ID
		created = oldPic.CreatedAt
		stamp = nowMillis()
	}
	ext := extForKind(proc.Format)
	rel := fmt.Sprintf("uploads/%04d/%02d/%s.%s", now.Year(), int(now.Month()), randomHex(12), ext)
	thumbRel := ""
	if len(thumbData) > 0 {
		thumbRel = fmt.Sprintf("thumbnails/%04d/%02d/%s.%s", now.Year(), int(now.Month()), id, thumbExt)
	}
	sha := sha256Hex(proc.Data)
	pic := Pic{
		ID: id, Name: filename, Kind: proc.Format, Size: int64(len(proc.Data)), Width: proc.Width, Height: proc.Height,
		Stamp: stamp, CreatedAt: created, UpdatedAt: stamp, Path: rel, ThumbPath: thumbRel,
		SHA256: sha, Storage: storage, MetadataStatus: "clean",
	}

	a.mu.RLock()
	defer a.mu.RUnlock()
	if r.Context().Err() != nil {
		return
	}
	cleanupNew := func() {
		_ = a.deleteObject(storage, rel)
		if thumbRel != "" {
			_ = a.deleteObject(storage, thumbRel)
		}
	}
	if err := a.putObject(storage, rel, proc.Data, mimeForKind(proc.Format)); err != nil {
		fail(http.StatusBadGateway, "保存图片失败："+err.Error())
		return
	}
	if err := a.verifyObject(storage, rel, sha); err != nil {
		cleanupNew()
		fail(http.StatusInternalServerError, "图片完整性校验失败")
		return
	}
	if thumbRel != "" {
		if err := a.putObject(storage, thumbRel, thumbData, mimeForKind(thumbExt)); err != nil {
			log.Printf("thumbnail store failed: %v", err)
			thumbRel = ""
			pic.ThumbPath = ""
		}
	}
	if isAnon {
		latest := a.getSettings()
		ipLimit := int64(latest.IPDailyMB) << 20
		siteLimit := int64(latest.SiteDailyMB) << 20
		switch reason := a.commitAnonQuota(quotaID, int64(len(proc.Data)), ipLimit, siteLimit); reason {
		case "ip":
			cleanupNew()
			fail(http.StatusTooManyRequests, "当前 IP 今日上传容量已达上限")
			return
		case "site":
			cleanupNew()
			fail(http.StatusTooManyRequests, "全站今日匿名上传容量已达上限")
			return
		case "log", "missing":
			cleanupNew()
			fail(http.StatusInternalServerError, "记录上传用量失败，请重试")
			return
		}
		quotaID = 0
	}
	if mode.ReplaceID == "" {
		err = a.insertPic(pic)
	} else {
		var res sql.Result
		res, err = a.db.Exec(`UPDATE pics SET name=?,kind=?,size=?,width=?,height=?,stamp=?,updated_at=?,path=?,thumb_path=?,sha256=?,storage=?,metadata_status='clean' WHERE id=?`,
			pic.Name, pic.Kind, pic.Size, pic.Width, pic.Height, pic.Stamp, pic.UpdatedAt, pic.Path, pic.ThumbPath, pic.SHA256, pic.Storage, pic.ID)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				err = sql.ErrNoRows
			}
		}
	}
	if err != nil {
		cleanupNew()
		if errors.Is(err, sql.ErrNoRows) {
			fail(http.StatusNotFound, "要替换的图片不存在")
		} else {
			fail(http.StatusInternalServerError, "保存图片索引失败")
		}
		return
	}
	if isToken {
		_, _ = a.db.Exec(`UPDATE tokens SET last_used_at=?,last_ip=? WHERE id=?`, nowMillis(), ip, mode.Token.ID)
	}
	if mode.ReplaceID != "" {
		if oldPic.Path != "" && oldPic.Path != rel {
			_ = a.deleteObject(oldPic.Storage, oldPic.Path)
		}
		if oldPic.ThumbPath != "" && oldPic.ThumbPath != thumbRel {
			_ = a.deleteObject(oldPic.Storage, oldPic.ThumbPath)
		}
	}
	origin := a.requestOrigin(r)
	view := a.picView(pic, origin)
	if isToken {
		resp := map[string]any{
			"success": true,
			"url":     view["url"],
			"id":      pic.ID,
			"name":    pic.Name,
			"size":    pic.Size,
			"width":   pic.Width,
			"height":  pic.Height,
			"type":    mimeForKind(pic.Kind),
			"data":    view,
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "id": pic.ID, "name": pic.Name, "url": view["url"], "thumbUrl": view["thumbUrl"],
		"size": pic.Size, "width": pic.Width, "height": pic.Height, "kind": pic.Kind, "mime": mimeForKind(pic.Kind),
		"createdAt": pic.CreatedAt, "updatedAt": pic.UpdatedAt, "replaced": mode.ReplaceID != "",
	})
}

func (a *App) deletePic(id string) error {
	p, err := a.getPic(id)
	if err != nil {
		return errors.New("图片不存在")
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if err := a.deleteObject(p.Storage, p.Path); err != nil {
		return fmt.Errorf("删除图片文件失败：%w", err)
	}
	if p.ThumbPath != "" {
		if err := a.deleteObject(p.Storage, p.ThumbPath); err != nil {
			log.Printf("thumbnail delete failed for %s: %v", id, err)
		}
	}
	if err := a.deletePicRow(id); err != nil {
		return errors.New("删除图片索引失败")
	}
	return nil
}

// ---------------- Serving ----------------

func etagMatches(r *http.Request, etag string) bool {
	inm := r.Header.Get("If-None-Match")
	if inm == "" {
		return false
	}
	for _, part := range strings.Split(inm, ",") {
		p := strings.TrimSpace(part)
		if p == "*" || p == etag || strings.TrimPrefix(p, "W/") == etag {
			return true
		}
	}
	return false
}

func (a *App) handleImage(w http.ResponseWriter, r *http.Request, id string) {
	if !idRe.MatchString(id) {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	p, err := a.getPic(id)
	if err != nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	etag := `"` + p.SHA256 + `"`
	w.Header().Set("Content-Type", mimeForKind(p.Kind))
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", "inline; filename*=UTF-8''"+url.PathEscape(p.Name))
	if etagMatches(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	mod := time.UnixMilli(p.UpdatedAt)
	if p.Storage == "r2" {
		b, err := a.getObject("r2", p.Path)
		if err != nil {
			http.Error(w, "Bad Gateway", http.StatusBadGateway)
			return
		}
		http.ServeContent(w, r, "", mod, bytes.NewReader(b))
		return
	}
	abs, err := a.dataPath(p.Path)
	if err != nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	defer f.Close()
	http.ServeContent(w, r, "", mod, f)
}

func (a *App) handleThumb(w http.ResponseWriter, r *http.Request, id string) {
	if !idRe.MatchString(id) {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	p, err := a.getPic(id)
	if err != nil || p.ThumbPath == "" {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	etag := `"t-` + p.SHA256 + `"`
	if etagMatches(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	ct := mimeForKind(kindForExt(filepath.Ext(p.ThumbPath)))
	if ct == "application/octet-stream" {
		ct = "image/jpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if p.Storage == "r2" {
		b, err := a.getObject("r2", p.ThumbPath)
		if err != nil {
			http.Error(w, "Not Found", http.StatusNotFound)
			return
		}
		http.ServeContent(w, r, "", time.UnixMilli(p.UpdatedAt), bytes.NewReader(b))
		return
	}
	abs, err := a.dataPath(p.ThumbPath)
	if err != nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	defer f.Close()
	http.ServeContent(w, r, "", time.UnixMilli(p.UpdatedAt), f)
}

func (a *App) handleBranding(w http.ResponseWriter, r *http.Request, name string) {
	if name != "logo" && name != "icon" {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	dir := filepath.Join(a.dataDir, "branding")
	matches, _ := filepath.Glob(filepath.Join(dir, name+".*"))
	if len(matches) == 0 {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	abs := matches[0]
	f, err := os.Open(abs)
	if err != nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	ext := strings.ToLower(filepath.Ext(abs))
	ct := mime.TypeByExtension(ext)
	switch ext {
	case ".ico":
		ct = "image/x-icon"
	case ".png":
		ct = "image/png"
	case ".jpg", ".jpeg":
		ct = "image/jpeg"
	case ".webp":
		ct = "image/webp"
	}
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "public, max-age=0, must-revalidate")
	http.ServeContent(w, r, "", st.ModTime(), f)
}

func (a *App) handleThemeJS(w http.ResponseWriter, r *http.Request) {
	s := a.getSettings()
	def, _ := json.Marshal(s.DefaultTheme)
	body := `(function(){try{var d=` + string(def) + `;var t=localStorage.getItem('yp_theme');if(t==='深色')t='dark';if(t==='浅色')t='light';var dark=t==='dark'||(t!=='light'&&(d==='dark'||(d==='system'&&window.matchMedia&&window.matchMedia('(prefers-color-scheme: dark)').matches)));document.documentElement.classList.toggle('dark',dark);document.documentElement.style.colorScheme=dark?'dark':'light';}catch(e){}})();`
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, body)
}

// ---------------- Settings / branding ----------------

func (a *App) handleSettingsSave(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var patch map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, "设置数据格式错误")
		return
	}
	var plainSecret string
	if raw, ok := patch["r2SecretKey"]; ok {
		_ = json.Unmarshal(raw, &plainSecret)
		plainSecret = strings.TrimSpace(plainSecret)
		delete(patch, "r2SecretKey")
	}
	clearSecret := false
	if raw, ok := patch["clearR2Secret"]; ok {
		_ = json.Unmarshal(raw, &clearSecret)
		delete(patch, "clearR2Secret")
	}
	err := a.updateSettings(func(s *Settings) error {
		for k, raw := range patch {
			switch k {
			case "siteName":
				_ = json.Unmarshal(raw, &s.SiteName)
				s.SiteName = strings.TrimSpace(s.SiteName)
			case "siteSubtitle":
				_ = json.Unmarshal(raw, &s.SiteSubtitle)
			case "footerText":
				_ = json.Unmarshal(raw, &s.FooterText)
			case "defaultTheme":
				_ = json.Unmarshal(raw, &s.DefaultTheme)
			case "publicUpload":
				_ = json.Unmarshal(raw, &s.PublicUpload)
			case "uploadClosedMessage":
				_ = json.Unmarshal(raw, &s.UploadClosedMessage)
				if strings.TrimSpace(s.UploadClosedMessage) == "" {
					s.UploadClosedMessage = defaultSettings().UploadClosedMessage
				}
			case "maxSizeMB":
				_ = json.Unmarshal(raw, &s.MaxSizeMB)
			case "maxFiles":
				_ = json.Unmarshal(raw, &s.MaxFiles)
			case "maxConcurrency":
				_ = json.Unmarshal(raw, &s.MaxConcurrency)
			case "ipPerMinute":
				_ = json.Unmarshal(raw, &s.IPPerMinute)
			case "ipDailyMB":
				_ = json.Unmarshal(raw, &s.IPDailyMB)
			case "siteDailyMB":
				_ = json.Unmarshal(raw, &s.SiteDailyMB)
			case "maxPixelsMP":
				_ = json.Unmarshal(raw, &s.MaxPixelsMP)
			case "minFreeMB":
				_ = json.Unmarshal(raw, &s.MinFreeMB)
			case "allowedFormats":
				_ = json.Unmarshal(raw, &s.AllowedFormats)
			case "autoCompress":
				_ = json.Unmarshal(raw, &s.AutoCompress)
			case "compressQuality":
				_ = json.Unmarshal(raw, &s.CompressQuality)
			case "autoWebP":
				_ = json.Unmarshal(raw, &s.AutoWebP)
			case "maxWidth":
				_ = json.Unmarshal(raw, &s.MaxWidth)
			case "heicConvert":
				_ = json.Unmarshal(raw, &s.HEICConvert)
			case "sessionHours":
				_ = json.Unmarshal(raw, &s.SessionHours)
			case "rememberDays":
				_ = json.Unmarshal(raw, &s.RememberDays)
			case "defaultStorage":
				_ = json.Unmarshal(raw, &s.DefaultStorage)
			case "r2AccountId":
				_ = json.Unmarshal(raw, &s.R2AccountID)
				s.R2AccountID = strings.TrimSpace(s.R2AccountID)
			case "r2AccessKeyId":
				_ = json.Unmarshal(raw, &s.R2AccessKeyID)
				s.R2AccessKeyID = strings.TrimSpace(s.R2AccessKeyID)
			case "r2Bucket":
				_ = json.Unmarshal(raw, &s.R2Bucket)
				s.R2Bucket = strings.TrimSpace(s.R2Bucket)
			case "r2Endpoint":
				_ = json.Unmarshal(raw, &s.R2Endpoint)
				s.R2Endpoint = strings.TrimSpace(s.R2Endpoint)
			case "r2PublicDomain":
				_ = json.Unmarshal(raw, &s.R2PublicDomain)
				s.R2PublicDomain = strings.TrimSpace(s.R2PublicDomain)
			case "r2Prefix":
				_ = json.Unmarshal(raw, &s.R2Prefix)
				s.R2Prefix = strings.Trim(strings.TrimSpace(s.R2Prefix), "/")
			case "backupEnabled":
				_ = json.Unmarshal(raw, &s.BackupEnabled)
			case "backupIntervalHours":
				_ = json.Unmarshal(raw, &s.BackupIntervalHours)
			case "backupKeep":
				_ = json.Unmarshal(raw, &s.BackupKeep)
			}
		}
		if clearSecret {
			s.R2SecretKeyEnc = ""
		}
		if plainSecret != "" {
			enc, err := a.encryptSecret(plainSecret)
			if err != nil {
				return errors.New("加密保存 R2 密钥失败")
			}
			s.R2SecretKeyEnc = enc
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, a.settingsView())
}

func (a *App) handleBrandingUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 3<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, "上传文件过大或格式错误")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	typ := r.FormValue("type")
	if typ != "logo" && typ != "icon" {
		writeErr(w, http.StatusBadRequest, "品牌资源类型无效")
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "未找到上传文件")
		return
	}
	defer f.Close()
	if hdr.Size > 2<<20 {
		writeErr(w, http.StatusRequestEntityTooLarge, "文件不能超过 2 MiB")
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, 2<<20+1))
	if err != nil || len(data) > 2<<20 {
		writeErr(w, http.StatusRequestEntityTooLarge, "文件不能超过 2 MiB")
		return
	}
	ext := ""
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}) {
		ext = ".png"
		if _, err := decodeConfigBytes(data); err != nil {
			writeErr(w, http.StatusBadRequest, "PNG 文件损坏")
			return
		}
	} else if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		ext = ".jpg"
		if _, err := decodeConfigBytes(data); err != nil {
			writeErr(w, http.StatusBadRequest, "JPEG 文件损坏")
			return
		}
	} else if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		ext = ".webp"
		if _, err := decodeConfigBytes(data); err != nil {
			writeErr(w, http.StatusBadRequest, "WebP 文件损坏")
			return
		}
	} else if typ == "icon" && len(data) >= 6 && data[0] == 0 && data[1] == 0 && data[2] == 1 && data[3] == 0 {
		ext = ".ico"
	} else {
		writeErr(w, http.StatusUnsupportedMediaType, "仅支持 PNG、JPG、WebP；网站图标额外支持 ICO，SVG 不支持")
		return
	}
	dir := filepath.Join(a.dataDir, "branding")
	for _, old := range []string{"logo.png", "logo.jpg", "logo.webp", "logo.ico", "icon.png", "icon.jpg", "icon.webp", "icon.ico"} {
		if strings.HasPrefix(old, typ+".") {
			_ = os.Remove(filepath.Join(dir, old))
		}
	}
	if err := os.WriteFile(filepath.Join(dir, typ+ext), data, 0600); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存品牌资源失败")
		return
	}
	ts := nowMillis()
	err = a.updateSettings(func(s *Settings) error {
		if typ == "logo" {
			s.SiteLogo = fmt.Sprintf("/branding/logo?v=%d", ts)
		} else {
			s.SiteIcon = fmt.Sprintf("/branding/icon?v=%d", ts)
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "保存设置失败")
		return
	}
	writeJSON(w, http.StatusOK, a.settingsView())
}

func (a *App) handleBrandingReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Type string `json:"type"`
	}
	if err := parseJSON(r, &req); err != nil || (req.Type != "logo" && req.Type != "icon") {
		writeErr(w, http.StatusBadRequest, "类型无效")
		return
	}
	dir := filepath.Join(a.dataDir, "branding")
	for _, ext := range []string{".png", ".jpg", ".webp", ".ico"} {
		_ = os.Remove(filepath.Join(dir, req.Type+ext))
	}
	def := defaultSettings()
	err := a.updateSettings(func(s *Settings) error {
		if req.Type == "logo" {
			s.SiteLogo = def.SiteLogo
		} else {
			s.SiteIcon = def.SiteIcon
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "保存设置失败")
		return
	}
	writeJSON(w, http.StatusOK, a.settingsView())
}

func decodeConfigBytes(data []byte) (image.Config, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	return cfg, err
}

// ---------------- Historical metadata cleanup ----------------

type cleanupResult struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Skipped bool   `json:"skipped"`
	Before  int64  `json:"before"`
	After   int64  `json:"after"`
	Saved   int64  `json:"saved"`
	Format  string `json:"format,omitempty"`
	Width   int    `json:"width,omitempty"`
	Height  int    `json:"height,omitempty"`
	Error   string `json:"error,omitempty"`
	Status  string `json:"status"`
}

func (a *App) cleanupPic(id string, force bool) cleanupResult {
	res := cleanupResult{ID: id, Status: "failed"}
	p, err := a.getPic(id)
	if err != nil {
		res.Error = "图片不存在"
		return res
	}
	res.Name = p.Name
	res.Before = p.Size
	if p.MetadataStatus == "clean" && !force {
		res.Skipped = true
		res.Status = "skipped"
		res.After = p.Size
		return res
	}
	data, err := a.getObject(p.Storage, p.Path)
	if err != nil {
		res.Error = "读取原图失败"
		return res
	}
	if sha256Hex(data) != p.SHA256 {
		res.Error = "原图 SHA-256 与索引不一致，已跳过"
		return res
	}
	s := a.getSettings()
	opts := a.processOpts(s, "cleanup")
	opts.AutoCompress = false
	opts.AutoWebP = false
	opts.MaxWidth = 0
	opts.HEICConvert = true
	opts.Allowed = map[string]bool{"jpg": true, "jpeg": true, "png": true, "gif": true, "webp": true, "heic": true, "heif": true, "avif": true}
	tmpDir, err := os.MkdirTemp(filepath.Join(a.dataDir, "temp"), "clean-")
	if err != nil {
		res.Error = "创建临时目录失败"
		return res
	}
	defer os.RemoveAll(tmpDir)
	opts.TmpDir = tmpDir
	proc, err := ProcessImage(data, opts)
	if err != nil {
		_, msg := mapProcessErr(err)
		res.Error = msg
		return res
	}
	now := time.Now().UTC()
	ext := extForKind(proc.Format)
	rel := fmt.Sprintf("uploads/%04d/%02d/%s.%s", now.Year(), int(now.Month()), randomHex(12), ext)
	var thumbBytes []byte
	var thumbExt string
	if tb, te, err := makeThumb(proc.Data, proc.Format, tmpDir, context.Background()); err == nil {
		thumbBytes, thumbExt = tb, te
	}
	thumbRel := ""
	if len(thumbBytes) > 0 {
		thumbRel = fmt.Sprintf("thumbnails/%04d/%02d/%s.%s", now.Year(), int(now.Month()), p.ID, thumbExt)
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	sha := sha256Hex(proc.Data)
	newPath := rel
	cleanupNew := func() {
		_ = a.deleteObject(p.Storage, newPath)
		if thumbRel != "" {
			_ = a.deleteObject(p.Storage, thumbRel)
		}
	}
	if err := a.putObject(p.Storage, newPath, proc.Data, mimeForKind(proc.Format)); err != nil {
		res.Error = "保存清理后的图片失败"
		return res
	}
	if err := a.verifyObject(p.Storage, newPath, sha); err != nil {
		cleanupNew()
		res.Error = "清理后文件完整性校验失败"
		return res
	}
	if thumbRel != "" {
		if err := a.putObject(p.Storage, thumbRel, thumbBytes, mimeForKind(thumbExt)); err != nil {
			thumbRel = ""
		}
	}
	stamp := nowMillis()
	_, err = a.db.Exec(`UPDATE pics SET kind=?,size=?,width=?,height=?,stamp=?,updated_at=?,path=?,thumb_path=?,sha256=?,metadata_status='cleaned' WHERE id=?`,
		proc.Format, int64(len(proc.Data)), proc.Width, proc.Height, stamp, stamp, newPath, thumbRel, sha, p.ID)
	if err != nil {
		cleanupNew()
		res.Error = "更新图片索引失败，原图保持不变"
		return res
	}
	if p.Path != newPath {
		_ = a.deleteObject(p.Storage, p.Path)
	}
	if p.ThumbPath != "" && p.ThumbPath != thumbRel {
		_ = a.deleteObject(p.Storage, p.ThumbPath)
	}
	res.Status = "success"
	res.After = int64(len(proc.Data))
	res.Saved = res.Before - res.After
	res.Format = proc.Format
	res.Width = proc.Width
	res.Height = proc.Height
	return res
}

func (a *App) handleCleanupOne(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "图片 ID 无效")
		return
	}
	force := r.URL.Query().Get("force") == "1"
	res := a.cleanupPic(id, force)
	if res.Status == "failed" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": res.Error, "result": res})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

func (a *App) handleCleanupBatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs   []string `json:"ids"`
		All   bool     `json:"all"`
		Force bool     `json:"force"`
	}
	if err := parseJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	ids := req.IDs
	if req.All {
		pics, err := a.queryPics("")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取图片列表失败")
			return
		}
		ids = make([]string, 0, len(pics))
		for _, p := range pics {
			ids = append(ids, p.ID)
		}
	}
	if len(ids) == 0 {
		writeErr(w, http.StatusBadRequest, "未选择图片")
		return
	}
	if len(ids) > 10000 {
		writeErr(w, http.StatusBadRequest, "单次处理数量过多")
		return
	}
	results := make([]cleanupResult, 0, len(ids))
	success, failed, skipped := 0, 0, 0
	var saved int64
	for _, id := range ids {
		if !idRe.MatchString(id) {
			failed++
			results = append(results, cleanupResult{ID: id, Status: "failed", Error: "图片 ID 无效"})
			continue
		}
		res := a.cleanupPic(id, req.Force)
		results = append(results, res)
		switch res.Status {
		case "success":
			success++
			saved += res.Saved
		case "skipped":
			skipped++
		default:
			failed++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "total": len(ids), "success": success, "failed": failed, "skipped": skipped, "saved": saved, "results": results})
}

// ---------------- API tokens ----------------

func (a *App) handleTokenCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string `json:"name"`
		ExpiresDays int    `json:"expiresDays"`
	}
	if err := parseJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len([]rune(req.Name)) > 50 {
		writeErr(w, http.StatusBadRequest, "Token 名称需为 1-50 个字符")
		return
	}
	if req.ExpiresDays < 0 || req.ExpiresDays > 3650 {
		writeErr(w, http.StatusBadRequest, "有效期需在 0-3650 天（0 表示永不过期）")
		return
	}
	var exp int64
	if req.ExpiresDays > 0 {
		exp = time.Now().Add(time.Duration(req.ExpiresDays) * 24 * time.Hour).UnixMilli()
	}
	tok, raw, err := a.createToken(req.Name, exp)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "创建 Token 失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "token": raw, "item": tok})
}

func (a *App) handleTokenToggle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID       string `json:"id"`
		Disabled bool   `json:"disabled"`
	}
	if err := parseJSON(r, &req); err != nil || !idRe.MatchString(req.ID) {
		writeErr(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	v := 0
	if req.Disabled {
		v = 1
	}
	res, err := a.db.Exec(`UPDATE tokens SET disabled=? WHERE id=?`, v, req.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "更新 Token 失败")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, http.StatusNotFound, "Token 不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleTokenDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := parseJSON(r, &req); err != nil || !idRe.MatchString(req.ID) {
		writeErr(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	if _, err := a.db.Exec(`DELETE FROM tokens WHERE id=?`, req.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "删除 Token 失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---------------- R2 ----------------

func (a *App) handleR2Test(w http.ResponseWriter, r *http.Request) {
	var req struct {
		R2AccountID   *string `json:"r2AccountId"`
		R2AccessKeyID *string `json:"r2AccessKeyId"`
		R2SecretKey   *string `json:"r2SecretKey"`
		R2Bucket      *string `json:"r2Bucket"`
		R2Endpoint    *string `json:"r2Endpoint"`
		R2PublicDomain *string `json:"r2PublicDomain"` // UI field, never used for S3 requests.
		R2Prefix      *string `json:"r2Prefix"`
	}
	if r.ContentLength > 0 {
		if err := parseJSON(r, &req); err != nil {
			writeErr(w, http.StatusBadRequest, "请求格式错误")
			return
		}
	}
	s := a.getSettings()
	if req.R2AccountID != nil {
		s.R2AccountID = strings.TrimSpace(*req.R2AccountID)
	}
	if req.R2AccessKeyID != nil {
		s.R2AccessKeyID = strings.TrimSpace(*req.R2AccessKeyID)
	}
	if req.R2Bucket != nil {
		s.R2Bucket = strings.TrimSpace(*req.R2Bucket)
	}
	if req.R2Endpoint != nil {
		s.R2Endpoint = strings.TrimSpace(*req.R2Endpoint)
	}
	if req.R2Prefix != nil {
		s.R2Prefix = strings.Trim(*req.R2Prefix, "/")
	}
	if req.R2SecretKey != nil && strings.TrimSpace(*req.R2SecretKey) != "" {
		enc, err := a.encryptSecret(strings.TrimSpace(*req.R2SecretKey))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "加密密钥失败")
			return
		}
		s.R2SecretKeyEnc = enc
	}
	cfg, err := a.r2Config(s)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := a.r2Test(ctx, cfg); err != nil {
		writeErr(w, http.StatusBadRequest, "连接测试失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "R2 连接成功，上传、读取、删除校验通过"})
}

// ---------------- Storage migration ----------------

type migrateResult struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	From    string `json:"from"`
	To      string `json:"to"`
	Skipped bool   `json:"skipped"`
	Bytes   int64  `json:"bytes"`
	Error   string `json:"error,omitempty"`
	Status  string `json:"status"`
}

func (a *App) migratePicStorage(id, target string) migrateResult {
	res := migrateResult{ID: id, From: "", To: target, Status: "failed"}
	if target != "local" && target != "r2" {
		res.Error = "目标存储无效"
		return res
	}
	p, err := a.getPic(id)
	if err != nil {
		res.Error = "图片不存在"
		return res
	}
	res.Name = p.Name
	res.From = p.Storage
	if p.Storage == target {
		res.Skipped = true
		res.Status = "skipped"
		res.Bytes = p.Size
		return res
	}
	if target == "r2" {
		if _, err := a.r2Config(a.getSettings()); err != nil {
			res.Error = err.Error()
			return res
		}
	}
	data, err := a.getObject(p.Storage, p.Path)
	if err != nil {
		res.Error = "读取源文件失败：" + err.Error()
		return res
	}
	if sha256Hex(data) != p.SHA256 {
		res.Error = "源文件 SHA-256 校验失败，未迁移"
		return res
	}
	var thumbData []byte
	if p.ThumbPath != "" {
		thumbData, _ = a.getObject(p.Storage, p.ThumbPath)
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	cleanupTarget := func() {
		_ = a.deleteObject(target, p.Path)
		if p.ThumbPath != "" && len(thumbData) > 0 {
			_ = a.deleteObject(target, p.ThumbPath)
		}
	}
	if err := a.putObject(target, p.Path, data, mimeForKind(p.Kind)); err != nil {
		res.Error = "写入目标存储失败：" + err.Error()
		return res
	}
	if err := a.verifyObject(target, p.Path, p.SHA256); err != nil {
		cleanupTarget()
		res.Error = "目标文件完整性校验失败"
		return res
	}
	if p.ThumbPath != "" && len(thumbData) > 0 {
		ct := mimeForKind(kindForExt(filepath.Ext(p.ThumbPath)))
		if err := a.putObject(target, p.ThumbPath, thumbData, ct); err != nil {
			cleanupTarget()
			res.Error = "写入目标缩略图失败：" + err.Error()
			return res
		}
	}
	if _, err := a.db.Exec(`UPDATE pics SET storage=?,updated_at=? WHERE id=?`, target, nowMillis(), p.ID); err != nil {
		cleanupTarget()
		res.Error = "更新数据库存储类型失败"
		return res
	}
	// Source can now be removed; failure here leaves a harmless orphan only.
	if err := a.deleteObject(p.Storage, p.Path); err != nil {
		log.Printf("source delete failed after migration %s: %v", p.ID, err)
	}
	if p.ThumbPath != "" {
		_ = a.deleteObject(p.Storage, p.ThumbPath)
	}
	res.Status = "success"
	res.Bytes = p.Size
	return res
}

func (a *App) handleStorageMigrateOne(w http.ResponseWriter, r *http.Request) {
	id, ok := parseIDParam(r)
	target := r.URL.Query().Get("target")
	if !ok || (target != "local" && target != "r2") {
		writeErr(w, http.StatusBadRequest, "参数无效")
		return
	}
	res := a.migratePicStorage(id, target)
	if res.Status == "failed" {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": res.Error, "result": res})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

func (a *App) handleStorageMigrateBatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Target string   `json:"target"`
		IDs    []string `json:"ids"`
		All    bool     `json:"all"`
	}
	if err := parseJSON(r, &req); err != nil || (req.Target != "local" && req.Target != "r2") {
		writeErr(w, http.StatusBadRequest, "请求参数无效")
		return
	}
	ids := req.IDs
	if req.All {
		pics, err := a.queryPics("")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "读取图片列表失败")
			return
		}
		ids = make([]string, 0, len(pics))
		for _, p := range pics {
			ids = append(ids, p.ID)
		}
	}
	if len(ids) == 0 {
		writeErr(w, http.StatusBadRequest, "未选择图片")
		return
	}
	results := make([]migrateResult, 0, len(ids))
	success, failed, skipped := 0, 0, 0
	var moved int64
	for _, id := range ids {
		if !idRe.MatchString(id) {
			failed++
			results = append(results, migrateResult{ID: id, Status: "failed", Error: "图片 ID 无效", To: req.Target})
			continue
		}
		res := a.migratePicStorage(id, req.Target)
		results = append(results, res)
		switch res.Status {
		case "success":
			success++
			moved += res.Bytes
		case "skipped":
			skipped++
		default:
			failed++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "total": len(ids), "success": success, "failed": failed, "skipped": skipped, "bytes": moved, "results": results})
}

// ---------------- Legacy table ----------------

func (a *App) handleLegacyStatus(w http.ResponseWriter, r *http.Request) {
	var exists int
	_ = a.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='pics_legacy'`).Scan(&exists)
	resp := map[string]any{"ok": true, "exists": exists > 0}
	if exists > 0 {
		var n int
		var bytes sql.NullInt64
		_ = a.db.QueryRow(`SELECT count(*), COALESCE(SUM(length(content)),0) FROM pics_legacy`).Scan(&n, &bytes)
		resp["rows"] = n
		resp["bytes"] = bytes.Int64
	}
	resp["migrationStats"] = a.getMeta("migration_stats")
	writeJSON(w, http.StatusOK, resp)
}

func (a *App) handleLegacyCleanup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if err := parseJSON(r, &req); err != nil || !req.Confirm {
		writeErr(w, http.StatusBadRequest, "需要明确确认后才能清理旧版 BLOB 数据")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	res, err := a.dropLegacyBLOBs()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

var _ = mime.TypeByExtension
