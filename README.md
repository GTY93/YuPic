# 宇见图床 YuPic 1.0.0-alpha.2

可独立运行的个人图床。当前版本为 Alpha.2 发行候选，支持本地文件存储与 Cloudflare R2、图片隐私清理、HEIC/AVIF 转换、API Token、备份恢复和旧版数据迁移。

详细文档：
- [UPGRADE.md](UPGRADE.md)：Alpha.1.1 → Alpha.2 升级、迁移与回滚
- [API.md](API.md)：HTTP 接口说明
- [CHANGELOG.md](CHANGELOG.md)：版本变更
- [TEST-REPORT.md](TEST-REPORT.md)：测试报告与待验证项目

## 快速部署（宝塔 / Docker Compose）

服务器需要 Docker Compose、OpenSSL 以及访问 npm、Go 模块和 Docker 镜像仓库的网络。镜像内已包含 `libvips`（HEIC/HEIF/AVIF/动态 WebP 解码必需）与 `ca-certificates`。

1. 解压源码到 `/opt/yupic`，确认目录内直接包含 `Dockerfile`、`docker-compose.yml`、`init.sh`。
2. 用 root 执行：

```sh
cd /opt/yupic
sh init.sh
docker compose ps
curl -fsS http://127.0.0.1:8097/api/health
```

首次构建需下载 npm/Go 依赖与 apt 包，耗时数分钟。`init.sh` 会：
- 若不存在 `.env`，生成随机管理员初始密码写入 `.env`（权限 600）；
- 创建 `data` 目录并设置属主 `1000:1000`；
- 构建镜像并以 host 网络启动容器，容器内程序仅监听 `127.0.0.1:8097`（不对外暴露端口，只允许本机 Nginx 访问）。

查看初始密码：`cat /opt/yupic/.env`（仅限私人终端，切勿公开）。

## 环境变量

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `YP_ADMIN` | 无（首次启动必填） | 首次初始化管理员密码（≥12 字节，≤72 字节）；初始化后保存在数据库，之后修改密码请在后台“账号设置”操作，环境变量不会覆盖 |
| `YP_ADMIN_USER` | `admin` | 首次初始化管理员用户名（3–32 位字母、数字、点、下划线、连字符） |
| `YP_UPLOAD` | — | **已废弃**：Alpha.1.1 的上传密码变量，Alpha.2 仍兼容读取但不生效（启动日志提示忽略）；公开上传由后台开关控制 |
| `YP_ADDR` | 二进制 `127.0.0.1:8097`；镜像内 `0.0.0.0:8097`；Compose 覆盖为 `127.0.0.1:8097` | 监听地址。镜像默认 `0.0.0.0:8097` 仅用于 `docker run -p 127.0.0.1:8097:8097` 这类端口映射；Compose 使用 host 网络时必须保持 `127.0.0.1:8097` |
| `YP_DATA` | `data` | 数据目录（数据库、上传图片、缩略图、备份、密钥） |
| `YP_TRUSTED_PROXIES` | 二进制为空；Compose 默认 `127.0.0.1,::1` | 可信反向代理 IP/CIDR，逗号分隔。只填写实际反代地址，切勿填 `0.0.0.0/0` 或 `172.16.0.0/12` 这类过宽网段 |
| `YP_TRUST_CLOUDFLARE` | `0` | 设为 `1` 时，仅当请求来自 `YP_TRUSTED_PROXIES` 中的代理才采信 `CF-Connecting-IP`；启用前必须保证源站只能被 Cloudflare 访问 |

修改 `.env` 后执行 `docker compose up -d --force-recreate` 重建容器。数据库与文件在 `data/` 卷中持久化。

## 宝塔面板与 Nginx 反向代理

前台地址 `/`，管理入口 `/#/admin`。**不要将源码目录设为网站根目录**，仅通过反向代理访问 `127.0.0.1:8097`。

