# YuPic Alpha.2 HTTP API

基础说明：
- 默认地址 `http://127.0.0.1:8097`，所有接口返回 JSON（图片与备份下载除外）。
- 除 `/api/login` 与 Bearer Token 上传外，所有 POST 请求必须带 `X-YuPic: 1` 请求头（CSRF 防护）；携带 `Origin` 时其主机必须与 `Host` 一致。
- 管理员接口通过登录 Cookie `yp_admin`（HttpOnly、SameSite=Strict、HTTPS 下 Secure）认证。
- API Token 仅可用于上传，不能访问任何管理接口。
- 错误响应通常为 `{"ok":false,"error":"中文错误信息"}`；Token 上传错误为 `{"success":false,"error":"..."}`。

## 公共接口

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | `/api/health` | 健康检查：`{"ok":true,"version":"1.0.0-alpha.2","time":"...","uptimeSec":...}` |
| GET/POST | `/api/site` | 站点公开配置（站点名、图标、公开上传开关、限制、格式，以及当前调用方实际可用的 `uploadConcurrency`） |
| GET/HEAD | `/i/<id>` | 原图，带 `ETag`，支持 `If-None-Match` 返回 304 |
| GET | `/theme.js` | 主题初始化脚本 |
| GET | `/branding/<name>` | 自定义品牌图片 |

## 认证

### 登录
`POST /api/login`（无需 `X-YuPic` 头）

```json
{"username":"admin","password":"your-password","remember":false}
```

成功设置 Cookie `yp_admin` 并返回 `{"ok":true,"username":"admin"}`；失败统一返回 401 `用户名或密码错误`；同一 IP 连续 8 次失败锁定 15 分钟（429，带 `Retry-After`）。

### 会话
- `POST /api/session`：返回 `{"ok":true,"admin":bool,"publicUpload":bool,"username":"..."}`。
- `POST /api/logout`：清除当前会话。
- `POST /api/account/update`：修改用户名/密码，请求体 `{currentPassword, username, newPassword, confirmPassword}`；修改密码后其他会话全部失效，当前会话保持登录。
- `POST /api/account/logout-others`：注销除当前会话外的全部管理员会话。

## 上传

### 匿名 / 管理员上传
`POST /api/upload`（multipart/form-data，字段 `image` 或 `file`）

- 带管理员 Cookie：管理员上传，不受匿名限流/容量限制。
- 无 Cookie：匿名上传，需后台开启“公开上传”，受 `ipPerMinute`、`ipDailyMB`、`siteDailyMB`、`maxConcurrency` 限制；匿名并发上限为 `ceil(maxConcurrency/2)`，剩余槽位保留给管理员/Token。`/api/site` 返回当前调用方实际可用的 `uploadConcurrency`。每日容量在请求开始时预留，提交时与用量写入在同一临界区完成，取消/失败自动释放。
- 带 `Authorization: Bearer yp_...`：等同 Token 上传（无需 Cookie 与 `X-YuPic` 头）。

成功响应：

```json
{
  "ok": true,
  "id": "...",
  "name": "photo.jpg",
  "url": "https://pic.example.com/i/<id>",
  "thumbUrl": "https://pic.example.com/t/<id>?v=...",
  "size": 12345,
  "width": 320,
  "height": 200,
  "kind": "jpeg",
  "mime": "image/jpeg",
  "createdAt": 1700000000000,
  "updatedAt": 1700000000000,
  "replaced": false
}
```

常见状态码：400 参数/空文件、403 公开上传关闭/CSRF、413 超过大小或像素限制、415 格式不支持/损坏/SVG、422 处理失败、429 限流/并发繁忙、507 磁盘空间不足、502 存储失败。

### Token 上传
`POST /api/v1/upload`（或 `/api/upload` + Bearer），字段 `image` 或 `file`，请求头 `Authorization: Bearer yp_...`。

成功响应兼容 PicGo：

```json
{
  "success": true,
  "url": "https://pic.example.com/i/<id>",
  "id": "...",
  "name": "photo.jpg",
  "size": 12345,
  "width": 320,
  "height": 200,
  "type": "image/jpeg",
  "data": { "...": "同 /api/upload 字段" }
}
```

Token 无效、过期、禁用均返回 401。

### 替换图片
`POST /api/replace?id=<id>`（管理员 Cookie，multipart `image`）

保持 ID 与 URL 不变，更新内容、尺寸、SHA-256 与 ETag；旧文件在成功后删除。返回字段同上，`replaced: true`。

