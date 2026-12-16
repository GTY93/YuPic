# YuPic 1.0.0-alpha.2 · 最终修复验证报告

本报告只记录本次最终修复后**实际执行**的命令与结果，并严格区分「实际通过」「实际未通过」「未验证」。未执行或受环境限制的项目不会计为通过。

- 验证日期：2026-12-17（UTC+8）
- 源码版本：`1.0.0-alpha.2`（`Version` 常量与 `/api/health` 一致，未升级版本号）
- 工作方式：基于用户提供的 Alpha.2 Release 源码直接修复；未创建新分支，保留现有 UI、品牌图标、数据库结构、Docker 部署方式与旧图片外链
- 本地环境：Ubuntu 22.04 沙箱 / Go 1.24.6 / Node 22.22.3 / Python 3.11 / libvips 8.15.1 / Chromium（Playwright）/ Docker 27.5.1（vfs）
- CI 目标环境：`ubuntu-latest`、Node 24、Go 1.24.6+、libvips-tools、Chromium（Playwright）

---

## 1. 测试总览

| 项目 | 结果 | 实际命令 / 说明 |
| --- | --- | --- |
| Go 静态检查 | **实际通过** | `go vet ./...` |
| Go 单元测试（含 race） | **实际通过**（17 个测试函数） | `go test -race ./...` |
| 前端类型检查 | **实际通过** | `npm run typecheck` |
| 前端生产构建 | **实际通过** | `npm run build`（`dist/assets/index-DORZbhFl.js`） |
| 冒烟测试 | **实际通过** | `python3 tests/smoke.py`（race 插桩二进制） |
| 完整集成测试（含慢速定时备份） | **实际通过**（29 条 PASS 断言） | `python3 tests/integration.py`（race 插桩二进制，`GORACE=halt_on_error=1`） |
| 前端真实 Chromium E2E | **实际通过**（16/16） | `python3 tests/frontend_e2e.py`（race 插桩二进制） |
| Docker 镜像构建 | **实际通过**（含沙箱代理 CA 注入，见 5） | `docker build --network=host --secret id=ca,... -t yupic:alpha2-final .` |
| Docker 镜像契约 | **实际通过** | UID/GID 1000:1000、`YP_ADDR=0.0.0.0:8097`、端口 8097、`/app/data`、libvips HEIF/WebP 编解码 |
| Docker 容器功能测试 | **实际通过** | `tests/docker_smoke.py smoke`（7 种格式 + 缩略图 + 登录） |
| Docker 容器重建持久化 | **实际通过** | 删除并重建容器后 `tests/docker_smoke.py verify` |
| Compose 配置渲染 | **实际通过** | `docker compose config`（临时 `.env`，host 网络、回环监听、可信代理默认值） |
| Compose 完整 `docker compose up` | **未验证** | 沙箱 Docker 存储/网络限制，仅渲染配置并以等价 `docker run --network host` 验证 |
| GitHub Actions 云端执行 | **未验证** | 未推送提交，仅本地 YAML 解析与逻辑审查 |
| 正式 GHCR 镜像发布 | **未执行** | 按约束等待用户手动触发 |
| 真实 Cloudflare R2 在线读写 | **未验证** | 仅有本地 S3 兼容 Mock |
| 正式站点 `pic.wiu.us` 宝塔/CF 配置 | **未验证** | 按约束未操作正式服务器 |

**实际失败项：无。** 所有已执行的自动化测试、构建和容器检查均通过。

---

## 2. 本次修复内容与对应验证

### 2.1 GitHub 工作流权限安全

- `.github/workflows/docker.yml` 移除 `workflow_run` 自动链路，只保留 `workflow_dispatch` 手动触发；顶层 `permissions: {}`。
- `verify` job 仅有 `contents: read` + `actions: read`：校验 `confirm_publish=true`、`github.sha` 等于当前 `main` 最新提交，并校验 `ci.yml` 对该提交存在 `event=push`、`branch=main`、`conclusion=success` 的运行记录；检出提交时 `persist-credentials: false`。
- `publish` job 使用 `environment: release`，只有该 job 拥有 `packages: write`；下载已通过验证的镜像 artifact 后，拒绝覆盖已存在的 Alpha.2 标签，只推送固定标签 `ghcr.io/gty93/yupic:1.0.0-alpha.2`，不推送 `latest`。
- `.github/workflows/ci.yml` 自动执行：前端检查/构建 → Go vet → `go test -race ./...` → race 插桩二进制 → 前端 E2E → smoke → 完整集成测试 → Docker 构建/契约/容器功能/重建持久化。
- **验证状态**：YAML 语法解析通过；工作流未在 GitHub 云端实际运行（未验证）。

