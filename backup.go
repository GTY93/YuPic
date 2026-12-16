package main

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type backupManifest struct {
	Version           string `json:"version"`
	CreatedAt         int64  `json:"createdAt"`
	Schema            int    `json:"schema"`
	Pics              int    `json:"pics"`
	LocalPics         int    `json:"localPics"`
	R2Pics            int    `json:"r2Pics"`
	Tokens            int    `json:"tokens"`
	HasSecretKey      bool   `json:"hasSecretKey"`
	HasBranding       bool   `json:"hasBranding"`
	IncludesR2Objects bool   `json:"includesR2Objects"`
	Scope             string `json:"scope"`
	Format            string `json:"format"`
}

const backupScope = "ZIP 包含 SQLite 数据库快照（图片索引、设置、管理员、会话、Token、用量记录）、secret.key、本地 uploads/、thumbnails/ 与 branding/ 文件；不包含任何 R2 桶内对象。R2 图片仍保存在原 R2 桶中，恢复时需要保留原 R2 配置、密钥与桶内对象。"

type backupInfo struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	CreatedAt int64  `json:"createdAt"`
	Type      string `json:"type"`
}

func (a *App) backupInfoFromFile(name string) backupInfo {
	abs := filepath.Join(a.dataDir, "backups", name)
	st, _ := os.Stat(abs)
	typ := "manual"
	if strings.HasPrefix(name, "yupic-backup-") {
		typ = "regular"
	} else if strings.HasPrefix(name, "pre-restore-") {
		typ = "pre-restore"
	} else if strings.HasPrefix(name, "yupic-pre-") {
		typ = "safety"
	}
	var created int64
	if st != nil {
		created = st.ModTime().UnixMilli()
	}
	var size int64
	if st != nil {
		size = st.Size()
	}
	return backupInfo{Name: name, Size: size, CreatedAt: created, Type: typ}
}

func (a *App) listBackups() []backupInfo {
	dir := filepath.Join(a.dataDir, "backups")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []backupInfo{}
	}
	out := []backupInfo{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".zip") {
			continue
		}
		if !strings.HasPrefix(name, "yupic-backup-") && !strings.HasPrefix(name, "pre-restore-") {
			continue
		}
		out = append(out, a.backupInfoFromFile(name))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

func (a *App) pruneBackups(keep int) {
	if keep < 1 {
		keep = 1
	}
	dir := filepath.Join(a.dataDir, "backups")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "yupic-backup-") && strings.HasSuffix(e.Name(), ".zip") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for len(names) > keep {
		_ = os.Remove(filepath.Join(dir, names[0]))
		names = names[1:]
	}
}

