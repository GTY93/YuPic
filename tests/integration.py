#!/usr/bin/env python3
"""End-to-end integration tests for YuPic Alpha.2.

Starts the built Go binary in temporary data directories and verifies:
anonymous upload, metadata stripping, auth, permissions, limits, tokens,
account security, backup/restore, legacy migration, R2 storage via a local
S3-compatible mock, persistence and scheduled backups.
"""
import io
import json
import os
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import threading
import time
import zipfile
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import requests
from PIL import Image

ROOT = Path(__file__).resolve().parent.parent
BIN = Path(os.environ.get("YP_BIN", ROOT / "yupic")).resolve()
FIX = ROOT / "tests" / "fixtures"


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def wait_health(base, timeout=15):
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            r = requests.get(base + "/api/health", timeout=1)
            if r.ok:
                return r.json()
        except Exception:
            pass
        time.sleep(0.15)
    raise RuntimeError("server did not start: " + base)


class Server:
    def __init__(self, data_dir, password="testadmin999999", user=None, extra_env=None, port=None):
        self.data_dir = str(data_dir)
        self.port = port or free_port()
        self.base = f"http://127.0.0.1:{self.port}"
        self.password = password
        self.user = user
        self.extra_env = extra_env or {}
        self.proc = None

    def start(self):
        env = dict(os.environ)
        env["YP_ADDR"] = f"127.0.0.1:{self.port}"
        env["YP_DATA"] = self.data_dir
        env["YP_ADMIN"] = self.password
        if self.user:
            env["YP_ADMIN_USER"] = self.user
        else:
            env.pop("YP_ADMIN_USER", None)
        env.pop("YP_UPLOAD", None)
        env.update(self.extra_env)
        self.log = open(Path(self.data_dir) / "server.log", "ab")
        self.proc = subprocess.Popen([str(BIN)], cwd=self.data_dir, env=env, stdout=self.log, stderr=subprocess.STDOUT)
        return wait_health(self.base)

    def stop(self):
        if self.proc and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=8)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()
        self.proc = None

    def restart(self, password=None, user=None, extra_env=None):
        self.stop()
        if password is not None:
            self.password = password
        if user is not None:
            self.user = user
        if extra_env is not None:
            self.extra_env = extra_env
        return self.start()

    def __enter__(self):
        self.start()
        return self

    def __exit__(self, *a):
        self.stop()


def admin_session(base, user="admin", password="testadmin999999"):
    s = requests.Session()
    s.headers.update({"X-YuPic": "1"})
    r = s.post(base + "/api/login", json={"username": user, "password": password})
    assert r.status_code == 200, f"login failed: {r.status_code} {r.text}"
    return s


def upload(session, base, path, field="image", name=None, headers=None, auth=None):
    p = FIX / path if not isinstance(path, Path) else path
    data = p.read_bytes()
    h = dict(headers or {})
    if auth:
        h["Authorization"] = "Bearer " + auth
    files = {field: (name or p.name, data)}
    return session.post(base + "/api/upload", files=files, headers=h)


def check_jpeg_no_meta(b):
    """Validate JPEG structure: no metadata markers, no metadata strings in header segments.

    Entropy-coded scan data is skipped structurally because short ASCII needles such
    as "GPS" can occur by chance inside compressed image data.
    """
    assert b[:2] == b"\xff\xd8", "not a JPEG"
    i = 2
    while i < len(b):
        assert b[i] == 0xFF, f"bad marker at {i}"
        while i < len(b) and b[i] == 0xFF:
            i += 1
        m = b[i]
        i += 1
        if m == 0xD9:
            break
        if m == 0xDA:
            # Scan data: skip until the next non-stuffed, non-RST marker.
            while i < len(b) - 1:
                if b[i] == 0xFF and b[i + 1] != 0x00 and not (0xD0 <= b[i + 1] <= 0xD7):
                    break
                i += 1
            continue
        seglen = int.from_bytes(b[i:i + 2], "big")
        payload = b[i + 2:i + seglen]
        assert m not in (0xE1, 0xED, 0xFE), f"metadata marker 0x{m:02X} remains"
        if m == 0xE0:
            assert payload.startswith(b"JFIF\x00"), "unexpected APP0"
        if m == 0xE2:
            assert payload.startswith(b"ICC_PROFILE\x00"), "unexpected APP2"
        if m not in (0xE0, 0xE2):
            for needle in (b"Exif", b"Secret", b"GPS", b"xmpmeta", b"Photoshop", b"8BIM", b"SecretPhoneMaker"):
                assert needle not in payload, f"metadata leak {needle!r} in marker 0x{m:02X}"
        i += seglen
    img = Image.open(io.BytesIO(b))
    img.load()
    return img


def assert_temp_clean(d, label=""):
    temp = Path(d) / "temp"
    if temp.exists():
        left = [p.name for p in temp.iterdir()]
        assert not left, f"temp files not cleaned {label}: {left}"


def bomb_png():
    import struct
    import zlib
    def chunk(typ, data):
        return struct.pack(">I", len(data)) + typ + data + struct.pack(">I", zlib.crc32(typ + data) & 0xFFFFFFFF)
    ihdr = struct.pack(">IIBBBBB", 100000, 100000, 8, 2, 0, 0, 0)
    idat = zlib.compress(b"\x00\x00\x00")
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", ihdr) + chunk(b"IDAT", idat) + chunk(b"IEND", b"")


def bomb_gif():
    import struct
    return b"GIF89a" + struct.pack("<HH", 60000, 60000) + b"\x00\x00\x00\x3b"


def raw_abort_upload(base, path, name="big.jpg", send_bytes=64):
    """Open a raw HTTP connection, send a truncated multipart upload, then abort."""
    host, port = base.replace("http://", "").split(":")
    boundary = "----YuPicAbortBoundary"
    head = (
        f"--{boundary}\r\n"
        f'Content-Disposition: form-data; name="image"; filename="{name}"\r\n'
        "Content-Type: image/jpeg\r\n\r\n"
    ).encode()
    tail = f"\r\n--{boundary}--\r\n".encode()
    body_len = send_bytes + len(tail)
    req = (
        f"POST /api/upload HTTP/1.1\r\nHost: {host}:{port}\r\n"
        "X-YuPic: 1\r\n"
        f"Content-Type: multipart/form-data; boundary={boundary}\r\n"
        f"Content-Length: {body_len}\r\nConnection: close\r\n\r\n"
    ).encode()
    data = path.read_bytes()[:send_bytes]
    s = socket.create_connection((host, int(port)), timeout=5)
    try:
        s.sendall(req + head + data)
    finally:
        s.close()


