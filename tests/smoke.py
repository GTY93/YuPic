#!/usr/bin/env python3
"""Quick smoke test for YuPic Alpha.2.

Starts the built binary in a temp directory and checks the core path:
anonymous upload, admin login, list, replace, restart persistence, delete.
Run: python3 tests/smoke.py
"""
import os
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

import requests

ROOT = Path(__file__).resolve().parent.parent
BIN = Path(os.environ.get("YP_BIN", ROOT / "yupic")).resolve()
FIX = ROOT / "tests" / "fixtures"


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def main():
    with tempfile.TemporaryDirectory() as d:
        port = free_port()
        base = f"http://127.0.0.1:{port}"
        env = dict(os.environ, YP_ADDR=f"127.0.0.1:{port}", YP_DATA=d, YP_ADMIN="smokeadmin999999")
        env.pop("YP_UPLOAD", None)

        def start():
            p = subprocess.Popen([str(BIN)], cwd=d, env=env,
                                 stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            deadline = time.time() + 15
            while time.time() < deadline:
                try:
                    if requests.get(base + "/api/health", timeout=1).ok:
                        return p
                except Exception:
                    pass
                time.sleep(0.15)
            p.kill()
            raise RuntimeError("server did not start")

        proc = start()
        try:
            anon = requests.Session()
            anon.headers["X-YuPic"] = "1"
            r = anon.post(base + "/api/upload",
                          files={"image": ("privacy.jpg", (FIX / "privacy.jpg").read_bytes())})
            assert r.status_code == 200, r.text
            pic = r.json()
            pic_id, url = pic["id"], pic["url"]
            img = requests.get(url)
            assert img.ok and img.headers["Content-Type"] == "image/jpeg"
            assert b"Exif" not in img.content and b"Secret" not in img.content

            admin = requests.Session()
            admin.headers["X-YuPic"] = "1"
            r = admin.post(base + "/api/login", json={"username": "admin", "password": "smokeadmin999999"})
            assert r.status_code == 200, r.text
            assert admin.post(base + "/api/list").json()["total"] == 1

            r = admin.post(base + f"/api/replace?id={pic_id}",
                           files={"image": ("rotated.jpg", (FIX / "orientation6.jpg").read_bytes())})
            assert r.status_code == 200, r.text
            proc.terminate()
            proc.wait(timeout=8)
            proc = start()
            assert requests.get(url).status_code == 200

            admin = requests.Session()
            admin.headers["X-YuPic"] = "1"
            assert admin.post(base + "/api/login", json={"username": "admin", "password": "smokeadmin999999"}).status_code == 200
            assert admin.post(base + f"/api/delete?id={pic_id}").status_code == 200
            assert requests.get(url).status_code == 404
            print("PASS")
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=8)
            except subprocess.TimeoutExpired:
                proc.kill()


if __name__ == "__main__":
    try:
        main()
    except Exception as e:
        print("FAIL:", e)
        sys.exit(1)