// createBackupLocked assumes a.mu write lock is held.
func (a *App) createBackupLocked(prefix string) (string, error) {
	now := time.Now()
	ts := now.Format("20060102-150405")
	name := prefix + ts + ".zip"
	backupDir := filepath.Join(a.dataDir, "backups")
	finalPath := filepath.Join(backupDir, name)
	if _, err := os.Stat(finalPath); err == nil {
		name = prefix + ts + "-" + randomHex(3) + ".zip"
		finalPath = filepath.Join(backupDir, name)
	}
	snapPath := filepath.Join(a.dataDir, "temp", "snap-"+randomHex(8)+".db")
	_ = os.Remove(snapPath)
	if _, err := a.db.Exec(fmt.Sprintf("VACUUM INTO '%s'", strings.ReplaceAll(snapPath, "'", "''"))); err != nil {
		return "", fmt.Errorf("创建数据库快照失败：%w", err)
	}
	defer os.Remove(snapPath)
	snapInfo, err := os.Stat(snapPath)
	if err != nil {
		return "", err
	}
	free, _ := diskFreeBytes(a.dataDir)
	if free < uint64(snapInfo.Size())*2+64<<20 {
		return "", errors.New("磁盘空间不足，无法创建备份")
	}
	var picsCount, localCount, r2Count, tokenCount int
	_ = a.db.QueryRow(`SELECT count(*) FROM pics`).Scan(&picsCount)
	_ = a.db.QueryRow(`SELECT count(*) FROM pics WHERE storage='r2'`).Scan(&r2Count)
	_ = a.db.QueryRow(`SELECT count(*) FROM pics WHERE storage<>'r2'`).Scan(&localCount)
	_ = a.db.QueryRow(`SELECT count(*) FROM tokens`).Scan(&tokenCount)
	_, secretErr := os.Stat(filepath.Join(a.dataDir, "secret.key"))
	manifest := backupManifest{
		Version:           Version,
		CreatedAt:         now.UnixMilli(),
		Schema:            2,
		Pics:              picsCount,
		LocalPics:         localCount,
		R2Pics:            r2Count,
		Tokens:            tokenCount,
		HasSecretKey:      secretErr == nil,
		HasBranding:       true,
		IncludesR2Objects: false,
		Scope:             backupScope,
		Format:            "yupic-backup-v2",
	}
	mb, _ := json.MarshalIndent(manifest, "", "  ")

	tmpZip := filepath.Join(a.dataDir, "temp", "backup-"+randomHex(8)+".zip")
	zf, err := os.Create(tmpZip)
	if err != nil {
		return "", err
	}
	zw := zip.NewWriter(zf)
	addBytes := func(name string, data []byte) error {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.Modified = now
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	addFile := func(rel, zipName string) error {
		abs, err := a.dataPath(rel)
		if err != nil {
			return err
		}
		f, err := os.Open(abs)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			return nil
		}
		hdr, err := zip.FileInfoHeader(st)
		if err != nil {
			return err
		}
		hdr.Name = zipName
		hdr.Method = zip.Deflate
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, f)
		return err
	}
	cleanup := func() {
		_ = zw.Close()
		_ = zf.Close()
		_ = os.Remove(tmpZip)
	}
	if err := addBytes("manifest.json", mb); err != nil {
		cleanup()
		return "", err
	}
	// Add the consistent VACUUM INTO snapshot, never the live database file.
	if e := func() error {
		f, err := os.Open(snapPath)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		hdr, err := zip.FileInfoHeader(st)
		if err != nil {
			return err
		}
		hdr.Name = "yupic.db"
		hdr.Method = zip.Deflate
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, f)
		return err
	}(); e != nil {
		cleanup()
		return "", e
	}
	if err := addFile("secret.key", "secret.key"); err != nil {
		cleanup()
		return "", err
	}
	for _, top := range []string{"uploads", "thumbnails", "branding"} {
		root := filepath.Join(a.dataDir, top)
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil
				}
				return err
			}
			if info.IsDir() {
				return nil
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(a.dataDir, path)
			if err != nil {
				return err
			}
			return addFile(filepath.ToSlash(rel), filepath.ToSlash(rel))
		})
		if err != nil {
			cleanup()
			return "", err
		}
	}
	if err := zw.Close(); err != nil {
		_ = zf.Close()
		_ = os.Remove(tmpZip)
		return "", err
	}
	if err := zf.Sync(); err != nil {
		_ = zf.Close()
		_ = os.Remove(tmpZip)
		return "", err
	}
	if err := zf.Close(); err != nil {
		_ = os.Remove(tmpZip)
		return "", err
	}
	if err := os.Rename(tmpZip, finalPath); err != nil {
		_ = os.Remove(tmpZip)
		return "", err
	}
	_ = a.setMeta("last_backup_at", fmt.Sprintf("%d", now.UnixMilli()))
	if prefix == "yupic-backup-" {
		a.pruneBackups(a.getSettings().BackupKeep)
	}
	return name, nil
}

func (a *App) createBackup(prefix string) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.createBackupLocked(prefix)
}

func (a *App) handleBackupList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "items": a.listBackups(), "backupEnabled": a.getSettings().BackupEnabled})
}