def test_main():
    print("== main fresh-install flow ==")
    with tempfile.TemporaryDirectory() as d:
        srv = Server(d, password="testadmin999999")
        srv.start()
        base = srv.base
        try:
            h = requests.get(base + "/api/health").json()
            assert h["ok"] and h["version"] == "1.0.0-alpha.2.2", h
            site = requests.get(base + "/api/site").json()
            assert site["publicUpload"] is True and site["maxSizeMB"] == 20 and site["maxFiles"] == 30 and site["maxConcurrency"] == 3
            # Static front and security headers
            r = requests.get(base + "/")
            assert r.ok and "YuPic" in r.text and "script-src 'self'" in r.headers.get("Content-Security-Policy", "")
            assert requests.get(base + "/theme.js").ok
            assert requests.get(base + "/art.svg").ok
            assert requests.get(base + "/icons/logo.png").ok
            assert requests.get(base + "/assets/" + [x for x in os.listdir(Path(d)) if x == "nope"][0] if False else base + "/icons/favicon.ico").ok
            print("PASS health/site/static")

            anon = requests.Session()
            anon.headers["X-YuPic"] = "1"
            # Anonymous upload with metadata
            r = upload(anon, base, "privacy.jpg")
            assert r.status_code == 200, r.text
            p1 = r.json()
            id1 = p1["id"]
            assert p1["url"] == base + "/i/" + id1
            assert p1["width"] == 320 and p1["height"] == 200 and p1["kind"] == "jpeg"
            img = requests.get(p1["url"])
            assert img.status_code == 200 and img.headers["Content-Type"] == "image/jpeg"
            etag = img.headers["ETag"]
            assert etag
            check_jpeg_no_meta(img.content)
            assert requests.get(p1["url"], headers={"If-None-Match": etag}).status_code == 304
            assert requests.head(p1["url"]).status_code == 200
            assert_temp_clean(d, "after jpeg upload")
            print("PASS anonymous upload + real JPEG metadata/GPS strip + ETag")

            # Anonymous cannot access admin APIs or other images' management
            assert anon.post(base + "/api/list").status_code == 401
            assert anon.post(base + "/api/delete?id=" + id1).status_code == 401
            assert anon.post(base + "/api/replace?id=" + id1, files={"image": ("x.jpg", (FIX / "orientation6.jpg").read_bytes())}).status_code == 401
            assert anon.post(base + "/api/settings/get").status_code == 401
            assert anon.post(base + "/api/tokens/list").status_code == 401
            assert anon.post(base + "/api/upload", files={"image": ("x.svg", b"<svg><script>alert(1)</script></svg>")}).status_code == 415
            # CSRF header missing
            r = requests.post(base + "/api/upload", files={"image": ("a.jpg", (FIX / "privacy.jpg").read_bytes())})
            assert r.status_code == 403
            print("PASS permission isolation + SVG rejected + CSRF header required")

            # Login generic error, brute-force limit tested later
            r = anon.post(base + "/api/login", json={"username": "admin", "password": "wrong-password"})
            assert r.status_code == 401 and "用户名或密码错误" in r.text
            r = anon.post(base + "/api/login", json={"username": "nobody", "password": "wrong-password"})
            assert r.status_code == 401 and "用户名或密码错误" in r.text
            admin = admin_session(base)
            sess = admin.post(base + "/api/session").json()
            assert sess["admin"] is True and sess["username"] == "admin"
            lst = admin.post(base + "/api/list").json()
            assert lst["total"] == 1 and lst["items"][0]["id"] == id1 and lst["items"][0]["metadataStatus"] == "clean"
            # Thumbnails are generated and admin-only.
            assert requests.get(base + "/t/" + id1).status_code == 401
            thumb = admin.get(base + "/t/" + id1)
            assert thumb.status_code == 200 and thumb.headers["Content-Type"].startswith("image/"), thumb.status_code
            assert 0 < len(thumb.content) < len(requests.get(p1["url"]).content)
            Image.open(io.BytesIO(thumb.content)).load()
            print("PASS admin username/password login + generic error + list + thumbnail")

            # Admin uploads other formats (bypasses anon quota)
            for fn, kind in [("alpha.png", "png"), ("anim.gif", "gif"), ("alpha.webp", "webp"), ("anim.webp", "webp")]:
                r = upload(admin, base, fn)
                assert r.status_code == 200, f"{fn}: {r.status_code} {r.text}"
                item = r.json()
                assert item["kind"] == kind, item
                out = requests.get(item["url"]).content
                assert b"Secret" not in out, f"{fn} metadata leak"
                if fn == "alpha.png":
                    im = Image.open(io.BytesIO(out))
                    assert im.mode == "RGBA" and im.getpixel((0, 0))[3] == 0 and im.getpixel((12, 12))[3] == 255
                    assert im.getpixel((31, 31))[3] == 0
                elif fn == "anim.gif":
                    im = Image.open(io.BytesIO(out))
                    assert getattr(im, "n_frames", 1) == 3, "GIF frames lost"
                    assert im.info.get("loop") == 0
                    delays = []
                    for i in range(im.n_frames):
                        im.seek(i)
                        delays.append(im.info.get("duration"))
                    assert delays == [100, 200, 300], delays
                elif fn == "alpha.webp":
                    im = Image.open(io.BytesIO(out)).convert("RGBA")
                    assert im.getpixel((0, 0))[3] == 0 and im.getpixel((12, 12))[3] == 255
                elif fn == "anim.webp":
                    im = Image.open(io.BytesIO(out))
                    assert getattr(im, "n_frames", 1) == 3, f"WebP frames lost: {getattr(im,'n_frames',1)}"
                    assert im.info.get("loop") == 0, im.info
                    assert "exif" not in im.info and "xmp" not in im.info, im.info
                    delays = []
                    for i in range(im.n_frames):
                        im.seek(i)
                        im.load()
                        delays.append(im.info.get("duration"))
                    assert delays == [100, 200, 300], delays
                # Every uploaded image gets a thumbnail served only to admins.
                th = admin.get(base + "/t/" + item["id"])
                assert th.status_code == 200, f"{fn} thumb: {th.status_code}"
                tim = Image.open(io.BytesIO(th.content))
                tim.load()
                if fn == "alpha.png":
                    assert tim.mode == "RGBA" and tim.getpixel((0, 0))[3] == 0
                print("  format ok:", fn, "thumb:", tim.size)
            print("PASS PNG alpha / GIF animation / WebP alpha+animation metadata strip")

            # HEIC, HEIF and AVIF conversion
            for fn, expect, upname in [
                ("sample.heic", (3992, 2992), None),
                ("sample.heic", (3992, 2992), "sample.heif"),
                ("sample.avif", (320, 200), None),
            ]:
                if not (FIX / fn).exists():
                    continue
                r = upload(admin, base, fn, name=upname)
                assert r.status_code == 200, f"{fn}/{upname}: {r.status_code} {r.text}"
                item = r.json()
                assert item["kind"] == "jpeg", item
                out = requests.get(item["url"]).content
                im = check_jpeg_no_meta(out)
                if expect:
                    assert im.size == expect, (fn, im.size)
                th = admin.get(base + "/t/" + item["id"])
                assert th.status_code == 200
                Image.open(io.BytesIO(th.content)).load()
                print("  converted", upname or fn, "->", item["kind"], item["width"], "x", item["height"])
            assert_temp_clean(d, "after format conversions")
            print("PASS HEIC/HEIF/AVIF conversion + metadata strip + thumbnails")

            # Malicious / decompression-bomb payloads are rejected without leaving
            # public files, index rows or temp files behind.
            total_before = admin.post(base + "/api/list").json()["total"]
            uploads_dir = Path(d) / "uploads"
            files_before = sum(1 for _ in uploads_dir.rglob("*") if _.is_file())
            r = admin.post(base + "/api/upload", files={"image": ("bomb.png", bomb_png())})
            assert r.status_code == 413, (r.status_code, r.text)
            r = admin.post(base + "/api/upload", files={"image": ("bomb.gif", bomb_gif())})
            assert r.status_code == 413, (r.status_code, r.text)
            r = admin.post(base + "/api/upload", files={"image": ("junk.jpg", b"not an image at all")})
            assert r.status_code == 415, (r.status_code, r.text)
            r = admin.post(base + "/api/upload", files={"image": ("trunc.jpg", (FIX / "privacy.jpg").read_bytes()[:300])})
            assert r.status_code == 415, (r.status_code, r.text)
            r = admin.post(base + "/api/upload", files={"image": ("x.svg", b"<svg xmlns='http://www.w3.org/2000/svg'><script>alert(1)</script></svg>")})
            assert r.status_code == 415, (r.status_code, r.text)
            assert admin.post(base + "/api/list").json()["total"] == total_before
            files_after = sum(1 for _ in uploads_dir.rglob("*") if _.is_file())
            assert files_after == files_before, "rejected upload left files on disk"
            assert_temp_clean(d, "after malicious uploads")
            print("PASS malicious images and decompression bombs rejected + temp cleanup")

            # Client abort during upload leaves no record/temp files; retry succeeds.
            raw_abort_upload(base, FIX / "sample.heic", send_bytes=200000)
            time.sleep(0.6)
            assert admin.post(base + "/api/list").json()["total"] == total_before
            assert_temp_clean(d, "after aborted upload")
            r = upload(admin, base, "privacy.jpg")
            assert r.status_code == 200, r.text
            retry_id = r.json()["id"]
            assert admin.post(base + f"/api/delete?id={retry_id}").status_code == 200
            assert_temp_clean(d, "after retry")
            print("PASS upload abort leaves no data + retry succeeds")

            # Replace preserves ID/URL and updates ETag
            old_etag = requests.get(base + "/i/" + id1).headers["ETag"]
            r = admin.post(base + f"/api/replace?id={id1}", files={"image": ("rotated.jpg", (FIX / "orientation6.jpg").read_bytes())})
            assert r.status_code == 200, r.text
            rep = r.json()
            assert rep["id"] == id1 and rep["url"] == base + "/i/" + id1 and rep["replaced"] is True
            img2 = requests.get(rep["url"])
            assert img2.headers["ETag"] != old_etag
            im = check_jpeg_no_meta(img2.content)
            assert im.size == (80, 120), f"orientation not applied: {im.size}"
            # pixel check: top half red, bottom half blue
            r1, g1, b1 = im.getpixel((40, 20))[:3]
            r2, g2, b2 = im.getpixel((40, 100))[:3]
            assert r1 > 150 and g1 < 120 and b1 < 120, (r1, g1, b1)
            assert b2 > 150 and r2 < 120, (r2, g2, b2)
            # files on disk separate from DB; no BLOB content column
            con = sqlite3.connect(Path(d) / "yupic.db")
            cols = [x[1] for x in con.execute("PRAGMA table_info(pics)")]
            assert "content" not in cols and "path" in cols and "sha256" in cols
            row = con.execute("SELECT path,storage,size FROM pics WHERE id=?", (id1,)).fetchone()
            assert row[1] == "local" and (Path(d) / row[0]).exists()
            con.close()
            print("PASS replace preserves URL, orientation corrected, file storage separated")

            # Single metadata cleanup (force) keeps URL
            r = admin.post(base + f"/api/cleanup/one?id={id1}&force=1")
            assert r.status_code == 200, r.text
            assert r.json()["result"]["status"] == "success"
            assert requests.get(base + "/i/" + id1).status_code == 200
            print("PASS single metadata cleanup keeps URL")

            # Public upload switch off -> anon 403, admin still allowed
            r = admin.post(base + "/api/settings/save", json={"publicUpload": False, "uploadClosedMessage": "维护中，暂停上传"})
            assert r.status_code == 200, r.text
            assert requests.get(base + "/api/site").json()["publicUpload"] is False
            r = upload(anon, base, "privacy.jpg")
            assert r.status_code == 403 and "维护中" in r.text, r.text
            r = upload(admin, base, "privacy.jpg")
            assert r.status_code == 200, r.text
            admin.post(base + "/api/settings/save", json={"publicUpload": True})
            print("PASS public upload switch + admin still uploads when closed")

            # Limits: max size, max pixels, min disk
            admin.post(base + "/api/settings/save", json={"maxSizeMB": 1})
            r = upload(admin, base, "sample.heic")
            assert r.status_code == 413, r.status_code
            admin.post(base + "/api/settings/save", json={"maxSizeMB": 20, "maxPixelsMP": 1})
            r = upload(admin, base, "sample.heic")
            assert r.status_code == 413, (r.status_code, r.text)
            admin.post(base + "/api/settings/save", json={"maxPixelsMP": 24, "minFreeMB": 999999})
            r = upload(admin, base, "privacy.jpg")
            assert r.status_code == 507, (r.status_code, r.text)
            admin.post(base + "/api/settings/save", json={"minFreeMB": 1024})
            print("PASS size / pixel / disk-space server limits")

            # Anonymous rate limit + spoofed X-Forwarded-For does not bypass
            # So far anon attempts in this minute: privacy(1) + public-off not counted (403 before minute) = 1
            # Upload 2 more anon to reach 3, then set limit 3 and expect 429 despite fake XFF.
            assert upload(anon, base, "alpha.png").status_code == 200
            assert upload(anon, base, "anim.gif").status_code == 200
            admin.post(base + "/api/settings/save", json={"ipPerMinute": 3})
            r = upload(anon, base, "alpha.webp", headers={"X-Forwarded-For": "203.0.113.77", "X-Real-IP": "203.0.113.77"})
            assert r.status_code == 429, (r.status_code, r.text)
            admin.post(base + "/api/settings/save", json={"ipPerMinute": 100})
            # Daily per-IP capacity (1 MiB) rejects 2.9 MiB HEIC
            admin.post(base + "/api/settings/save", json={"ipDailyMB": 1})
            r = upload(anon, base, "sample.heic")
            assert r.status_code == 429 and "容量" in r.text, (r.status_code, r.text)
            admin.post(base + "/api/settings/save", json={"ipDailyMB": 200, "siteDailyMB": 1})
            r = upload(anon, base, "sample.heic")
            assert r.status_code == 429 and "全站" in r.text, (r.status_code, r.text)
            admin.post(base + "/api/settings/save", json={"siteDailyMB": 1024})
            print("PASS anonymous rate limit + spoofed XFF ignored + IP/site daily capacity")

            # API token: create, upload even when public closed, disable, delete
            r = admin.post(base + "/api/tokens/create", json={"name": "PicGo 测试", "expiresDays": 30})
            assert r.status_code == 200, r.text
            tok = r.json()["token"]
            tid = r.json()["item"]["id"]
            assert tok.startswith("yp_")
            toks = admin.post(base + "/api/tokens/list").json()["items"]
            assert toks[0]["name"] == "PicGo 测试" and toks[0]["prefix"] == tok[:11]
            assert tok not in json.dumps(toks)
            admin.post(base + "/api/settings/save", json={"publicUpload": False})
            r = upload(requests.Session(), base, "privacy.jpg", auth=tok)
            assert r.status_code == 200, r.text
            body = r.json()
            assert body["success"] is True and body["url"].startswith(base + "/i/") and body["data"]["url"] == body["url"]
            tok_id = body["id"]
            # token has upload only, no admin rights
            assert requests.post(base + "/api/list", headers={"Authorization": "Bearer " + tok, "X-YuPic": "1"}).status_code == 401
            assert requests.post(base + f"/api/delete?id={tok_id}", headers={"Authorization": "Bearer " + tok, "X-YuPic": "1"}).status_code == 401
            admin.post(base + "/api/settings/save", json={"publicUpload": True})
            admin.post(base + "/api/tokens/toggle", json={"id": tid, "disabled": True})
            assert upload(requests.Session(), base, "privacy.jpg", auth=tok).status_code == 401
            admin.post(base + "/api/tokens/toggle", json={"id": tid, "disabled": False})
            assert upload(requests.Session(), base, "privacy.jpg", field="file", auth=tok).status_code == 200
            admin.post(base + "/api/tokens/delete", json={"id": tid})
            assert upload(requests.Session(), base, "privacy.jpg", auth=tok).status_code == 401
            # token hash stored, not plaintext
            con = sqlite3.connect(Path(d) / "yupic.db")
            raw_tokens = con.execute("SELECT token_hash,prefix FROM tokens").fetchall()
            con.close()
            assert all(tok not in row[0] for row in raw_tokens)
            # Expired token is rejected.
            r = admin.post(base + "/api/tokens/create", json={"name": "过期测试", "expiresDays": 1})
            assert r.status_code == 200, r.text
            etok = r.json()["token"]
            etid = r.json()["item"]["id"]
            con = sqlite3.connect(Path(d) / "yupic.db")
            con.execute("UPDATE tokens SET expires_at=? WHERE id=?", (int(time.time() * 1000) - 60000, etid))
            con.commit()
            con.close()
            assert upload(requests.Session(), base, "privacy.jpg", auth=etok).status_code == 401
            admin.post(base + "/api/tokens/delete", json={"id": etid})
            print("PASS API Token create/upload/disable/delete/expiry + upload-only permission")

            # Server-side concurrency limit (MaxConcurrency=1 with parallel HEIC uploads).
            admin.post(base + "/api/settings/save", json={"maxConcurrency": 1})
            r = admin.post(base + "/api/tokens/create", json={"name": "并发测试", "expiresDays": 1})
            assert r.status_code == 200, r.text
            ctok = r.json()["token"]
            cid = r.json()["item"]["id"]
            results = []
            barrier = threading.Barrier(3)
            heic_bytes = (FIX / "sample.heic").read_bytes()
            def one_upload():
                barrier.wait()
                resp = requests.post(
                    base + "/api/v1/upload",
                    headers={"Authorization": "Bearer " + ctok},
                    files={"image": ("sample.heic", heic_bytes)},
                    timeout=60,
                )
                results.append(resp.status_code)
            threads = [threading.Thread(target=one_upload) for _ in range(3)]
            for t in threads:
                t.start()
            for t in threads:
                t.join()
            assert results.count(200) >= 1, results
            assert results.count(429) >= 1, f"expected concurrency rejection, got {results}"
            assert all(s in (200, 429) for s in results), results
            admin.post(base + "/api/tokens/delete", json={"id": cid})
            admin.post(base + "/api/settings/save", json={"maxConcurrency": 3})
            assert_temp_clean(d, "after concurrent uploads")
            print("PASS upload concurrency limit enforced", sorted(results))

            # Account update invalidates other sessions
            admin2 = admin_session(base)
            assert admin2.post(base + "/api/list").status_code == 200
            r = admin.post(base + "/api/account/update", json={
                "currentPassword": "testadmin999999", "username": "newadmin",
                "newPassword": "NewSecurePass!2026", "confirmPassword": "NewSecurePass!2026"})
            assert r.status_code == 200, r.text
            assert admin2.post(base + "/api/list").status_code == 401, "old session not invalidated"
            assert admin.post(base + "/api/list").status_code == 200, "current session should remain valid"
            assert requests.post(base + "/api/login", json={"username": "admin", "password": "testadmin999999"}).status_code == 401
            admin3 = admin_session(base, "newadmin", "NewSecurePass!2026")
            r = admin3.post(base + "/api/account/logout-others")
            assert r.status_code == 200 and r.json()["removed"] >= 1
            assert admin.post(base + "/api/list").status_code == 401
            con = sqlite3.connect(Path(d) / "yupic.db")
            stored = con.execute("SELECT username,password_hash FROM admins").fetchone()
            con.close()
            assert stored[0] == "newadmin" and "NewSecurePass" not in stored[1] and stored[1].startswith("$2")
            print("PASS username/password update + old session invalidation + logout others + bcrypt")

            # Persistence across restart, env password must not overwrite DB credentials
            srv.restart(password="testadmin999999", user="ignoredenvuser")
            assert requests.post(base + "/api/login", json={"username": "ignoredenvuser", "password": "testadmin999999"}).status_code == 401
            admin = admin_session(base, "newadmin", "NewSecurePass!2026")
            assert requests.get(base + "/i/" + id1).status_code == 200
            assert admin.post(base + "/api/settings/get").json()["publicUpload"] is True
            print("PASS restart persistence + env only initializes admin once")

            # R2 mock
            s3 = MockS3()
            s3.start()
            r = admin.post(base + "/api/settings/save", json={
                "r2AccountId": "testaccount", "r2AccessKeyId": "AKTEST", "r2SecretKey": "SuperSecretR2Key123",
                "r2Bucket": "yupic-test", "r2Endpoint": s3.url, "r2Prefix": "prefix"})
            assert r.status_code == 200, r.text
            sview = admin.post(base + "/api/settings/get").json()
            assert sview["r2SecretKeySet"] is True and "SuperSecretR2Key123" not in json.dumps(sview) and "r2SecretKey" not in sview
            con = sqlite3.connect(Path(d) / "yupic.db")
            raw_settings = con.execute("SELECT value FROM settings WHERE key='config'").fetchone()[0]
            con.close()
            assert "SuperSecretR2Key123" not in raw_settings, "R2 secret stored in plaintext"
            for domain in ("", "https://images.example.org"):
                ui = {k: sview[k] for k in ("r2AccountId", "r2AccessKeyId", "r2Bucket", "r2Endpoint", "r2Prefix")}
                ui["r2PublicDomain"] = domain
                r = admin.post(base + "/api/r2/test", json=ui)
                assert r.status_code == 200, r.text
            r = admin.post(base + "/api/r2/test", json={})
            assert r.status_code == 200, r.text
            admin.post(base + "/api/settings/save", json={"defaultStorage": "r2"})
            r = upload(admin, base, "alpha.png")
            assert r.status_code == 200, r.text
            r2id = r.json()["id"]
            lst = admin.post(base + "/api/list").json()["items"]
            r2pic = [x for x in lst if x["id"] == r2id][0]
            assert r2pic["storage"] == "r2"
            assert requests.get(r2pic["url"]).status_code == 200
            # replace on R2 preserves URL
            r = admin.post(base + f"/api/replace?id={r2id}", files={"image": ("p.jpg", (FIX / "privacy.jpg").read_bytes())})
            assert r.status_code == 200 and r.json()["id"] == r2id
            assert check_jpeg_no_meta(requests.get(r2pic["url"]).content)
            # Backup manifest must explicitly state that R2 objects are not included.
            r = admin.post(base + "/api/backup/create")
            assert r.status_code == 200, r.text
            rbname = r.json()["item"]["name"]
            rdl = requests.get(base + "/api/backup/download?name=" + rbname, cookies=admin.cookies)
            assert rdl.status_code == 200
            with zipfile.ZipFile(io.BytesIO(rdl.content)) as rzf:
                rman = json.loads(rzf.read("manifest.json"))
            assert rman["includesR2Objects"] is False, rman
            assert rman["r2Pics"] >= 1 and rman["localPics"] >= 0, rman
            assert "R2" in rman.get("scope", ""), rman
            assert admin.post(base + "/api/backup/delete", json={"name": rbname}).status_code == 200
            # migrate all to local then all to r2
            r = admin.post(base + "/api/storage/migrate/batch", json={"target": "local", "all": True})
            assert r.status_code == 200, r.text
            assert r.json()["failed"] == 0, r.json()
            lst = admin.post(base + "/api/list").json()["items"]
            assert all(x["storage"] == "local" for x in lst)
            r = admin.post(base + "/api/storage/migrate/batch", json={"target": "r2", "all": True})
            assert r.status_code == 200, r.text
            assert r.json()["failed"] == 0, r.json()
            lst = admin.post(base + "/api/list").json()["items"]
            assert all(x["storage"] == "r2" for x in lst)
            assert all(requests.get(x["url"]).status_code == 200 for x in lst[:5])
            # delete on R2
            assert admin.post(base + f"/api/delete?id={r2id}").status_code == 200
            assert requests.get(r2pic["url"]).status_code == 404
            admin.post(base + "/api/settings/save", json={"defaultStorage": "local"})
            # Bring everything back to local so the backup is self-contained.
            r = admin.post(base + "/api/storage/migrate/batch", json={"target": "local", "all": True})
            assert r.status_code == 200 and r.json()["failed"] == 0, r.text
            s3.stop()
            print("PASS R2 encrypted config, connection test, upload/read/replace/delete, local<->R2 migration")

            # Backup create/download/restore
            r = admin.post(base + "/api/backup/create")
            assert r.status_code == 200, r.text
            bname = r.json()["item"]["name"]
            dl = requests.get(base + "/api/backup/download?name=" + bname, cookies=admin.cookies)
            assert dl.status_code == 200 and dl.headers["Content-Type"] == "application/zip"
            zf = zipfile.ZipFile(io.BytesIO(dl.content))
            names = zf.namelist()
            assert "manifest.json" in names and "yupic.db" in names and "secret.key" in names
            assert any(n.startswith("uploads/") for n in names)
            manifest = json.loads(zf.read("manifest.json"))
            assert manifest["format"] == "yupic-backup-v2"
            # add a new pic after backup, then restore backup
            r = upload(admin, base, "privacy.jpg")
            new_id = r.json()["id"]
            assert requests.get(base + "/i/" + new_id).status_code == 200
            r = admin.post(base + "/api/backup/restore", files={"backup": (bname, dl.content)})
            assert r.status_code == 200, r.text
            assert requests.get(base + "/i/" + new_id).status_code == 404, "restore did not roll back new image"
            assert requests.get(base + "/i/" + id1).status_code == 200
            admin = admin_session(base, "newadmin", "NewSecurePass!2026")
            bl = admin.post(base + "/api/backup/list").json()["items"]
            assert any(x["type"] == "pre-restore" for x in bl)
            print("PASS backup create/download/validate/restore with pre-restore copy")

            # Scheduled backup (initial check after 30s on fresh server below)
        finally:
            srv.stop()