### 2.2 匿名上传并发、每日容量原子校验、取消释放与清理

- 匿名并发上限为 `ceil(MaxConcurrency/2)`（默认 `MaxConcurrency=3` 时为 2），剩余槽位保留给管理员/Token；`/api/site` 返回调用方实际可用的 `uploadConcurrency`，前端队列按该值调度。
- 并发槽在读取/解析 multipart 请求体之前获取，慢速或并发匿名请求不能通过排队请求体绕过限制。
- 匿名每日容量采用「预留 → 提交/释放」：
  - 开始处理前按上传大小预留 IP/全站额度，预留计入并发请求；
  - 写入最终用量前在同一 `quotaMu` 临界区内完成剩余额度校验与 `usage_log` 插入，并发上传不会超额；
  - 失败、取消、超时、存储失败均释放预留。
- 取消/超时：取消处理上下文（传递到 libvips / cwebp / jpegtran 子进程）；上传槽与临时目录交给清理 goroutine，等待处理 goroutine 真正退出后才释放并发槽；`defer` 清理保证正常/失败路径无残留。
- **实际验证**：
  - Go 单测：`TestUploadConcurrencyLimiter`、`TestAnonConcurrencyLimitReservesCapacity`、`TestQuotaReservationCommitIsAtomic` 通过。
  - 集成测试新增 `test_upload_concurrency_quota_cancel`：
    - 两个慢速匿名请求占满 2 个匿名槽时，第 3 个匿名请求立即 429，管理员仍可用保留槽上传 200；
    - 关闭慢速连接后匿名槽可复用，`temp/` 为空；
    - 2 MiB 全站日限额下 3 个并发约 1 MiB 上传，结果 `[429, 429, 200]`，实际入库 1,052,007 字节，`usage_log` 合计 1,064,538 字节（含此前小额上传），未超过 2 MiB；
    - `MaxConcurrency=1` 时取消进行中的请求后，重试可立即成功，`temp/` 为空。

### 2.3 Docker 监听地址与宝塔 / Cloudflare 可信反代说明

- `Dockerfile`：`ENV YP_ADDR=0.0.0.0:8097`（供独立 `docker run -p 127.0.0.1:8097:8097` 使用）。
- `docker-compose.yml`：使用 Linux `network_mode: host`，并覆盖 `YP_ADDR=127.0.0.1:8097`；容器只绑定回环，宿主机 Nginx 连接 `127.0.0.1:8097` 时程序看到真实回环对端，`YP_TRUSTED_PROXIES=127.0.0.1,::1` 才能生效。避免 bridge 端口映射下对端变成 Docker 网关导致真实 IP / HTTPS 识别失效。
- Compose 默认 `YP_TRUSTED_PROXIES=${YP_TRUSTED_PROXIES:-127.0.0.1,::1}`、`YP_TRUST_CLOUDFLARE=${YP_TRUST_CLOUDFLARE:-0}`；`init.sh` 新建 `.env` 时写入这两个默认值。
- `README.md` 更新宝塔 Nginx 反代、Cloudflare 方案 A（Nginx real_ip + CF 官方 IP 段）与方案 B（`YP_TRUST_CLOUDFLARE=1` + 源站防火墙仅放行 Cloudflare 回源 IP），并明确禁止把 `YP_TRUSTED_PROXIES` 设为 `0.0.0.0/0` 或过宽网段。
- **实际验证**：
  - 最终镜像 `docker inspect` 确认 `YP_ADDR=0.0.0.0:8097`；
  - 容器启动日志实际输出 `监听 0.0.0.0:8097`；
  - `docker run -p 127.0.0.1:18097:8097` 契约验证通过（在 Docker 构建阶段等价验证）；
  - `docker compose config` 渲染确认 `network_mode: host`、`YP_ADDR: 127.0.0.1:8097`、可信代理默认值；
  - 集成测试 `test_proxy_https_cookie` 通过（CF 头优先、XFF 右起解析、伪造 XFF 无法绕过限流、HTTPS Secure Cookie/origin）。
  - 完整 Compose 启动与正式宝塔/CF 站点未验证。