func (a *App) handleBackupCreate(w http.ResponseWriter, r *http.Request) {
	a.backupMu.Lock()
	defer a.backupMu.Unlock()
	name, err := a.createBackup("yupic-backup-")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "创建备份失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": a.backupInfoFromFile(name)})
}

func validBackupName(name string) bool {
	if !backupRe.MatchString(name) || strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		return false
	}
	return strings.HasPrefix(name, "yupic-") || strings.HasPrefix(name, "pre-restore-")
}

func (a *App) handleBackupDownload(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if !validBackupName(name) {
		writeErr(w, http.StatusBadRequest, "备份名称无效")
		return
	}
	abs := filepath.Join(a.dataDir, "backups", name)
	f, err := os.Open(abs)
	if err != nil {
		writeErr(w, http.StatusNotFound, "备份不存在")
		return
	}
	defer f.Close()
	st, _ := f.Stat()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, name, st.ModTime(), f)
}

func (a *App) handleBackupDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := parseJSON(r, &req); err != nil || !validBackupName(req.Name) {
		writeErr(w, http.StatusBadRequest, "备份名称无效")
		return
	}
	if err := os.Remove(filepath.Join(a.dataDir, "backups", req.Name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		writeErr(w, http.StatusInternalServerError, "删除备份失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	var zipPath string
	cleanupUpload := func() {}
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, 2<<30)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			writeErr(w, http.StatusBadRequest, "备份文件过大或上传格式错误")
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		f, _, err := r.FormFile("backup")
		if err != nil {
			writeErr(w, http.StatusBadRequest, "未找到备份文件")
			return
		}
		defer f.Close()
		tmp, err := os.CreateTemp(filepath.Join(a.dataDir, "temp"), "restore-upload-")
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "创建临时文件失败")
			return
		}
		zipPath = tmp.Name()
		cleanupUpload = func() { _ = os.Remove(zipPath) }
		if _, err := io.Copy(tmp, io.LimitReader(f, 2<<30+1)); err != nil {
			tmp.Close()
			cleanupUpload()
			writeErr(w, http.StatusBadRequest, "读取备份文件失败")
			return
		}
		tmp.Close()
	} else {
		var req struct {
			Name string `json:"name"`
		}
		if err := parseJSON(r, &req); err != nil || !validBackupName(req.Name) {
			writeErr(w, http.StatusBadRequest, "备份名称无效")
			return
		}
		zipPath = filepath.Join(a.dataDir, "backups", req.Name)
	}
	defer cleanupUpload()

	extractDir, err := os.MkdirTemp(filepath.Join(a.dataDir, "temp"), "restore-")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "创建恢复临时目录失败")
		return
	}
	defer os.RemoveAll(extractDir)
	if err := extractBackupZip(zipPath, extractDir, a.dataDir); err != nil {
		writeErr(w, http.StatusBadRequest, "备份完整性校验失败："+err.Error())
		return
	}
	manifest, picsCount, err := validateRestoreDir(extractDir)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "备份内容校验失败："+err.Error())
		return
	}
	// Ensure all local image files referenced by DB are present and intact.
	if err := verifyRestoredPics(extractDir, picsCount); err != nil {
		writeErr(w, http.StatusBadRequest, "备份图片校验失败："+err.Error())
		return
	}

	// Reject concurrent restores, stop accepting new data requests, then wait
	// for every in-flight data operation (uploads, deletes, downloads, cleanup,
	// settings, tokens, backup create) to release its read lock before swapping.
	if !a.restoring.CompareAndSwap(false, true) {
		writeErr(w, http.StatusConflict, "已有恢复任务正在进行")
		return
	}
	defer a.restoring.Store(false)
	a.dataMu.Lock()
	defer a.dataMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()

	// Keep a safety copy of current data first (under the write lock).
	safety, err := a.createBackupLocked("pre-restore-")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "创建恢复前安全备份失败："+err.Error())
		return
	}
	oldDir := filepath.Join(a.dataDir, "temp", "old-"+randomHex(6))
	if err := os.MkdirAll(oldDir, 0700); err != nil {
		writeErr(w, http.StatusInternalServerError, "准备恢复失败")
		return
	}
	moveNames := []string{"yupic.db", "yupic.db-wal", "yupic.db-shm", "uploads", "thumbnails", "branding", "secret.key"}
	moved := []string{}
	installed := []string{}
	// Close SQLite before touching the database/WAL files so no pending write
	// or checkpoint can land in the old or newly restored files.
	if err := a.db.Close(); err != nil {
		log.Printf("restore: close db failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "关闭数据库失败，未修改数据")
		return
	}
	moveOld := func() error {
		for _, n := range moveNames {
			src := filepath.Join(a.dataDir, n)
			if _, err := os.Stat(src); err == nil {
				if err := os.Rename(src, filepath.Join(oldDir, n)); err != nil {
					return err
				}
				moved = append(moved, n)
			}
		}
		return nil
	}
	rollback := func() error {
		var errs []string
		if a.db != nil {
			_ = a.db.Close()
		}
		// Remove only entries that came from the backup; untouched originals
		// (e.g. a file whose moveOld rename failed) must not be deleted.
		for _, n := range installed {
			if err := os.RemoveAll(filepath.Join(a.dataDir, n)); err != nil {
				errs = append(errs, fmt.Sprintf("remove %s: %v", n, err))
			}
		}
		installed = nil
		for _, n := range moved {
			_ = os.RemoveAll(filepath.Join(a.dataDir, n))
			if err := os.Rename(filepath.Join(oldDir, n), filepath.Join(a.dataDir, n)); err != nil {
				errs = append(errs, fmt.Sprintf("restore %s: %v", n, err))
			}
		}
		if err := a.reopenDB(); err != nil {
			errs = append(errs, fmt.Sprintf("reopen db: %v", err))
		} else {
			if err := a.loadSettings(); err != nil {
				errs = append(errs, fmt.Sprintf("load settings: %v", err))
			}
			if err := a.initSecretKey(); err != nil {
				errs = append(errs, fmt.Sprintf("load secret key: %v", err))
			}
		}
		if len(errs) > 0 {
			log.Printf("restore rollback incomplete, old data kept at %s: %s", oldDir, strings.Join(errs, "; "))
			return errors.New(strings.Join(errs, "; "))
		}
		_ = os.RemoveAll(oldDir)
		return nil
	}
	rollbackAndFail := func(status int, msg string) {
		if rbErr := rollback(); rbErr != nil {
			log.Printf("restore failed (%s) and rollback had errors: %v", msg, rbErr)
			writeErr(w, http.StatusInternalServerError, msg+"；回滚未完全成功，旧数据保留在 "+filepath.ToSlash(filepath.Join("temp", filepath.Base(oldDir))))
			return
		}
		writeErr(w, status, msg)
	}
	if err := moveOld(); err != nil {
		log.Printf("restore: move old data failed: %v", err)
		rollbackAndFail(http.StatusInternalServerError, "切换数据失败，已回滚")
		return
	}
	// Move restored data into place. Only yupic.db is mandatory; uploads,
	// thumbnails, branding and secret.key may legitimately be absent in an
	// empty backup and are recreated as empty directories when missing.
	restoreNames := []string{"yupic.db", "uploads", "thumbnails", "branding", "secret.key"}
	for _, n := range restoreNames {
		src := filepath.Join(extractDir, n)
		if _, err := os.Stat(src); err != nil {
			if n == "yupic.db" {
				rollbackAndFail(http.StatusBadRequest, "备份缺少必要数据："+n)
				return
			}
			if n == "secret.key" {
				continue
			}
			dst := filepath.Join(a.dataDir, n)
			if err := os.MkdirAll(dst, 0700); err != nil {
				rollbackAndFail(http.StatusInternalServerError, "恢复数据失败，已回滚")
				return
			}
			installed = append(installed, n)
			continue
		}
		if err := os.Rename(src, filepath.Join(a.dataDir, n)); err != nil {
			rollbackAndFail(http.StatusInternalServerError, "恢复数据失败，已回滚")
			return
		}
		installed = append(installed, n)
	}
	if err := os.MkdirAll(filepath.Join(a.dataDir, "uploads"), 0700); err != nil {
		rollbackAndFail(http.StatusInternalServerError, "恢复数据失败，已回滚")
		return
	}
	if err := a.reopenDB(); err != nil {
		rollbackAndFail(http.StatusInternalServerError, "恢复后的数据库无法打开，已回滚")
		return
	}
	if err := a.loadSettings(); err != nil {
		rollbackAndFail(http.StatusInternalServerError, "恢复后的设置无法读取，已回滚")
		return
	}
	if err := a.initSecretKey(); err != nil {
		rollbackAndFail(http.StatusInternalServerError, "恢复后的密钥无法读取，已回滚")
		return
	}
	_ = os.RemoveAll(oldDir)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "message": "恢复完成，请重新登录", "pics": picsCount, "r2Pics": manifest.R2Pics,
		"includesR2Objects": false, "scope": backupScope, "version": manifest.Version, "safetyBackup": safety,
	})
}
func extractBackupZip(zipPath, dstDir, dataDir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return errors.New("不是有效的 ZIP 文件")
	}
	defer zr.Close()
	if len(zr.File) > 200000 {
		return errors.New("备份文件条目过多")
	}
	free, _ := diskFreeBytes(dataDir)
	var total uint64
	for _, f := range zr.File {
		name := filepath.ToSlash(f.Name)
		if strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
			return errors.New("备份包含不安全路径")
		}
		allowed := name == "manifest.json" || name == "yupic.db" || name == "secret.key" ||
			strings.HasPrefix(name, "uploads/") || strings.HasPrefix(name, "thumbnails/") || strings.HasPrefix(name, "branding/")
		if !allowed {
			return errors.New("备份包含未知文件：" + name)
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return errors.New("备份包含符号链接")
		}
		if f.FileInfo().IsDir() {
			continue
		}
		total += f.UncompressedSize64
		if total > free+uint64(128<<20) {
			return errors.New("备份解压所需空间超过可用磁盘")
		}
	}
	for _, f := range zr.File {
		name := filepath.ToSlash(f.Name)
		if f.FileInfo().IsDir() {
			continue
		}
		clean, err := safeRel(name)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, filepath.FromSlash(clean))
		if !strings.HasPrefix(target, filepath.Clean(dstDir)+string(os.PathSeparator)) {
			return errors.New("备份路径越界")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			rc.Close()
			return err
		}
		n, cpErr := io.Copy(out, io.LimitReader(rc, int64(f.UncompressedSize64)+1))
		closeErr := out.Close()
		rc.Close()
		if cpErr != nil {
			return cpErr
		}
		if n != int64(f.UncompressedSize64) {
			return errors.New("备份条目大小与 ZIP 声明不一致")
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func validateRestoreDir(dir string) (backupManifest, int, error) {
	var manifest backupManifest
	mb, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return manifest, 0, errors.New("缺少 manifest.json")
	}
	if err := json.Unmarshal(mb, &manifest); err != nil || manifest.Format != "yupic-backup-v2" {
		return manifest, 0, errors.New("备份清单格式不受支持")
	}
	dbPath := filepath.Join(dir, "yupic.db")
	if _, err := os.Stat(dbPath); err != nil {
		return manifest, 0, errors.New("缺少数据库文件")
	}
	db, err := sql.Open("sqlite3", "file:"+dbPath+"?mode=ro&immutable=1")
	if err != nil {
		return manifest, 0, err
	}
	defer db.Close()
	var check string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		return manifest, 0, errors.New("SQLite 完整性检查未通过")
	}
	for _, table := range []string{"pics", "settings", "admins", "meta", "tokens"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n == 0 {
			return manifest, 0, errors.New("备份数据库缺少数据表：" + table)
		}
	}
	var hasContent int
	_ = db.QueryRow(`SELECT count(*) FROM pragma_table_info('pics') WHERE name='content'`).Scan(&hasContent)
	if hasContent > 0 {
		return manifest, 0, errors.New("备份数据库为旧版结构，请先升级后再备份")
	}
	var count, r2Count int
	if err := db.QueryRow(`SELECT count(*) FROM pics`).Scan(&count); err != nil {
		return manifest, 0, err
	}
	if err := db.QueryRow(`SELECT count(*) FROM pics WHERE storage='r2'`).Scan(&r2Count); err != nil {
		return manifest, 0, err
	}
	if manifest.Pics != count {
		return manifest, 0, fmt.Errorf("图片数量与清单不一致（清单 %d，数据库 %d）", manifest.Pics, count)
	}
	manifest.LocalPics = count - r2Count
	manifest.R2Pics = r2Count
	manifest.IncludesR2Objects = false
	if manifest.Scope == "" {
		manifest.Scope = backupScope
	}
	if st, err := os.Stat(filepath.Join(dir, "secret.key")); err == nil {
		if st.Size() != 32 {
			return manifest, 0, errors.New("备份中的 secret.key 长度无效")
		}
	} else if r2Count > 0 {
		return manifest, 0, errors.New("备份包含 R2 图片索引但缺少 secret.key，无法解密 R2 配置")
	}
	var admins int
	_ = db.QueryRow(`SELECT count(*) FROM admins`).Scan(&admins)
	if admins != 1 {
		return manifest, 0, errors.New("管理员账号数据异常")
	}
	return manifest, count, nil
}