class MockS3:
    def __init__(self):
        self.objects = {}
        self.httpd = None
        self.thread = None

    def start(self):
        parent = self

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def _key(self):
                return self.path.split("?", 1)[0]

            def do_PUT(self):
                n = int(self.headers.get("Content-Length", "0"))
                parent.objects[self._key()] = self.rfile.read(n)
                self.send_response(200)
                self.send_header("Content-Length", "0")
                self.end_headers()

            def do_GET(self):
                b = parent.objects.get(self._key())
                if b is None:
                    self.send_response(404)
                    self.end_headers()
                    return
                self.send_response(200)
                self.send_header("Content-Length", str(len(b)))
                self.end_headers()
                self.wfile.write(b)

            def do_HEAD(self):
                b = parent.objects.get(self._key())
                self.send_response(200 if b is not None else 404)
                self.send_header("Content-Length", str(len(b) if b is not None else 0))
                self.end_headers()

            def do_DELETE(self):
                parent.objects.pop(self._key(), None)
                self.send_response(204)
                self.end_headers()

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.url = f"http://127.0.0.1:{self.httpd.server_address[1]}"
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()

    def stop(self):
        if self.httpd:
            self.httpd.shutdown()
            self.httpd.server_close()


def test_legacy_migration():
    print("== legacy Alpha.1.x database migration ==")
    with tempfile.TemporaryDirectory() as d:
        dbp = Path(d) / "yupic.db"
        con = sqlite3.connect(dbp)
        con.execute("CREATE TABLE pics(id TEXT PRIMARY KEY,name TEXT,kind TEXT,stamp INTEGER,content BLOB)")
        id_jpg = "a" * 36
        id_png = "b" * 36
        jpg = (FIX / "privacy.jpg").read_bytes()
        png = (FIX / "alpha.png").read_bytes()
        con.execute("INSERT INTO pics VALUES(?,?,?,?,?)", (id_jpg, "旧照片.jpg", "jpeg", 1700000000000, jpg))
        con.execute("INSERT INTO pics VALUES(?,?,?,?,?)", (id_png, "透明图.png", "png", 1700000001000, png))
        # Simulate an interrupted previous migration: stale pics_v2 and wrong file content.
        con.execute("CREATE TABLE pics_v2(id TEXT PRIMARY KEY)")
        con.commit()
        con.close()
        stale = Path(d) / "uploads" / "2023" / "11" / (id_jpg + ".jpg")
        stale.parent.mkdir(parents=True, exist_ok=True)
        stale.write_bytes(b"stale broken file")
        srv = Server(d, password="legacyadminpass", user="admin", extra_env={"YP_UPLOAD": "legacyuploadpass123"})
        srv.start()
        base = srv.base
        try:
            assert requests.get(base + "/i/" + id_jpg).content == jpg, "migrated JPEG content changed"
            assert requests.get(base + "/i/" + id_png).content == png, "migrated PNG content changed"
            con = sqlite3.connect(dbp)
            tables = [x[0] for x in con.execute("SELECT name FROM sqlite_master WHERE type='table'")]
            assert "pics_legacy" in tables and "pics_v2" not in tables
            cols = [x[1] for x in con.execute("PRAGMA table_info(pics)")]
            assert "content" not in cols
            rows = con.execute("SELECT id,name,kind,stamp,metadata_status FROM pics ORDER BY stamp").fetchall()
            assert rows == [(id_jpg, "旧照片.jpg", "jpeg", 1700000000000, "legacy"), (id_png, "透明图.png", "png", 1700000001000, "legacy")], rows
            legacy_count = con.execute("SELECT count(*) FROM pics_legacy").fetchone()[0]
            assert legacy_count == 2
            con.close()
            backups = list((Path(d) / "backups").glob("yupic-pre-alpha2-*.db"))
            assert backups, "pre-migration backup missing"
            # Pre-migration backup must be a readable SQLite DB with the legacy rows.
            bcon = sqlite3.connect(backups[0])
            brows = bcon.execute("SELECT id,content FROM pics ORDER BY id").fetchall()
            bcon.close()
            assert brows == [(id_jpg, jpg), (id_png, png)], "pre-migration backup content mismatch"
            admin = admin_session(base, "admin", "legacyadminpass")
            # old password inherited; admin username default admin
            lst = admin.post(base + "/api/list").json()["items"]
            assert len(lst) == 2 and {x["id"] for x in lst} == {id_jpg, id_png}
            # cleanup single: strips metadata, URL unchanged
            r = admin.post(base + f"/api/cleanup/one?id={id_jpg}")
            assert r.status_code == 200, r.text
            res = r.json()["result"]
            assert res["status"] == "success" and res["saved"] > 0
            out = requests.get(base + "/i/" + id_jpg).content
            assert out != jpg and len(out) < len(jpg)
            check_jpeg_no_meta(out)
            # Batch privacy cleanup on legacy PNG preserves alpha and URL.
            r = admin.post(base + "/api/cleanup/batch", json={"ids": [id_png]})
            assert r.status_code == 200, r.text
            assert r.json()["success"] == 1 and r.json()["failed"] == 0, r.json()
            im = Image.open(io.BytesIO(requests.get(base + "/i/" + id_png).content))
            assert im.mode == "RGBA" and im.getpixel((0, 0))[3] == 0
            lst = admin.post(base + "/api/list").json()["items"]
            assert all(x["metadataStatus"] == "cleaned" for x in lst)
            # legacy table cleanup requires confirm + creates backup
            assert admin.post(base + "/api/legacy/cleanup", json={"confirm": False}).status_code == 400
            r = admin.post(base + "/api/legacy/cleanup", json={"confirm": True})
            assert r.status_code == 200, r.text
            assert r.json()["result"]["dropped"] is True
            assert (Path(d) / "backups" / r.json()["result"]["backup"]).exists()
            con = sqlite3.connect(dbp)
            tables = [x[0] for x in con.execute("SELECT name FROM sqlite_master WHERE type='table'")]
            con.close()
            assert "pics_legacy" not in tables
            assert requests.get(base + "/i/" + id_jpg).status_code == 200
            assert requests.get(base + "/i/" + id_png).status_code == 200
            print("PASS legacy BLOB migration (idempotent recovery, pre-backup verified, IDs/names/timestamps/content/URLs preserved, YP_UPLOAD tolerated, old BLOBs retained until explicit cleanup)")
        finally:
            srv.stop()