### 2.4 备份恢复隔离、失败回滚与 R2 覆盖范围

- 恢复期间：`restoring` 标志置位后，其他数据 API/图片接口立即返回 `503`（`/api/health` 保持可用）；已进入的数据请求持有 `dataMu` 读锁，恢复取得写锁前会等待其完成；恢复端点自身并发请求返回 `409`。
- 切换顺序修正：先关闭 SQLite，再移动旧数据库/WAL/SHM 与本地目录；恢复失败时只删除来自备份的已安装条目，再把旧条目移回并重新打开数据库、加载设置与密钥。
- 回滚失败时保留旧数据目录并记录日志，不再静默吞掉错误；备份成功切换后才删除旧目录。
- ZIP 解压校验每个条目的实际写入字节数与 ZIP 声明一致。
- R2 覆盖范围明确：
  - ZIP 包含 SQLite 数据库快照、`secret.key`、本地 `uploads/`、`thumbnails/`、`branding/`；
  - **不包含任何 R2 桶内对象**；R2 图片索引保留在数据库中，恢复时跳过 R2 对象文件校验；
  - `manifest.json` 增加 `includesR2Objects:false`、`localPics`、`r2Pics`、`scope` 字段；恢复响应返回 `r2Pics`、`includesR2Objects:false`、`scope`；
  - 若备份包含 R2 图片索引但缺少有效 `secret.key`（32 字节），恢复在校验阶段拒绝；
  - 后台系统设置页、README、API.md、CHANGELOG 均明确说明 R2 对象需另行备份且恢复时需保留原 R2 配置/密钥/桶内对象。
- **实际验证**：
  - Go 单测 `TestRestoreIsolationRejectsDataRequests`：恢复中 `/api/list`、`/i/*`、`/t/*`、`/api/upload` 均 503，`/api/health` 200。
  - 集成测试 `test_restore_rollback`：构造仅破坏 `settings.config` JSON 的备份，ZIP/清单/数据库完整性/图片哈希均通过，恢复在切换后读取设置失败并回滚；旧图片仍 200、旧会话仍可列出 1 张、随后可继续上传，`temp/` 为空。
  - 集成测试 R2 段落验证：含 R2 图片时创建的备份 `manifest.json` 中 `includesR2Objects=false`、`r2Pics>=1`、`scope` 含 R2 说明。
  - 原有备份创建/下载/校验/恢复测试继续通过。

### 2.5 前端 E2E 断言加强

`tests/frontend_e2e.py` 改为真实断言，最终执行 **16/16 通过**：

| 断言 | 结果 | 实测细节 |
| --- | --- | --- |
| 前端加载 + YuPic Logo | PASS | 标题与图片 naturalWidth>0 |
| 浅色/深色主题切换 | PASS | `False -> True` |
| 文件输入存在 | PASS | count=1 |
| 单张上传显示真实中间进度 | PASS | CDP 限速 180 KiB/s，实际采样到 `0%, 2%, 10%, 11%, ... 19%` 等中间值 |
| 单张上传成功且结果 URL 可公开读取 | PASS | 捕获 `/api/upload` 200，`GET /i/<id>` 200 |
| 3 文件批量上传全部成功 | PASS | 3 个响应均 200，3 个不同 ID，3 个 URL 均可读 |
| 取消上传不产生服务端记录 | PASS | 取消前/后列表均 4 张 |
| 取消后重试成功 | PASS | 重试后列表 5 张 |
| 网络失败显示错误并可重试成功 | PASS | 路由中止一次请求，错误文案含「网络连接失败」，重试后成功 |
| 前端无未捕获 JS 错误 | PASS | 0 条 |
| 管理员登录 | PASS | `#login-user` 消失 |
| 图片管理可见 | PASS | 显示 6 张本地图片 |
| 后台上传设置保存并跨刷新持久化 | PASS | `/api/settings/save` 200、toast「上传设置已保存」、刷新后输入框与 `/api/site` 均为新值 |
| 后台无未捕获 JS 错误 | PASS | 0 条 |
| 移动端无横向溢出 | PASS | scrollW=390 clientW=390 |
| 移动端显示上传 UI | PASS | 文件输入存在 |

