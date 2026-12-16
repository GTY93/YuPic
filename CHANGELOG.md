# Changelog

## 1.0.0-alpha.2 (final release fixes)

No new user-facing features, no version bump, no branch changes; UI, branding, database schema, Docker deployment and legacy image URLs are preserved.

### Release security & CI

- `docker.yml` no longer uses `workflow_run`; it is manual `workflow_dispatch` only, with top-level `permissions: {}`. The verify job is read-only (`contents: read`, `actions: read`) and requires the exact current `main` tip plus a successful `ci.yml` push run; the protected `publish` job (`environment: release`) is the only job with `packages: write` and pushes the verified image artifact to the fixed `1.0.0-alpha.2` tag (never `latest`, refuses overwrite).
- `ci.yml` runs `go test -race ./...`, builds a race-instrumented binary for frontend E2E/smoke/integration, runs full integration tests, and only then builds/verifies the Docker image and container persistence.
- Frontend E2E now uses real assertions for throttled intermediate upload progress, readable single upload result, 3-file batch success, cancel-with-no-server-record + retry, network-failure + retry, and admin upload-settings persistence across reload.

### Upload hardening

- Anonymous uploads are capped at `ceil(MaxConcurrency/2)` (2 of 3 by default), reserving the remaining slots for admin/token uploads; the limit is exposed as `uploadConcurrency` in `/api/site` so the browser queue respects it.
- Upload slots are acquired before reading/parsing the multipart body.
- Anonymous daily quota uses reserve/commit/release under one mutex: reservations include in-flight uploads, the final check and `usage_log` insert are atomic, and all failure/cancel paths release capacity.
- Cancel/timeout cancels the processing context (including libvips/cwebp/jpegtran subprocesses); the slot and temp directory are released only after the processing goroutine has exited.

### Docker & reverse proxy

- Dockerfile explicitly listens on `0.0.0.0:8097`; Compose uses Linux `network_mode: host` with `YP_ADDR=127.0.0.1:8097` so host Nginx is a real loopback peer and `YP_TRUSTED_PROXIES=127.0.0.1,::1` works (bridge port mapping would show the Docker gateway instead).
- README/API document Baota Nginx, Cloudflare real-IP schemes A/B, the mandatory Cloudflare-only origin firewall rule, and why broad trusted-proxy ranges must not be used.

### Backup & restore

- Restore rejects new data requests with 503 while active, waits for in-flight data requests, closes SQLite before moving files, and rolls back old DB/files on any switch, reopen, settings or secret-key failure.
- R2 scope is explicit: ZIP contains DB snapshot, `secret.key`, local uploads/thumbnails/branding; R2 bucket objects are never included. Manifest records `includesR2Objects:false`, `localPics`, `r2Pics`, `scope`; restore rejects R2-index backups missing a valid `secret.key` and verifies ZIP entry sizes.

### Tests & docs

- Unit tests cover anonymous concurrency cap, atomic quota reserve/commit and restore request isolation; integration tests cover slow-request concurrency cap, concurrent daily quota, cancel slot release, R2 backup scope and failed-restore rollback.
- `TEST-REPORT.md` separates actually passed, failed and unverified items with exact commands/results.

## 1.0.0-alpha.2 (2026-12-16)

Release-candidate hardening for the Alpha.2 line. No new user-facing features, no version bump beyond alpha.2.

### Security & privacy

- Strip EXIF/GPS/XMP/IPTC/Photoshop metadata on upload for JPEG, PNG, GIF, static/animated WebP; HEIC/HEIF/AVIF are decoded via libvips and then re-sanitized before storage.
- Apply EXIF Orientation 2–8 losslessly for JPEG uploads.
- Animated GIF keeps frames, per-frame delays and loop metadata; animated WebP keeps ANMF frames, delays and loop metadata while dropping EXIF/XMP chunks.
- Reject SVG and unknown formats; validate image structure before full decode.
- Add HEIC/AVIF header dimension check (width/height via `vipsheader`) before conversion to prevent decompression bombs.
- Add animated WebP frame-count and total-frame-pixel limits (500 frames / 12× max pixels) alongside existing GIF limits.
- Ensure temporary processing directories are removed only after the processing goroutine finishes, including client cancellation and timeout paths.

### Fixes

- `/api/upload` now accepts `Authorization: Bearer yp_...` tokens in addition to `/api/v1/upload` (PicGo-style clients), without requiring cookie/CSRF headers.
- `/api/login` no longer requires the `X-YuPic` CSRF header; all other mutating POST endpoints still enforce it.
- `/api/backup/list` returns `[]` instead of `null` when no backups exist.
- Migration failures now leave the legacy `pics` table and BLOBs untouched and remove temporary `pics_v2`.
- Legacy `YP_UPLOAD` environment variable is tolerated (ignored with a startup log notice); Alpha.2 uses the admin "public upload" switch.
- Docker image now includes `ca-certificates` and `libvips-tools`, and builds all Go sources (previously only `main.go`).

### Tests & release engineering

- CI workflow runs `npm ci`, typecheck, build, `go vet`, `go test`, Go build, libvips install, smoke tests, full integration tests, Docker build, image contract checks, container upload/login tests, and container recreate persistence tests.
- Docker publish workflow only builds commits whose full CI succeeded on `main`; refuses to overwrite an existing `1.0.0-alpha.2` tag; never pushes `latest`; requires manual `confirm_publish=true`; records commit SHA and image digest.
- Integration tests expanded for: thumbnail generation/authorization, HEIC/HEIF/AVIF, animated WebP delays/loop, decompression bombs, upload abort/retry, concurrency limit, token expiry, site daily capacity, trusted proxy/Cloudflare real IP, spoofed XFF resistance, HTTPS Secure cookie/origin, migration failure rollback, migration disk-space guard, pre-migration backup contents, legacy batch cleanup, `YP_UPLOAD` compatibility.
- Unit tests added for decompression bombs, missing libvips handling, client IP resolution and upload concurrency limiter.
- Added `tests/docker_smoke.py` for container functional and persistence checks.

### Documentation

- Added `CHANGELOG.md`, `UPGRADE.md`, `API.md`, `TEST-REPORT.md`; expanded `README.md` with Baota/Nginx/Cloudflare configuration and backup/rollback guidance.
- Hardened `.gitignore` / `.dockerignore` to keep build outputs, runtime data, private databases, uploads and secrets out of source releases and Docker build context.
