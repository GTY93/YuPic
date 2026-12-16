#!/usr/bin/env python3
"""Docker container functional checks used by GitHub Actions.

Usage:
  BASE_URL=http://127.0.0.1:8097 YP_ADMIN_PASSWORD=... python3 tests/docker_smoke.py smoke --state /tmp/state.json
  BASE_URL=http://127.0.0.1:8097 YP_ADMIN_PASSWORD=... python3 tests/docker_smoke.py verify /tmp/state.json
"""
import argparse
import io
import json
import os
import sys
from pathlib import Path

import requests
from PIL import Image

ROOT = Path(__file__).resolve().parent.parent
FIX = ROOT / "tests" / "fixtures"
BASE = os.environ.get("BASE_URL", "http://127.0.0.1:8097").rstrip("/")
PASSWORD = os.environ.get("YP_ADMIN_PASSWORD", "")
USERNAME = os.environ.get("YP_ADMIN_USERNAME", "admin")


def wait_health():
    import time
    deadline = time.time() + 60
    while time.time() < deadline:
        try:
            r = requests.get(BASE + "/api/health", timeout=2)
            if r.ok:
                return r.json()
        except Exception:
            pass
        time.sleep(1)
    raise AssertionError("container health check failed")


def admin_session():
    s = requests.Session()
    s.headers["X-YuPic"] = "1"
    r = s.post(BASE + "/api/login", json={"username": USERNAME, "password": PASSWORD})
    assert r.status_code == 200, f"login failed: {r.status_code} {r.text}"
    return s


def smoke(state_path):
    h = wait_health()
    assert h["ok"] and h["version"] == "1.0.0-alpha.2.1", h
    admin = admin_session()

    # Upload formats that depend on libvips inside the image.
    expected = [
        ("privacy.jpg", "jpeg"),
        ("alpha.png", "png"),
        ("anim.gif", "gif"),
        ("alpha.webp", "webp"),
        ("anim.webp", "webp"),
        ("sample.heic", "jpeg"),
        ("sample.avif", "jpeg"),
    ]
    uploaded = {}
    for fn, kind in expected:
        p = FIX / fn
        if not p.exists():
            raise AssertionError(f"missing fixture {fn}")
        r = admin.post(BASE + "/api/upload", files={"image": (fn, p.read_bytes())})
        assert r.status_code == 200, f"{fn}: {r.status_code} {r.text}"
        item = r.json()
        assert item["kind"] == kind, (fn, item)
        body = requests.get(item["url"])
        assert body.status_code == 200, (fn, body.status_code)
        assert b"Secret" not in body.content, f"{fn} metadata leak"
        if fn == "anim.webp":
            im = Image.open(io.BytesIO(body.content))
            assert getattr(im, "n_frames", 1) == 3, "animated WebP frames lost"
        if fn in ("sample.heic", "sample.avif"):
            Image.open(io.BytesIO(body.content)).load()
        th = admin.get(BASE + "/t/" + item["id"])
        assert th.status_code == 200, f"{fn} thumbnail failed"
        uploaded[fn] = {"id": item["id"], "url": item["url"]}

    lst = admin.post(BASE + "/api/list").json()
    assert lst["total"] == len(expected), lst["total"]
    if state_path:
        Path(state_path).write_text(json.dumps({"uploaded": uploaded, "total": lst["total"]}))
    print(f"PASS docker smoke: health, login, {len(expected)} formats, thumbnails, list")


def verify(state_path):
    h = wait_health()
    assert h["ok"], h
    state = json.loads(Path(state_path).read_text())
    admin = admin_session()
    lst = admin.post(BASE + "/api/list").json()
    assert lst["total"] >= state["total"], (lst["total"], state["total"])
    for fn, info in state["uploaded"].items():
        r = requests.get(info["url"])
        assert r.status_code == 200, f"{fn} lost after container recreate: {r.status_code}"
        assert len(r.content) > 0
    print(f"PASS docker persistence: {len(state['uploaded'])} images and admin login survived container recreate")


def main():
    ap = argparse.ArgumentParser()
    sub = ap.add_subparsers(dest="cmd", required=True)
    p1 = sub.add_parser("smoke")
    p1.add_argument("--state", default="")
    p2 = sub.add_parser("verify")
    p2.add_argument("state")
    args = ap.parse_args()
    if args.cmd == "smoke":
        smoke(args.state)
    else:
        verify(args.state)


if __name__ == "__main__":
    try:
        main()
    except Exception as e:
        print("FAIL:", e, file=sys.stderr)
        sys.exit(1)