宝塔新建站点并申请 SSL 后，在“反向代理”或站点配置中使用类似配置：

```nginx
server {
    listen 443 ssl http2;
    server_name pic.wiu.us;

    ssl_certificate     /www/server/panel/vhost/cert/pic.wiu.us/fullchain.pem;
    ssl_certificate_key /www/server/panel/vhost/cert/pic.wiu.us/privkey.pem;

    client_max_body_size 32m;

    location / {
        proxy_pass http://127.0.0.1:8097;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        proxy_read_timeout 180s;
        proxy_send_timeout 180s;
        proxy_request_buffering off;
        proxy_buffering off;
        proxy_cache off;
    }
}
```

要点：
- 必须传递 `Host` 与 `X-Forwarded-Proto $scheme`：否则后台生成的图片链接可能变成 `http://`，且登录 Cookie 不会带 `Secure`。
- `client_max_body_size` 建议不小于 32m（默认单图上限 20 MiB + multipart 开销）。
- 关闭代理缓存，避免替换图片后旧图被缓存。
- Compose 默认已设置 `YP_TRUSTED_PROXIES=127.0.0.1,::1`，可在 `.env` 中覆盖为实际反代地址；这样程序只信任本机 Nginx 转发的客户端 IP 与 HTTPS 信息。
- **为什么 Compose 用 `network_mode: host`**：若使用默认 bridge + `ports: 127.0.0.1:8097:8097`，容器看到的对端地址是 Docker 网关（如 `172.17.0.1`），不是 `127.0.0.1`，会导致 `YP_TRUSTED_PROXIES` 不匹配，真实 IP 与 HTTPS 识别失效。host 网络下 Nginx 连接 `127.0.0.1:8097`，程序看到真实回环对端，配置简单且无需信任整个 Docker 网段；同时程序只绑定回环地址，不会把 8097 暴露到公网。此方式面向 Linux 宝塔主机，Docker Desktop 的 host 网络行为不同，不适用。

## Cloudflare 兼容配置

1. DNS 开启橙云代理，SSL/TLS 模式设为 **Full (strict)**（不要在 Cloudflare 与源站之间使用 Flexible，否则源站看到的是 HTTP，`Secure` Cookie 与 HTTPS 外链会异常）。
2. 真实客户端 IP 二选一（无论哪种方案，都必须在防火墙/安全组仅放行 Cloudflare 的 80/443 回源 IP 段，禁止公网绕过 Cloudflare 直连源站）：
   - **方案 A（推荐）**：在 Nginx 启用 `http_realip_module`，配置 Cloudflare 官方 IP 段：
     ```nginx
     # 示例，请以 Cloudflare 官方 IP 列表为准
     set_real_ip_from 173.245.48.0/20;
     set_real_ip_from 103.21.244.0/22;
     # ... 其余 Cloudflare IPv4/IPv6 段
     real_ip_header CF-Connecting-IP;
     ```
     此时 Nginx 的 `$remote_addr` 已是真实客户端 IP，`$proxy_add_x_forwarded_for` 会把真实 IP 追加到 XFF 右侧；程序只需 `YP_TRUSTED_PROXIES=127.0.0.1,::1`，`YP_TRUST_CLOUDFLARE` 保持 `0`。
   - **方案 B**：保持 Nginx 默认配置，程序设置 `YP_TRUSTED_PROXIES=127.0.0.1,::1` 与 `YP_TRUST_CLOUDFLARE=1`，由程序读取 Nginx 透传的 `CF-Connecting-IP`。此方案**必须**用防火墙/安全组或 Nginx `allow`/`deny` 把源站 80/443 限制为仅 Cloudflare 回源 IP 可访问；否则攻击者绕过 Cloudflare 直连源站并伪造 `CF-Connecting-IP` 即可绕过 IP 限流。不要同时把 `YP_TRUSTED_PROXIES` 设为公网网段。
