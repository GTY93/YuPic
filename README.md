# 宇见图床 YuPic 1.0.0-alpha.1.1

这是可独立运行的个人测试版。服务器需要 Docker Compose、OpenSSL 以及访问 npm、Go 模块和 Docker 镜像仓库的网络。

## 宝塔部署

解压到 /opt/yupic，确认其中直接包含 Dockerfile、init.sh。用 root 在终端运行

    cd /opt/yupic
    sh init.sh
    docker compose ps
    curl -fsS http://127.0.0.1:8097/api/health

首次构建需等待下载及编译。目录内 .env 的 YP_UPLOAD 为上传密码，YP_ADMIN 为后台密码，仅在私人终端查看，不要公开。重复运行保留原密码。更改后用 docker compose up -d --force-recreate 重建。两密码须不同且各为 12–72 字节。登录有效期 12 小时，服务重启后重新登录。

宝塔配置独立域名，HTTPS 反代到 http://127.0.0.1:8097，传递 Host 与 X-Forwarded-Proto $scheme，设置 client_max_body_size 22m，关闭代理缓存。不要将源码目录设为网站根目录。前台 /，管理入口 /#/admin。复制链接使用当前域名，请用正式域名上传。建议测试期间限制入口访问。反代下登录限制为整个代理共享每分钟 12 次尝试。

## 范围

JPG、PNG、GIF、静态 WebP，20 MiB 和 2400 万像素上限。原图包含 EXIF，知道链接即可访问。替换保持 URL，既有第三方缓存需另行刷新。删除无回收站。原图和索引保存在 data/yupic.db（含 SQLite WAL），适合小图库，尚无缩略图、压缩、R2、HEIC、API Token 或去重。删除后数据库空间可复用，文件不会立即缩小。

备份先 docker compose stop，将整个 data 目录及 .env 安全复制到独立位置，再 docker compose start。恢复时停服务，保留当前副本后整体换回，核对 data 属主 1000:1000 后启动。

本地开发先 npm ci，再 npx vite build，设置两个环境变量后 CGO_ENABLED=1 go run -buildvcs=false . 。需要 Go 1.24.6+、C 编译器和 Node 24。前端编译结果由 Go 嵌入。附带 dist，修改前端后需重新构建。
接口测试（在项目根目录，8097 空闲，Python 需 requests）：go build -buildvcs=false -o yupic . 后运行 python3 tests/smoke.py。已验证登录隔离、伪图拒绝、上传、替换、重启和删除。Docker 与浏览器尚未验收。

## 品牌更新
已集成正式 YuPic 图标，包含导航、登录、favicon、Apple Touch Icon 和 manifest。此次仅更新品牌资源，不改变数据库及接口。附带 dist 已同步修改，正式 Docker 构建会从源码重新生成。manifest 不代表支持离线使用。