### 缩略图
`GET /t/<id>`（仅管理员 Cookie）。未授权返回 401；缩略图最长边 480px，透明图输出 PNG，其余输出 JPEG。

## 图片管理（管理员）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/api/list` | 图片列表 `{ok,items,total,origin}` |
| POST | `/api/delete?id=<id>` | 删除图片与缩略图（无回收站） |
| POST | `/api/cleanup/one?id=<id>[&force=1]` | 单张隐私清理；`force=1` 可对已清理图片重新处理；URL 不变 |
| POST | `/api/cleanup/batch` | 批量清理 `{ids:[...], all:bool, force:bool}`，返回统计与逐条结果 |
| POST | `/api/legacy/status` | 旧版 `pics_legacy` 状态 |
| POST | `/api/legacy/cleanup` | 清理旧 BLOB，需 `{confirm:true}`；清理前自动备份 |

## 设置与品牌

- `POST /api/settings/get`：读取设置（R2 密钥不回显，仅返回 `r2SecretKeySet`）。
- `POST /api/settings/save`：部分更新设置（JSON 字段同 `Settings`，如 `publicUpload`、`maxSizeMB`、`maxFiles`、`maxConcurrency`、`ipPerMinute`、`ipDailyMB`、`siteDailyMB`、`maxPixelsMP`、`minFreeMB`、`allowedFormats`、`autoCompress`、`compressQuality`、`autoWebP`、`maxWidth`、`heicConvert`、`sessionHours`、`rememberDays`、`defaultStorage`、R2 配置、备份配置、站点名称/主题等）；R2 密钥可传 `r2SecretKey`，传 `clearR2Secret:true` 清除。
- `POST /api/branding/upload`：上传品牌图片（multipart，`type=logo|icon`，文件字段 `file`，PNG/JPG/WebP，图标额外支持 ICO，最大 2 MiB）。
- `POST /api/branding/reset`：恢复默认品牌资源。

## API Token（管理员）

- `POST /api/tokens/list`：列表，仅返回前缀，不返回明文。
- `POST /api/tokens/create`：`{name, expiresDays}`（0 表示永不过期，最大 3650 天），仅创建时返回一次明文 `token`（`yp_` 开头）。
- `POST /api/tokens/toggle`：`{id, disabled}` 启用/禁用。
- `POST /api/tokens/delete`：`{id}` 删除。

## R2 与存储迁移（管理员）

- `POST /api/r2/test`：测试 R2/S3 连接（可携带临时配置覆盖已保存配置）。
- `POST /api/storage/migrate/one`：迁移单张图片 `{id, target:"local"|"r2"}`。
- `POST /api/storage/migrate/batch`：批量迁移 `{target:"local"|"r2", all:bool, ids:[...]}`，返回成功/失败统计。

## 备份（管理员）

- `POST /api/backup/list`：备份列表 `{ok,items,backupEnabled}`。
- `POST /api/backup/create`：立即创建备份（ZIP：`manifest.json`、`yupic.db` 快照、`secret.key`、本地 `uploads/`、`thumbnails/`、`branding/`）。**不包含 R2 桶内对象**；`manifest.json` 提供 `includesR2Objects:false`、`localPics`、`r2Pics` 与 `scope` 说明。
- `GET /api/backup/download?name=<name>`：下载备份（管理员 Cookie）。
- `POST /api/backup/restore`：上传备份 ZIP（multipart `backup`）或 `{name}` 恢复；恢复前自动生成 `pre-restore` 备份；恢复期间其他数据接口返回 `503`，进行中的请求完成后才切换数据，失败自动回滚旧数据库/文件；完成后需重新登录。响应包含 `r2Pics`、`includesR2Objects:false` 与 `scope`。
- `POST /api/backup/delete`：`{name}` 删除备份。

## 客户端 IP 与反向代理

- 未配置 `YP_TRUSTED_PROXIES` 时，仅使用 TCP 对端地址，忽略 `X-Forwarded-For` / `X-Real-IP` / `CF-Connecting-IP`。
- 配置可信代理后：若 `YP_TRUST_CLOUDFLARE=1` 且存在 `CF-Connecting-IP`，优先使用该值；否则从右向左解析 `X-Forwarded-For`，跳过可信代理，取第一个不可信地址；再退回 `X-Real-IP` 与对端地址。
- 仅在请求来自可信代理时信任 `X-Forwarded-Proto: https`，用于生成 `https://` 外链与 `Secure` Cookie。