def test_proxy_https_cookie():
    print("== trusted reverse proxy / Cloudflare real IP / HTTPS cookie ==")
    with tempfile.TemporaryDirectory() as d:
        srv = Server(d, password="testadmin999999", extra_env={
            "YP_TRUSTED_PROXIES": "127.0.0.1,::1",
            "YP_TRUST_CLOUDFLARE": "1",
            "YP_UPLOAD": "legacy-upload-pass-ignored",
        })
        srv.start()
        base = srv.base
        try:
            admin = admin_session(base)
            r = admin.post(base + "/api/settings/save", json={"ipPerMinute": 1, "ipDailyMB": 200})
            assert r.status_code == 200, r.text
            anon = requests.Session()
            anon.headers["X-YuPic"] = "1"
            jpg = (FIX / "privacy.jpg").read_bytes()

            def up(headers):
                return anon.post(base + "/api/upload", files={"image": ("p.jpg", jpg)}, headers=headers)

            # CF-Connecting-IP is authoritative when coming from a trusted proxy.
            assert up({"CF-Connecting-IP": "198.51.100.10", "X-Forwarded-For": "203.0.113.1"}).status_code == 200
            assert up({"CF-Connecting-IP": "198.51.100.10", "X-Forwarded-For": "203.0.113.2"}).status_code == 429
            assert up({"CF-Connecting-IP": "198.51.100.11", "X-Forwarded-For": "203.0.113.2"}).status_code == 200

            # Without CF header, the right-most untrusted XFF entry is used; a
            # spoofed left-most entry cannot bypass the per-IP limit.
            assert up({"X-Forwarded-For": "198.51.100.20, 127.0.0.1"}).status_code == 200
            assert up({"X-Forwarded-For": "1.2.3.4, 198.51.100.20, 127.0.0.1"}).status_code == 429
            assert up({"X-Forwarded-For": "198.51.100.21, 127.0.0.1"}).status_code == 200

            con = sqlite3.connect(Path(d) / "yupic.db")
            ips = {row[0] for row in con.execute("SELECT ip FROM usage_log")}
            con.close()
            assert {"198.51.100.10", "198.51.100.11", "198.51.100.20", "198.51.100.21"} <= ips, ips

            # HTTPS behind trusted proxy: Secure cookie and https origin.
            r = requests.post(base + "/api/login", headers={"X-YuPic": "1", "X-Forwarded-Proto": "https"},
                              json={"username": "admin", "password": "testadmin999999"})
            assert r.status_code == 200, r.text
            cookie = r.headers.get("Set-Cookie", "")
            assert "yp_admin=" in cookie and "Secure" in cookie and "HttpOnly" in cookie and "SameSite=Strict" in cookie, cookie
            r2 = requests.post(base + "/api/login", headers={"X-YuPic": "1"},
                               json={"username": "admin", "password": "testadmin999999"})
            assert r2.status_code == 200 and "Secure" not in r2.headers.get("Set-Cookie", "")
            # The Secure cookie is not sent back over plain HTTP by the client...
            plain = requests.Session()
            plain.headers.update({"X-YuPic": "1"})
            assert plain.post(base + "/api/login", json={"username": "admin", "password": "testadmin999999"}).status_code == 200
            assert plain.post(base + "/api/list").status_code == 200  # non-Secure cookie (no proxy HTTPS header)
            # ...while behind HTTPS reverse proxy the origin is https.
            sess_tok = r.cookies.get("yp_admin")
            assert sess_tok
            lst = requests.post(base + "/api/list", headers={
                "X-YuPic": "1", "X-Forwarded-Proto": "https", "Cookie": "yp_admin=" + sess_tok}).json()
            assert lst["origin"].startswith("https://") and lst["items"][0]["url"].startswith("https://"), lst
            print("PASS real client IP (CF + XFF chain), spoof resistance, HTTPS Secure cookie/origin")
        finally:
            srv.stop()


