# 升级指南：Alpha.1.1 → Alpha.2

本文档说明从 YuPic 1.0.0-alpha.1.1（BLOB 数据库）升级到 1.0.0-alpha.2（文件存储）的步骤、验证项与回滚方式。升级不会删除旧数据：迁移完成后原始 BLOB 仍保留在 `pics_legacy` 表中，直到管理员显式清理。

## 1. 升级前准备

1. 停止服务：`docker compose stop`（或在宝塔中停止容器）。
2. 备份整个数据目录与 `.env`：
   ```sh
   cd /opt/yupic
   ts=$(date +%Y%m%d-%H%M%S)
   tar -czf "/root/yupic-backup-$ts.tar.gz" data .env
   ```
3. 确认磁盘可用空间：迁移需要至少 `3 × 数据库大小 + 64 MiB` 的空闲空间，否则服务会拒绝启动并给出明确错误，原始数据不受影响。
4. 确认当前镜像/源码版本，建议保留一份 Alpha.1.1 可执行文件或镜像用于回滚。

## 2. 环境变量变化

| 变量 | Alpha.1.1 | Alpha.2 | 说明 |
| --- | --- | --- | --- |
| `YP_ADMIN` | 管理员密码 | 首次启动初始化管理员密码（默认用户名 `admin`） | 仅当数据库无管理员时使用；之后修改密码请在后台“账号设置”中操作，环境变量不会覆盖已保存账号 |
| `YP_UPLOAD` | 上传密码 | 已废弃，兼容保留 | 仍可保留在 `.env` 中，Alpha.2 会忽略并输出启动提示；公开上传由后台“公开上传”开关控制 |
| `YP_ADMIN_USER` | — | 可选 | 首次初始化管理员用户名（3–32 位字母、数字、点、下划线、连字符） |
| `YP_ADDR` | 监听地址 | 同左 | 默认 `127.0.0.1:8097` |
| `YP_DATA` | 数据目录 | 同左 | 默认 `data` |
| `YP_TRUSTED_PROXIES` | — | 新增可选 | 可信反向代理 IP/CIDR，逗号分隔（如 `127.0.0.1,::1`） |
| `YP_TRUST_CLOUDFLARE` | — | 新增可选 | 设为 `1` 时，来自可信代理的请求优先使用 `CF-Connecting-IP` |

## 3. 迁移过程

1. 启动 Alpha.2 容器/进程。程序检测到 `pics` 表包含 `content` BLOB 列时自动执行迁移：
   - 校验磁盘空间；
   - 使用 `VACUUM INTO` 创建迁移前备份 `data/backups/yupic-pre-alpha2-<时间>.db`；
   - 将每条 BLOB 写入 `data/uploads/YYYY/MM/<id>.<ext>`（已有同名同 SHA 文件会复用，损坏/错误的旧文件会被正确内容覆盖）；
   - 生成缩略图到 `data/thumbnails/`；
   - 逐条校验导出文件 SHA-256 与原始 BLOB 一致、数量一致；
   - 在单个 SQLite 事务中把 `pics` 改名为 `pics_legacy`，把新表切换为 `pics`；
   - 记录 `schema_version=2`、`migration_stats` 和 `data/backups/migration-<时间>.log`。
2. 迁移完成后：
   - 图片 ID、文件名、时间戳、内容、访问链接 `/i/<id>` 全部保持不变；
   - 旧图片 `metadata_status` 标记为 `legacy`，可在后台逐张或批量执行隐私清理（清理后 URL 仍不变）；
   - 旧 BLOB 表 `pics_legacy` 保留，后台“旧版数据清理”需二次确认，清理前会自动生成 `yupic-pre-legacy-cleanup-*.zip` 备份。

## 4. 迁移中断与失败处理

- **进程中断/断电**：下次启动会重新执行迁移；旧的 `pics_v2` 临时表会被清理重建，已正确导出的文件会复用，损坏的残留文件会被覆盖，不会重复或丢失数据。
- **单条数据损坏/格式未知**：迁移中止，启动失败；`pics` 原表及 BLOB 保持完整，临时 `pics_v2` 被删除，迁移前备份保留，日志写入 `data/backups/migration-*.log`。修复/删除损坏行后可重新启动继续迁移。
- **磁盘空间不足**：在创建备份和导出前即中止并报错，不修改数据库，不写备份。
- **已存在 `pics_legacy`**：程序拒绝自动迁移并报错，避免覆盖历史数据；请先检查备份并人工确认。

## 5. 升级后验证

1. 访问 `/api/health` 应返回 `"version":"1.0.0-alpha.2"`。
2. 用原 `YP_ADMIN` 密码登录后台（默认用户名 `admin`，除非设置了 `YP_ADMIN_USER`）。
3. 检查图片列表数量、文件名、时间与旧站一致；访问若干旧外链确认内容未变化。
4. 在后台执行一张旧图隐私清理，确认 URL 不变且元数据已清除。
5. 确认 `data/backups/` 中存在迁移前备份，建议另行下载保存。
6. 观察 `data/backups/migration-*.log` 中的迁移统计。

## 6. 回滚到 Alpha.1.1

如必须回滚：

1. 停止 Alpha.2 服务。
2. 恢复升级前的整个 `data` 目录与 `.env`（或仅用 `data/backups/yupic-pre-alpha2-*.db` 替换 `data/yupic.db`，并删除 `yupic.db-wal`、`yupic.db-shm`；同时清理 Alpha.2 生成的 `secret.key` 之外的文件不是必须的，但建议整体恢复目录）。
3. 使用 Alpha.1.1 的二进制/镜像启动。
4. 确认 `/api/health` 与旧外链可用。
5. 注意：Alpha.2 期间新上传的图片、账号改密、API Token、R2 设置等不会回滚到 Alpha.1.1 数据库中，请提前评估。

## 7. 清理旧 BLOB

确认升级稳定且备份已妥善保存后，可在后台执行“旧版数据清理”。该操作会：
- 自动创建 `yupic-pre-legacy-cleanup-*.zip` 完整备份；
- 删除 `pics_legacy` 表并 `VACUUM` 释放数据库空间。

在清理前请勿手动删除 `pics_legacy`。