func verifyRestoredPics(dir string, expected int) error {
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "yupic.db")+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id,path,sha256,size,storage FROM pics`)
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, rel, sha, storage string
		var size int64
		if err := rows.Scan(&id, &rel, &sha, &size, &storage); err != nil {
			return err
		}
		n++
		if storage == "r2" {
			continue
		}
		clean, err := safeRel(rel)
		if err != nil {
			return err
		}
		abs := filepath.Join(dir, filepath.FromSlash(clean))
		fsha, err := sha256File(abs)
		if err != nil {
			return fmt.Errorf("图片 %s 的文件缺失", id)
		}
		if fsha != sha {
			return fmt.Errorf("图片 %s 的文件校验失败", id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n != expected {
		return fmt.Errorf("图片数量校验失败")
	}
	return nil
}

func (a *App) reopenDB() error {
	dsn := "file:" + filepath.Join(a.dataDir, "yupic.db") + "?_busy_timeout=8000&_journal_mode=WAL&_foreign_keys=on"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(4)
	if err := db.Ping(); err != nil {
		db.Close()
		return err
	}
	a.db = db
	return nil
}

// Scheduled backup loop.
func (a *App) startBackupScheduler(stop <-chan struct{}) {
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		check := func() {
			s := a.getSettings()
			if !s.BackupEnabled {
				return
			}
			last := int64(0)
			a.mu.RLock()
			lastRaw := a.getMeta("last_backup_at")
			a.mu.RUnlock()
			fmt.Sscanf(lastRaw, "%d", &last)
			interval := time.Duration(s.BackupIntervalHours) * time.Hour
			if last > 0 && time.Since(time.UnixMilli(last)) < interval {
				return
			}
			a.backupMu.Lock()
			defer a.backupMu.Unlock()
			// Re-check after acquiring lock.
			if _, err := a.createBackup("yupic-backup-"); err != nil {
				log.Printf("scheduled backup failed: %v", err)
			} else {
				log.Printf("scheduled backup completed")
			}
		}
		// Initial check shortly after startup.
		select {
		case <-time.After(30 * time.Second):
			check()
		case <-stop:
			return
		}
		for {
			select {
			case <-ticker.C:
				check()
			case <-stop:
				return
			}
		}
	}()
}

var _ = bytes.NewReader