def test_legacy_failure_rollback():
    print("== legacy migration failure rollback & recovery ==")
    with tempfile.TemporaryDirectory() as d:
        dbp = Path(d) / "yupic.db"
        con = sqlite3.connect(dbp)
        con.execute("CREATE TABLE pics(id TEXT PRIMARY KEY,name TEXT,kind TEXT,stamp INTEGER,content BLOB)")
        id_good = "c" * 36
        id_bad = "d" * 36
        jpg = (FIX / "privacy.jpg").read_bytes()
        con.execute("INSERT INTO pics VALUES(?,?,?,?,?)", (id_good, "好图.jpg", "jpeg", 1700000002000, jpg))
        con.execute("INSERT INTO pics VALUES(?,?,?,?,?)", (id_bad, "坏图.bin", "bin", 1700000003000, b"definitely not an image"))
        con.commit()
        con.close()

        env = dict(os.environ, YP_DATA=d, YP_ADDR=f"127.0.0.1:{free_port()}", YP_ADMIN="rollbackadmin999")
        p = subprocess.Popen([str(BIN)], cwd=d, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        try:
            out, _ = p.communicate(timeout=10)
        except subprocess.TimeoutExpired:
            p.kill()
            out, _ = p.communicate()
            raise AssertionError("server should have refused to start on corrupt legacy row")
        assert p.returncode != 0, "migration failure must abort startup"
        text = out.decode("utf-8", "replace")
        assert "迁移" in text, text[-500:]

        # Original legacy table and BLOBs are untouched; temp pics_v2 is removed.
        con = sqlite3.connect(dbp)
        tables = {x[0] for x in con.execute("SELECT name FROM sqlite_master WHERE type='table'")}
        assert "pics" in tables and "pics_legacy" not in tables and "pics_v2" not in tables, tables
        cols = [x[1] for x in con.execute("PRAGMA table_info(pics)")]
        assert "content" in cols
        rows = con.execute("SELECT id,content FROM pics ORDER BY id").fetchall()
        con.close()
        assert dict(rows)[id_good] == jpg and dict(rows)[id_bad] == b"definitely not an image"
        backups = list((Path(d) / "backups").glob("yupic-pre-alpha2-*.db"))
        assert backups, "pre-migration backup missing on failure path"
        bcon = sqlite3.connect(backups[0])
        assert bcon.execute("SELECT count(*) FROM pics").fetchone()[0] == 2
        bcon.close()

        # Admin repairs the corrupt row; next start migrates the remaining image.
        con = sqlite3.connect(dbp)
        con.execute("DELETE FROM pics WHERE id=?", (id_bad,))
        con.commit()
        con.close()
        srv = Server(d, password="rollbackadmin999")
        srv.start()
        base = srv.base
        try:
            assert requests.get(base + "/i/" + id_good).content == jpg
            admin = admin_session(base, "admin", "rollbackadmin999")
            lst = admin.post(base + "/api/list").json()
            assert lst["total"] == 1 and lst["items"][0]["id"] == id_good
            print("PASS migration failure rolls back cleanly, backup kept, repair+retry migrates remaining data")
        finally:
            srv.stop()


def test_legacy_disk_space():
    print("== legacy migration disk-space guard ==")
    with tempfile.TemporaryDirectory() as d:
        mnt = Path(d) / "tiny"
        mnt.mkdir()
        use_sudo = False
        if os.geteuid() == 0:
            r = subprocess.run(["mount", "-t", "tmpfs", "-o", "size=2M", "tmpfs", str(mnt)], capture_output=True, text=True)
        else:
            r = subprocess.run(["sudo", "-n", "mount", "-t", "tmpfs", "-o", "size=2M", "tmpfs", str(mnt)], capture_output=True, text=True)
            use_sudo = r.returncode == 0
            if use_sudo:
                subprocess.run(["sudo", "-n", "chown", f"{os.getuid()}:{os.getgid()}", str(mnt)], capture_output=True)
        if r.returncode != 0:
            print("SKIP disk-space guard (tmpfs mount unavailable):", r.stderr.strip())
            return
        try:
            dbp = mnt / "yupic.db"
            con = sqlite3.connect(dbp)
            con.execute("CREATE TABLE pics(id TEXT PRIMARY KEY,name TEXT,kind TEXT,stamp INTEGER,content BLOB)")
            id_jpg = "e" * 36
            jpg = (FIX / "privacy.jpg").read_bytes()
            con.execute("INSERT INTO pics VALUES(?,?,?,?,?)", (id_jpg, "空间不足.jpg", "jpeg", 1700000004000, jpg))
            con.commit()
            con.close()
            env = dict(os.environ, YP_DATA=str(mnt), YP_ADDR=f"127.0.0.1:{free_port()}", YP_ADMIN="diskfulladmin999")
            p = subprocess.Popen([str(BIN)], cwd=str(mnt), env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            try:
                out, _ = p.communicate(timeout=10)
            except subprocess.TimeoutExpired:
                p.kill()
                out, _ = p.communicate()
                raise AssertionError("server should stop when free disk space is insufficient for migration")
            assert p.returncode != 0
            text = out.decode("utf-8", "replace")
            assert "磁盘空间不足" in text, text[-500:]
            con = sqlite3.connect(dbp)
            tables = {x[0] for x in con.execute("SELECT name FROM sqlite_master WHERE type='table'")}
            rows = con.execute("SELECT id,content FROM pics").fetchall()
            con.close()
            assert "pics" in tables and "pics_legacy" not in tables
            assert rows == [(id_jpg, jpg)], "legacy data changed on insufficient disk space"
            assert not list((mnt / "backups").glob("*.db")), "no backup should be written when space is insufficient"
            print("PASS insufficient disk space aborts before backup/migration, original data intact")
        finally:
            cmd = ["umount", str(mnt)] if not use_sudo else ["sudo", "-n", "umount", str(mnt)]
            subprocess.run(cmd, capture_output=True)


def make_noise_png(path, size=(700, 500)):
    """Create an incompressible valid PNG of roughly 1 MiB for quota tests."""
    im = Image.frombytes("RGB", size, os.urandom(size[0] * size[1] * 3))
    im.save(path, "PNG")
    return path


def open_slow_upload(base, filename="slow.jpg", total=4 << 20, send_bytes=512):
    """Open a multipart upload, send only a prefix, and keep the socket open."""
    host, port = base.replace("http://", "").split(":")
    boundary = "----YuPicSlowBoundary"
    prefix = (
        f"--{boundary}\r\n"
        f'Content-Disposition: form-data; name="image"; filename="{filename}"\r\n'
        "Content-Type: image/jpeg\r\n\r\n"
    ).encode()
    tail = f"\r\n--{boundary}--\r\n".encode()
    body_len = len(prefix) + total + len(tail)
    req = (
        f"POST /api/upload HTTP/1.1\r\nHost: {host}:{port}\r\n"
        "X-YuPic: 1\r\n"
        f"Content-Type: multipart/form-data; boundary={boundary}\r\n"
        f"Content-Length: {body_len}\r\nConnection: close\r\n\r\n"
    ).encode()
    s = socket.create_connection((host, int(port)), timeout=10)
    s.sendall(req + prefix + b"\x00" * send_bytes)
    return s


def test_upload_concurrency_quota_cancel():
    print("== anonymous concurrency cap / atomic daily quota / cancel slot release ==")
    with tempfile.TemporaryDirectory() as d:
        srv = Server(d, password="testadmin999999")
        srv.start()
        base = srv.base
        try:
            admin = admin_session(base)
            r = admin.post(base + "/api/settings/save", json={
                "maxConcurrency": 3, "ipPerMinute": 100, "ipDailyMB": 200, "siteDailyMB": 1024, "maxSizeMB": 20})
            assert r.status_code == 200, r.text
            anon = requests.Session()
            anon.headers["X-YuPic"] = "1"
            jpg = (FIX / "privacy.jpg").read_bytes()

            # Two slow anonymous requests hold both anonymous slots. A third
            # anonymous request is rejected immediately, while an admin upload
            # still gets the reserved third slot.
            s1 = open_slow_upload(base, "slow1.jpg")
            s2 = open_slow_upload(base, "slow2.jpg")
            try:
                time.sleep(0.3)
                r = anon.post(base + "/api/upload", files={"image": ("a.jpg", jpg)}, timeout=10)
                assert r.status_code == 429 and "繁忙" in r.text, (r.status_code, r.text)
                r = admin.post(base + "/api/upload", files={"image": ("admin.jpg", jpg)}, timeout=30)
                assert r.status_code == 200, (r.status_code, r.text)
            finally:
                s1.close()
                s2.close()

            # Closing the slow sockets must release their slots promptly.
            deadline = time.time() + 5
            ok = False
            while time.time() < deadline:
                r = anon.post(base + "/api/upload", files={"image": ("a.jpg", jpg)}, timeout=10)
                if r.status_code == 200:
                    ok = True
                    break
                assert r.status_code == 429, (r.status_code, r.text)
                time.sleep(0.15)
            assert ok, "anonymous upload slots were not released after aborted requests"
            assert_temp_clean(d, "after slow aborted uploads")
            print("PASS anonymous concurrency capped at 2/3 with slot reserved for admin + abort releases slot")

            # Atomic daily site quota: three ~750 KiB uploads against a 2 MiB
            # limit; concurrent reservations/commits must never overshoot.
            r = admin.post(base + "/api/settings/save", json={"siteDailyMB": 2, "ipDailyMB": 200, "maxConcurrency": 3, "ipPerMinute": 100})
            assert r.status_code == 200, r.text
            files = [make_noise_png(Path(d) / f"quota-{i}.png") for i in range(3)]
            results = []
            barrier = threading.Barrier(3)
            def one_quota_upload(p):
                barrier.wait()
                resp = anon.post(base + "/api/upload", files={"image": (p.name, p.read_bytes())}, timeout=60)
                results.append((resp.status_code, resp.json()))
            threads = [threading.Thread(target=one_quota_upload, args=(p,)) for p in files]
            for t in threads:
                t.start()
            for t in threads:
                t.join()
            codes = [c for c, _ in results]
            assert codes.count(200) >= 1, codes
            assert codes.count(429) >= 1, codes
            assert all(c in (200, 429) for c in codes), codes
            stored = sum(body.get("size", 0) for c, body in results if c == 200)
            assert stored <= 2 * 1024 * 1024, stored
            con = sqlite3.connect(Path(d) / "yupic.db")
            used = con.execute("SELECT COALESCE(SUM(bytes),0) FROM usage_log WHERE anon=1").fetchone()[0]
            con.close()
            assert used <= 2 * 1024 * 1024, (used, codes, stored, [(Path(f).stat().st_size) for f in files])
            assert_temp_clean(d, "after quota uploads")
            print("PASS concurrent daily quota reservation/commit stayed within 2 MiB", codes, "stored", stored, "used", used)

            # Cancellation during request-body parsing with MaxConcurrency=1:
            # the single slot must be reusable right after the socket closes.
            r = admin.post(base + "/api/settings/save", json={"siteDailyMB": 1024, "maxConcurrency": 1})
            assert r.status_code == 200, r.text
            s = open_slow_upload(base, "cancel.jpg", total=2 << 20, send_bytes=1024)
            time.sleep(0.25)
            r = anon.post(base + "/api/upload", files={"image": ("a.jpg", jpg)}, timeout=10)
            assert r.status_code == 429, (r.status_code, r.text)
            s.close()
            deadline = time.time() + 5
            ok = False
            while time.time() < deadline:
                r = anon.post(base + "/api/upload", files={"image": ("a.jpg", jpg)}, timeout=10)
                if r.status_code == 200:
                    ok = True
                    break
                assert r.status_code == 429, (r.status_code, r.text)
                time.sleep(0.1)
            assert ok, "single upload slot not released after cancel"
            assert_temp_clean(d, "after single-slot cancel")
            print("PASS cancelled upload releases the only concurrency slot and cleans temp files")
        finally:
            srv.stop()


def test_restore_rollback():
    print("== restore failure rollback keeps live data intact ==")
    with tempfile.TemporaryDirectory() as d:
        srv = Server(d, password="testadmin999999")
        srv.start()
        base = srv.base
        try:
            admin = admin_session(base)
            r = upload(admin, base, "privacy.jpg")
            assert r.status_code == 200, r.text
            old_id = r.json()["id"]
            r = admin.post(base + "/api/backup/create")
            assert r.status_code == 200, r.text
            bname = r.json()["item"]["name"]
            dl = requests.get(base + "/api/backup/download?name=" + bname, cookies=admin.cookies)
            assert dl.status_code == 200
            with zipfile.ZipFile(io.BytesIO(dl.content)) as zin:
                items = {n: zin.read(n) for n in zin.namelist()}
            # Corrupt only the restored settings JSON. ZIP/manifest/DB integrity
            # checks and image hashes still pass, so failure happens after the
            # live files have been moved away and must trigger rollback.
            bad_db = Path(d) / "bad-restore.db"
            bad_db.write_bytes(items["yupic.db"])
            con = sqlite3.connect(bad_db)
            con.execute("UPDATE settings SET value=? WHERE key='config'", ("{broken-json",))
            con.commit()
            con.close()
            items["yupic.db"] = bad_db.read_bytes()
            buf = io.BytesIO()
            with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as zout:
                for n, data in items.items():
                    zout.writestr(n, data)
            r = admin.post(base + "/api/backup/restore", files={"backup": ("broken.zip", buf.getvalue())})
            assert r.status_code == 500 and "回滚" in r.text, (r.status_code, r.text)
            assert requests.get(base + "/i/" + old_id).status_code == 200, "old image lost after rollback"
            assert admin.post(base + "/api/list").json()["total"] == 1, "old database not restored"
            r = upload(admin, base, "privacy.jpg")
            assert r.status_code == 200, r.text
            assert requests.get(r.json()["url"]).status_code == 200
            assert_temp_clean(d, "after failed restore rollback")
            print("PASS failed restore rolled back DB/files and remained writable")
        finally:
            srv.stop()


def test_scheduled_backup_and_limits():
    print("== scheduled backup ==")
    with tempfile.TemporaryDirectory() as d:
        srv = Server(d, password="testadmin999999")
        srv.start()
        base = srv.base
        try:
            admin = admin_session(base)
            r = admin.post(base + "/api/settings/save", json={"backupEnabled": True, "backupIntervalHours": 1, "backupKeep": 3})
            assert r.status_code == 200, r.text
            deadline = time.time() + 45
            found = False
            while time.time() < deadline:
                items = admin.post(base + "/api/backup/list").json()["items"]
                if any(x["type"] == "regular" for x in items):
                    found = True
                    break
                time.sleep(2)
            assert found, "scheduled backup did not run within 45s"
            print("PASS scheduled backup created automatically")
        finally:
            srv.stop()


def test_login_rate_limit():
    print("== login brute-force limit ==")
    with tempfile.TemporaryDirectory() as d:
        srv = Server(d, password="testadmin999999")
        srv.start()
        base = srv.base
        try:
            s = requests.Session()
            s.headers["X-YuPic"] = "1"
            for i in range(8):
                r = s.post(base + "/api/login", json={"username": "admin", "password": "wrong"})
                assert r.status_code == 401, (i, r.status_code)
            r = s.post(base + "/api/login", json={"username": "admin", "password": "testadmin999999"})
            assert r.status_code == 429, f"expected lockout, got {r.status_code}"
            print("PASS login failure limit (8 failures -> 429)")
        finally:
            srv.stop()


if __name__ == "__main__":
    tests = [test_main, test_legacy_migration, test_legacy_failure_rollback, test_legacy_disk_space,
             test_proxy_https_cookie, test_login_rate_limit, test_upload_concurrency_quota_cancel,
             test_restore_rollback]
    if "--no-slow" not in sys.argv:
        tests.append(test_scheduled_backup_and_limits)
    for fn in tests:
        fn()
    print("ALL INTEGRATION TESTS PASSED")