未伪造的物理设备项目（打印为 PENDING，未计入通过）：Windows Chrome/Edge 真机渲染、iPhone Safari 真机（含 PWA/文件选择）、真实网络上传速度数值。

### 2.6 CI race 与完整集成测试

- `ci.yml` 使用 `go test -race ./...`，并以 `go build -race` 构建 E2E/smoke/integration 使用的二进制；job 设置 `GORACE=halt_on_error=1`，数据竞争会直接使测试失败。
- 完整集成测试 `python3 tests/integration.py` 不加 `--no-slow`，包含 30 秒初始检查的定时备份测试。
- 本地以 race 插桩二进制执行：smoke PASS；完整集成 29 条 PASS 断言全部通过，无 race 报告、无 panic；前端 E2E 16/16 通过。

---

## 3. 实际未通过项目

无。

---

## 4. 未验证 / 未执行项目（不计入通过）

| 项目 | 原因 | 状态 |
| --- | --- | --- |
| GitHub Actions 云端实际运行 | 未推送提交，无法在云端执行 | 未验证 |
| GHCR 镜像正式发布 | 按约束等待用户手动触发 `docker.yml` | 未执行 |
| 完整 `docker compose up -d --build` | 沙箱 Docker 存储/网络限制；仅渲染 Compose 配置并以等价 `docker run --network host` 验证 | 未验证 |
| 正式站点 `https://pic.wiu.us` 宝塔 / Cloudflare 配置 | 按约束未操作正式服务器 | 未验证 |
| 真实 Cloudflare R2 在线读写 | 无真实 R2 凭据，仅使用本地 S3 兼容 Mock | 未验证 |
| Windows Chrome / Edge 真机渲染 | 沙箱仅有无头 Chromium | 未验证 |
| iPhone Safari 真机（PWA / 文件选择） | 无 iOS 真机 | 未验证 |
| 真实网络下的上传速度数值 | 本地回环 + CDP 限速，速度数值无公网参考意义 | 未验证 |

---

## 5. 本地 Docker 验证说明

- 沙箱默认 `/var/lib/docker` 仅 9.8G，vfs 多阶段构建空间不足；本地验证使用临时 Docker daemon，数据目录置于 `/tmp/docker-data`，未修改项目部署方式。
- 沙箱出网经 TLS 代理，构建时临时通过 BuildKit secret 注入沙箱 CA 并指定可达的 Go 模块代理；该临时 CA 注入**不在最终 Dockerfile 中**。正常公网环境直接 `docker build` 即可，CI 不需要该步骤。
- 最终验证镜像：`yupic:alpha2-final`，镜像 ID `sha256:d2092d1cd864764830b67c9e41b7e00f33a9a3b5839590f473aaae929c5d514d`。
- 容器功能：健康检查、管理员登录、JPEG/PNG/GIF/WebP/HEIC/AVIF 共 7 种格式上传与缩略图、列表；删除并重建容器（同一数据卷）后 7 张图片与管理员登录仍存在。
- 容器日志确认：`监听 0.0.0.0:8097`。

---

## 6. 是否达到发布标准

**代码与本地自动化验证层面：达到。** 所有实际执行的单元/race、前端类型检查与构建、完整集成、真实 Chromium E2E、Docker 构建/契约/容器功能/持久化检查均通过，无失败项。

**仍需用户在具备条件时完成：**

1. 将源码提交到 `main`，确认 `ci.yml` 在 GitHub 云端通过后，手动触发 `docker.yml` 并设置 `confirm_publish=true` 发布 `ghcr.io/gty93/yupic:1.0.0-alpha.2`。
2. 在正式宝塔服务器按 README 使用 host 网络 Compose 与 `127.0.0.1:8097` 回环监听，配置 Nginx/Cloudflare 方案 A 或 B，并验证大文件上传、真实 IP 与 HTTPS Secure Cookie。
3. 按需补做 Windows/iPhone 真机验收与真实 R2 在线读写验证；如使用 R2，另行备份桶内对象。