3. 程序对 `X-Forwarded-For` 从右向左解析并跳过可信代理，左侧伪造条目无法绕过限流；未配置可信代理时忽略所有转发头。
4. 替换图片保持 URL 不变但会更新 ETag；Cloudflare 缓存需按站点规则清除或设置不缓存 `/i/`，否则第三方缓存需另行刷新。

无需重新创建网站，只需调整反代配置与环境变量后重建容器。

## 功能范围

- 上传格式：JPG/JPEG、PNG、GIF、静态/动态 WebP、HEIC/HEIF、AVIF。HEIC/HEIF/AVIF 经 libvips 转换，带透明通道输出 PNG，否则输出 JPEG。SVG 禁止上传。
- 隐私清理：上传时无损移除 EXIF、GPS、XMP、IPTC、Photoshop 等元数据，保留 ICC 与方向校正；JPEG 按 EXIF Orientation 2–8 自动修正方向。GIF 保留帧、延迟与循环；动态 WebP 保留帧、延迟与循环并移除 EXIF/XMP。
- 限制与防护：单图大小、像素上限、磁盘余量、匿名每分钟频率、IP/全站每日容量、上传并发数；匿名上传最多占用约一半并发槽（`ceil(MaxConcurrency/2)`，默认 3 时为 2），其余槽位保留给管理员/Token；匿名每日容量采用“预留 → 原子提交/释放”机制，并发上传不会超额；请求取消或超时后会终止图片处理子进程、等待任务退出并释放并发槽与临时目录；拒绝解压炸弹（校验声明尺寸/帧数/总像素）。
- 账号安全：管理员用户名/密码修改、旧会话失效、注销其他会话、登录失败限流（8 次锁定 15 分钟）、bcrypt 存储、CSRF 头校验、SVG 拒绝、HTTPS `Secure` Cookie。
- API Token：仅上传权限，支持有效期（0 为永不过期）、禁用/启用/删除，数据库仅存哈希。
- 存储：本地或 Cloudflare R2/S3 兼容存储；R2 密钥加密保存，支持连接测试、单张/批量迁移与双向迁移，替换图片保持 URL。
- 备份：手动创建/下载/恢复（恢复前自动生成 `pre-restore` 备份）、定时自动备份与保留数量；备份 ZIP 包含数据库快照、`secret.key`、**本地** `uploads/`、`thumbnails/` 与 `branding/`，不包含 R2 桶内对象（详见下文）。恢复期间拒绝新的数据请求（503），等待进行中的请求结束后切换数据；任一步失败自动回滚旧数据库与文件。
- 旧版迁移：自动识别 Alpha.1.x BLOB 数据库并迁移到文件存储，保留 ID/名称/时间/内容/外链；迁移前备份，失败回滚，旧 BLOB 保留在 `pics_legacy` 直到显式清理。
- 缩略图：`/t/<id>` 仅管理员可访问；原图 `/i/<id>` 知道链接即可访问。

## 备份、恢复与回滚

### 后台备份（推荐）
- 后台“系统/备份”可立即创建备份并下载 ZIP；也可开启定时备份（按小时）与保留份数。
- 恢复：后台上传 ZIP 恢复，程序会先自动生成 `pre-restore` 安全备份；恢复完成后需要重新登录。
- 备份文件包含 `secret.key`（用于解密 R2 密钥），请按敏感数据保管。
- **R2 备份覆盖范围**：ZIP 仅包含 SQLite 数据库快照（含 R2 图片索引与加密后的 R2 配置）、`secret.key`、本地 `uploads/`、`thumbnails/` 与 `branding/` 文件；**不包含任何 R2 桶内的原图或缩略图对象**。R2 对象仍保存在原桶中，需在 Cloudflare R2 侧单独备份/版本控制。恢复包含 R2 图片的备份时，必须保留同一套 R2 配置、`secret.key` 与桶内对象；`manifest.json` 中的 `includesR2Objects` 恒为 `false`，并记录 `localPics`/`r2Pics` 数量与覆盖范围说明。
- 恢复流程：校验 ZIP/清单/数据库完整性及本地图片哈希 → 生成 `pre-restore` 安全备份 → 暂停并等待所有数据请求结束 → 关闭 SQLite 后切换数据库与本地目录 → 重新打开并校验设置与密钥。切换或校验失败会回滚到旧数据；旧数据会保留到回滚成功后才删除。

