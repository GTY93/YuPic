package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"image"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type migrationStats struct {
	StartedAt   int64  `json:"startedAt"`
	FinishedAt  int64  `json:"finishedAt"`
	Total       int    `json:"total"`
	Migrated    int    `json:"migrated"`
	Thumbnails  int    `json:"thumbnails"`
	Bytes       int64  `json:"bytes"`
	BackupFile  string `json:"backupFile"`
	LegacyTable bool   `json:"legacyTable"`
}

// migrateLegacy converts the Alpha.1.x BLOB schema into file storage without
// deleting or altering the original BLOB table. The switch is a single SQLite
// transaction after every exported file has been verified.
func (a *App) migrateLegacy() error {
	start := time.Now()
	log.Printf("检测到 Alpha.1.x 数据库，开始无损迁移到文件存储")
	dbPath := filepath.Join(a.dataDir, "yupic.db")
	var dbSize int64
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		if st, err := os.Stat(p); err == nil {
			dbSize += st.Size()
		}
	}
	free, err := diskFreeBytes(a.dataDir)
	if err != nil {
		return err
	}
	need := uint64(dbSize*3 + 64<<20)
	if free < need {
		return fmt.Errorf("迁移磁盘空间不足：需要至少 %s 可用，当前 %s", formatBytes(int64(need)), formatBytes(int64(free)))
	}

	// 1. Pre-migration backup.
	ts := time.Now().Format("20060102-150405")
	backupRel := filepath.ToSlash(filepath.Join("backups", "yupic-pre-alpha2-"+ts+".db"))
	backupAbs, _ := a.dataPath(backupRel)
	if _, err := os.Stat(backupAbs); err == nil {
		backupRel = filepath.ToSlash(filepath.Join("backups", "yupic-pre-alpha2-"+ts+"-"+randomHex(3)+".db"))
		backupAbs, _ = a.dataPath(backupRel)
	}
	if _, err := a.db.Exec(fmt.Sprintf("VACUUM INTO '%s'", strings.ReplaceAll(backupAbs, "'", "''"))); err != nil {
		return fmt.Errorf("创建迁移前备份失败：%w", err)
	}
	log.Printf("迁移前备份已创建：%s", backupRel)

	// 2. Ensure auxiliary tables exist and build a fresh pics_v2 table.
	if err := a.createSchema(); err != nil {
		return err
	}
	_, _ = a.db.Exec(`DROP TABLE IF EXISTS pics_v2`)
	_, err = a.db.Exec(`CREATE TABLE pics_v2(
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
	)`)
	if err != nil {
		return err
	}
	var legacyExists int
	_ = a.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='pics_legacy'`).Scan(&legacyExists)
	if legacyExists > 0 {
		return fmt.Errorf("数据库中已存在 pics_legacy，无法自动迁移，请先检查备份")
	}

	type rowData struct {
		id, name, kind string
		stamp          int64
		content        []byte
	}
	idRows, err := a.db.Query(`SELECT id FROM pics ORDER BY stamp ASC, id ASC`)
	if err != nil {
		return err
	}
	var ids []string
	for idRows.Next() {
		var id string
		if err := idRows.Scan(&id); err != nil {
			idRows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := idRows.Err(); err != nil {
		idRows.Close()
		return err
	}
	idRows.Close()

	stats := migrationStats{StartedAt: start.UnixMilli(), Total: len(ids), BackupFile: backupRel, LegacyTable: true}
	logPath := filepath.Join(a.dataDir, "backups", "migration-"+ts+".log")
	var logBuf strings.Builder
	logLine := func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		log.Print(line)
		logBuf.WriteString(time.Now().Format(time.RFC3339) + " " + line + "\n")
	}

	failMigration := func(e error) error {
		logLine("迁移失败：%v；旧版 pics 表及原始 BLOB 数据保持完整", e)
		_ = os.WriteFile(logPath, []byte(logBuf.String()), 0600)
		_, _ = a.db.Exec(`DROP TABLE IF EXISTS pics_v2`)
		return e
	}

	for idx, id := range ids {
		var rd rowData
		if err := a.db.QueryRow(`SELECT id,name,kind,stamp,content FROM pics WHERE id=?`, id).Scan(&rd.id, &rd.name, &rd.kind, &rd.stamp, &rd.content); err != nil {
			return failMigration(err)
		}
		if !idRe.MatchString(rd.id) {
			return failMigration(fmt.Errorf("第 %d 条记录 ID 非法：%q", idx+1, rd.id))
		}
		kind := strings.ToLower(rd.kind)
		if kind == "jpg" {
			kind = "jpeg"
		}
		if extForKind(kind) == "bin" {
			if d := detectFormat(rd.content); d == "jpeg" || d == "png" || d == "gif" || d == "webp" {
				kind = d
			} else {
				return failMigration(fmt.Errorf("图片 %s 的格式无法识别：%q", rd.id, rd.kind))
			}
		}
		stamp := rd.stamp
		if stamp <= 0 {
			stamp = nowMillis()
		}
		t := time.UnixMilli(stamp).UTC()
		rel := fmt.Sprintf("uploads/%04d/%02d/%s.%s", t.Year(), int(t.Month()), rd.id, extForKind(kind))
		abs, err := a.dataPath(rel)
		if err != nil {
			return failMigration(err)
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
			return failMigration(err)
		}
		sha := sha256Hex(rd.content)
		reuse := false
		if existing, err := os.ReadFile(abs); err == nil && sha256Hex(existing) == sha {
			reuse = true
		}
		if !reuse {
			tmp := filepath.Join(a.dataDir, "temp", "mig-"+rd.id+"-"+randomHex(4))
			if err := os.WriteFile(tmp, rd.content, 0600); err != nil {
				return failMigration(err)
			}
			if err := os.Rename(tmp, abs); err != nil {
				_ = os.Remove(tmp)
				return failMigration(err)
			}
		}
		// Verify exported file integrity.
		fileSha, err := sha256File(abs)
		if err != nil || fileSha != sha {
			return failMigration(fmt.Errorf("图片 %s 导出后 SHA-256 校验失败", rd.id))
		}
		w, h := 0, 0
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(rd.content)); err == nil {
			w, h = cfg.Width, cfg.Height
		}
		thumbRel := ""
		if w > 0 && h > 0 {
			if tb, ext, err := makeThumb(rd.content, kind, filepath.Join(a.dataDir, "temp"), context.Background()); err == nil {
				thumbRel = fmt.Sprintf("thumbnails/%04d/%02d/%s.%s", t.Year(), int(t.Month()), rd.id, ext)
				tabs, _ := a.dataPath(thumbRel)
				if err := os.MkdirAll(filepath.Dir(tabs), 0700); err == nil {
					_ = os.WriteFile(tabs, tb, 0600)
					stats.Thumbnails++
				}
			}
		}
		_, err = a.db.Exec(`INSERT INTO pics_v2(id,name,kind,size,width,height,stamp,created_at,updated_at,path,thumb_path,sha256,storage,metadata_status)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			rd.id, rd.name, kind, int64(len(rd.content)), w, h, stamp, stamp, stamp, rel, thumbRel, sha, "local", "legacy")
		if err != nil {
			return failMigration(err)
		}
		stats.Migrated++
		stats.Bytes += int64(len(rd.content))
		if stats.Migrated%20 == 0 || stats.Migrated == len(ids) {
			logLine("迁移进度 %d/%d", stats.Migrated, len(ids))
		}
	}

	// 3. Verify count and every exported file against the original BLOB.
	var countV2 int
	if err := a.db.QueryRow(`SELECT count(*) FROM pics_v2`).Scan(&countV2); err != nil {
		return failMigration(err)
	}
	if countV2 != len(ids) {
		return failMigration(fmt.Errorf("迁移校验失败：原 %d 张，新表 %d 张", len(ids), countV2))
	}
	verifyRows, err := a.db.Query(`SELECT id,content FROM pics`)
	if err != nil {
		return failMigration(err)
	}
	verified := 0
	for verifyRows.Next() {
		var id string
		var content []byte
		if err := verifyRows.Scan(&id, &content); err != nil {
			verifyRows.Close()
			return failMigration(err)
		}
		var path, sha string
		if err := a.db.QueryRow(`SELECT path,sha256 FROM pics_v2 WHERE id=?`, id).Scan(&path, &sha); err != nil {
			verifyRows.Close()
			return failMigration(fmt.Errorf("新表缺少图片 %s", id))
		}
		if sha256Hex(content) != sha {
			verifyRows.Close()
			return failMigration(fmt.Errorf("图片 %s 校验值不一致", id))
		}
		abs, _ := a.dataPath(path)
		fsha, err := sha256File(abs)
		if err != nil || fsha != sha {
			verifyRows.Close()
			return failMigration(fmt.Errorf("图片 %s 文件内容与原始 BLOB 不一致", id))
		}
		verified++
	}
	verifyRows.Close()
	if verified != len(ids) {
		return failMigration(fmt.Errorf("迁移验证数量不一致：%d != %d", verified, len(ids)))
	}

	// 4. Atomic switch. Old BLOBs stay in pics_legacy for manual cleanup.
	tx, err := a.db.Begin()
	if err != nil {
		return failMigration(err)
	}
	if _, err := tx.Exec(`ALTER TABLE pics RENAME TO pics_legacy`); err != nil {
		_ = tx.Rollback()
		return failMigration(err)
	}
	if _, err := tx.Exec(`ALTER TABLE pics_v2 RENAME TO pics`); err != nil {
		_ = tx.Rollback()
		return failMigration(err)
	}
	stats.FinishedAt = nowMillis()
	statsJSON, _ := json.Marshal(stats)
	if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES('schema_version','2') ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		_ = tx.Rollback()
		return failMigration(err)
	}
	if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES('migration_stats',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(statsJSON)); err != nil {
		_ = tx.Rollback()
		return failMigration(err)
	}
	if err := tx.Commit(); err != nil {
		return failMigration(err)
	}
	logLine("迁移完成：%d 张图片，%d 个缩略图，共 %s；旧数据保留在 pics_legacy，备份：%s", stats.Migrated, stats.Thumbnails, formatBytes(stats.Bytes), backupRel)
	logLine("原有外链 /i/{id} 保持不变；历史图片标记为 legacy，可在后台执行隐私元数据清理")
	_ = os.WriteFile(logPath, []byte(logBuf.String()), 0600)
	return nil
}

// dropLegacyBLOBs removes pics_legacy only after an explicit admin action.
func (a *App) dropLegacyBLOBs() (map[string]any, error) {
	var exists int
	_ = a.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='pics_legacy'`).Scan(&exists)
	if exists == 0 {
		return map[string]any{"dropped": false, "message": "未发现旧版数据表"}, nil
	}
	var count int
	var total sql.NullInt64
	_ = a.db.QueryRow(`SELECT count(*), COALESCE(SUM(length(content)),0) FROM pics_legacy`).Scan(&count, &total)
	name, err := a.createBackupLocked("yupic-pre-legacy-cleanup-")
	if err != nil {
		return nil, fmt.Errorf("清理前备份失败：%w", err)
	}
	if _, err := a.db.Exec(`DROP TABLE pics_legacy`); err != nil {
		return nil, err
	}
	_, _ = a.db.Exec(`VACUUM`)
	return map[string]any{"dropped": true, "rows": count, "bytes": total.Int64, "backup": name}, nil
}

var _ = log.Printf