### 手动整机备份
```sh
cd /opt/yupic
docker compose stop
tar -czf "/root/yupic-data-$(date +%Y%m%d-%H%M%S).tar.gz" data .env
docker compose start
```

### 手动恢复/回滚
1. `docker compose stop`。
2. 将当前 `data` 目录改名保留（如 `mv data data.bak-$(date +%s)`）。
3. 解压备份包恢复 `data` 与 `.env`，确认 `data` 属主为 `1000:1000`：`chown -R 1000:1000 data`。
4. `docker compose start`，访问 `/api/health` 与前台确认。
5. 若需回滚到 Alpha.1.1，请参考 [UPGRADE.md](UPGRADE.md) 第 6 节；注意 Alpha.2 期间产生的新数据不会出现在旧版本中。

## 本地开发与测试

需要 Go 1.24.6+、C 编译器、Node 24、libvips（`vips`、`vipsheader`）、Python 3 + `requests` + `Pillow`。

```sh
npm ci
npm run typecheck
npm run build
go vet ./...
go test -race ./...
CGO_ENABLED=1 go build -race -buildvcs=false -o yupic .
python3 tests/smoke.py
python3 tests/integration.py
```

前端构建结果由 Go 嵌入（`//go:embed dist`），修改前端后需重新 `npm run build` 再编译 Go。`tests/integration.py` 覆盖格式与隐私处理、限额限流、Token、账号安全、R2 Mock、存储迁移、备份恢复、旧版迁移与失败回滚、反向代理/Cloudflare 真实 IP 等；`tests/smoke.py` 为核心路径冒烟测试；`tests/docker_smoke.py` 供 CI 在 Docker 容器中执行功能与持久化验证。

## 发布流程

- `.github/workflows/ci.yml`：push/PR 到 `main` 时自动运行前端 typecheck/build、Go vet、`go test -race ./...`、race 插桩二进制构建、真实 Chromium 前端 E2E（进度/批量/取消/重试/设置保存）、smoke、完整 `integration.py`、Docker 构建、镜像契约检查（UID/GID 1000、`YP_ADDR=0.0.0.0:8097`、端口 8097、`/app/data`、libvips 编解码能力）、容器实际监听验证、容器内上传/登录与重建持久化验证。任一必要步骤失败即不会进入发布。
- `.github/workflows/docker.yml`：**只支持 `workflow_dispatch` 手动触发**，移除了 `workflow_run` 自动链路，避免 PR/fork 代码获得写权限。顶层 `permissions: {}`；`verify` job 仅有 `contents: read` + `actions: read`，校验当前 `main` 最新提交与对应 `ci.yml` 的 push 成功记录，构建并验证镜像后上传 artifact；只有受保护的 `publish` job（`environment: release`）拥有 `packages: write`，下载已验证镜像后推送固定标签 `ghcr.io/gty93/yupic:1.0.0-alpha.2`。不推送 `latest`，不覆盖 Alpha.1.1，拒绝覆盖已存在的 Alpha.2 镜像，摘要记录提交 SHA 与 digest。

## 已知问题与待验证

见 [TEST-REPORT.md](TEST-REPORT.md)。简要说明：动态 WebP 依赖 libvips（Docker 镜像已包含）；真实 Cloudflare R2、生产站点 `https://pic.wiu.us`、Windows/macOS/iOS 真机浏览器测试需在具备相应环境时完成。
