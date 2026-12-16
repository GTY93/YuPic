#!/usr/bin/env python3
"""Real-browser frontend acceptance for YuPic Alpha.2.

Drives headless Chromium via Playwright against a running server. Assertions
check observable UI state AND the real upload/settings HTTP results:
  * upload progress reaches intermediate percentages while throttled;
  * a single upload succeeds and its returned URL is publicly readable;
  * a 3-file batch produces 3 successful, distinct uploads;
  * cancelling an in-flight upload creates no server record, and retrying the
    cancelled item succeeds;
  * a network failure shows the error state and the retry button succeeds;
  * admin upload settings are saved through the UI and survive a reload;
  * desktop/mobile layout and theme toggle still work.
Physical-device checks that cannot run here are printed as pending.
"""
import os
import re
import sys
import time
from pathlib import Path

import requests
from PIL import Image
from playwright.sync_api import sync_playwright

ROOT = Path(__file__).resolve().parent.parent
FIX = ROOT / "tests" / "fixtures"
BASE = os.environ.get("BASE_URL", "http://127.0.0.1:8097").rstrip("/")
PASSWORD = os.environ.get("YP_ADMIN_PASSWORD", "")
CHROME = os.environ.get("CHROME_BIN", "/usr/bin/chromium")

results = []


def rec(name, ok, detail=""):
    results.append((name, ok, detail))
    print(("PASS " if ok else "FAIL ") + name + ((" :: " + detail) if detail else ""))


def make_noise(path, size=(900, 650)):
    """Incompressible RGB PNG so throttled uploads take measurable time."""
    im = Image.frombytes("RGB", size, os.urandom(size[0] * size[1] * 3))
    im.save(path, "PNG")
    return path


def make_blank(path, color=(120, 180, 200), size=(64, 64)):
    im = Image.new("RGB", size, color)
    im.save(path, "PNG")
    return path


def admin_api():
    s = requests.Session()
    s.headers["X-YuPic"] = "1"
    r = s.post(BASE + "/api/login", json={"username": "admin", "password": PASSWORD})
    assert r.status_code == 200, f"admin API login failed: {r.status_code} {r.text}"
    return s


def image_total(s):
    r = s.post(BASE + "/api/list")
    assert r.status_code == 200, f"list failed: {r.status_code} {r.text}"
    return r.json()["total"]


def clear_queue(pg):
    btn = pg.get_by_role("button", name="清除已结束")
    if btn.count() > 0:
        btn.first.click()
        pg.wait_for_timeout(120)


def wait_upload_success(pg, expected_items=1, timeout=35):
    pg.wait_for_function(
        "n => document.querySelectorAll('.queue-item').length === n && "
        "document.querySelectorAll('.queue-item.is-success').length === n",
        arg=expected_items,
        timeout=timeout * 1000,
    )


def run():
    admin = admin_api()
    with sync_playwright() as p:
        launch_kw = dict(headless=True, args=["--no-sandbox", "--disable-dev-shm-usage"])
        if CHROME and Path(CHROME).exists():
            launch_kw["executable_path"] = CHROME
        browser = p.chromium.launch(**launch_kw)
        try:
            # ---------- Desktop front ----------
            ctx = browser.new_context(viewport={"width": 1366, "height": 900})
            pg = ctx.new_page()
            errors = []
            pg.on("pageerror", lambda e: errors.append(str(e)))
            upload_responses = []

            def on_response(resp):
                if resp.url.endswith("/api/upload") and resp.request.method == "POST":
                    try:
                        upload_responses.append((resp.status, resp.json()))
                    except Exception:
                        upload_responses.append((resp.status, None))

            pg.on("response", on_response)
            pg.goto(BASE, wait_until="networkidle")
            pg.wait_for_timeout(500)

            logo_ok = pg.locator("img.brand-logo").count() == 1
            logo_loaded = logo_ok and pg.evaluate(
                "() => { const i=document.querySelector('img.brand-logo'); return !!i && i.complete && i.naturalWidth>0 }"
            )
            rec("frontend loads with YuPic logo", "YuPic" in pg.title() and logo_loaded, pg.title())

            initial_dark = pg.evaluate("document.documentElement.classList.contains('dark')")
            pg.get_by_role("button", name="切换主题").click()
            pg.wait_for_timeout(200)
            toggled_dark = pg.evaluate("document.documentElement.classList.contains('dark')")
            rec("theme toggles light/dark", initial_dark != toggled_dark, f"{initial_dark} -> {toggled_dark}")
            pg.get_by_role("button", name="切换主题").click()
            pg.wait_for_timeout(150)

            file_inputs = pg.locator("input[type=file]")
            rec("file input present", file_inputs.count() >= 1, f"count={file_inputs.count()}")

            # Throttle upload to observe real XHR progress events.
            cdp = ctx.new_cdp_session(pg)
            cdp.send("Network.enable")
            cdp.send("Network.emulateNetworkConditions", {
                "offline": False, "latency": 30,
                "downloadThroughput": -1, "uploadThroughput": 180 * 1024,
            })
            single = make_noise("/tmp/e2e-single.png", (900, 650))
            before_resp = len(upload_responses)
            file_inputs.first.set_input_files(single)
            samples = []
            deadline = time.time() + 30
            while time.time() < deadline:
                if pg.locator(".queue-item.is-success").count() >= 1:
                    break
                pct = pg.locator(".queue-item .q-pct")
                if pct.count() > 0:
                    samples.append(pct.first.inner_text().strip())
                time.sleep(0.04)
            progress_seen = any(
                re.fullmatch(r"(?:[1-9]|[1-9][0-9])%", s) for s in samples
            )
            rec("single upload shows intermediate progress", progress_seen,
                f"observed={sorted(set(samples))[:12]}")
            try:
                wait_upload_success(pg, 1, 35)
                upload_ok = True
            except Exception as e:
                upload_ok = False
                rec("single upload success wait", False, str(e)[:160])
            pg.wait_for_timeout(250)
            new_resps = upload_responses[before_resp:]
            single_json = new_resps[-1][1] if new_resps else None
            single_ok = bool(upload_ok and new_resps and new_resps[-1][0] == 200 and single_json and single_json.get("ok"))
            url_ok = bool(single_ok and requests.get(single_json["url"], timeout=10).status_code == 200)
            rec("single upload succeeds with readable result URL", single_ok and url_ok,
                (single_json or {}).get("url", "no response"))
            # Remove throttling before the remaining uploads.
            cdp.send("Network.emulateNetworkConditions", {
                "offline": False, "latency": 0,
                "downloadThroughput": -1, "uploadThroughput": -1,
            })

            # Batch upload of 3 files.
            clear_queue(pg)
            batch = [make_blank(f"/tmp/e2e-batch-{i}.png", (30 + i * 40, 100, 220)) for i in range(3)]
            before_resp = len(upload_responses)
            file_inputs.first.set_input_files(batch)
            try:
                wait_upload_success(pg, 3, 30)
                batch_wait_ok = True
            except Exception as e:
                batch_wait_ok = False
                rec("batch upload success wait", False, str(e)[:160])
            pg.wait_for_timeout(250)
            batch_resps = upload_responses[before_resp:]
            batch_ok = (
                batch_wait_ok and len(batch_resps) == 3
                and all(code == 200 and body and body.get("ok") for code, body in batch_resps)
            )
            ids = {body.get("id") for _, body in batch_resps if body}
            urls_ok = batch_ok and len(ids) == 3 and all(
                requests.get(body["url"], timeout=10).status_code == 200
                for _, body in batch_resps if body
            )
            rec("batch upload of 3 files all succeed", bool(batch_ok and urls_ok),
                f"responses={[c for c, _ in batch_resps]} ids={len(ids)}")

            # Cancel an in-flight upload: no server record; retry succeeds.
            clear_queue(pg)
            total_before = image_total(admin)
            cancel_file = make_noise("/tmp/e2e-cancel.png", (1000, 720))
            cdp.send("Network.emulateNetworkConditions", {
                "offline": False, "latency": 30,
                "downloadThroughput": -1, "uploadThroughput": 70 * 1024,
            })
            file_inputs.first.set_input_files(cancel_file)
            pg.wait_for_selector(".queue-item.is-uploading", timeout=15000)
            pg.get_by_role("button", name="取消上传").first.click()
            pg.wait_for_selector(".queue-item.is-canceled", timeout=10000)
            pg.wait_for_timeout(600)
            cancel_clean = image_total(admin) == total_before
            rec("cancel upload leaves no server record", cancel_clean,
                f"before={total_before} after={image_total(admin)}")
            cdp.send("Network.emulateNetworkConditions", {
                "offline": False, "latency": 0,
                "downloadThroughput": -1, "uploadThroughput": -1,
            })
            pg.get_by_role("button", name="重试上传").first.click()
            try:
                wait_upload_success(pg, 1, 35)
                retry_cancel_ok = image_total(admin) == total_before + 1
            except Exception as e:
                retry_cancel_ok = False
                rec("retry cancelled upload", False, str(e)[:160])
            rec("retry after cancel uploads successfully", retry_cancel_ok,
                f"total={image_total(admin)}")

            # Failure -> retry: abort exactly one /api/upload request at network level.
            clear_queue(pg)
            fail_state = {"fail": True}

            def fail_once(route):
                if fail_state["fail"]:
                    fail_state["fail"] = False
                    route.abort()
                else:
                    route.continue_()

            pg.route("**/api/upload", fail_once)
            pg.locator("input[type=file]").first.set_input_files(
                make_blank("/tmp/e2e-retry.png", (200, 120, 80)))
            pg.wait_for_selector(".queue-item.is-error", timeout=15000)
            err_text = pg.locator(".queue-item .q-error").first.inner_text()
            pg.get_by_role("button", name="重试上传").first.click()
            try:
                wait_upload_success(pg, 1, 30)
                retry_fail_ok = True
            except Exception as e:
                retry_fail_ok = False
                rec("retry failed upload", False, str(e)[:160])
            pg.unroute("**/api/upload", fail_once)
            rec("network failure shows error and retry succeeds",
                retry_fail_ok and "网络连接失败" in err_text, err_text)

            rec("no uncaught JS errors (front)", len(errors) == 0, "; ".join(errors[:3]))
            ctx.close()

            # ---------- Admin: login + settings persistence ----------
            ctx2 = browser.new_context(viewport={"width": 1366, "height": 900})
            pg2 = ctx2.new_page()
            aerr = []
            pg2.on("pageerror", lambda e: aerr.append(str(e)))
            pg2.goto(BASE + "/#/admin", wait_until="networkidle")
            pg2.wait_for_timeout(400)
            if pg2.locator("#login-user").count() == 0:
                rec("admin login form reachable", False, "no #login-user field")
            else:
                pg2.fill("#login-user", "admin")
                pg2.fill("#login-pass", PASSWORD)
                pg2.get_by_role("button", name="登录后台").click()
                pg2.wait_for_selector("#login-user", state="detached", timeout=15000)
                rec("admin login succeeds", True, pg2.title())
                body = pg2.inner_text("body")
                rec("admin image management visible",
                    ("图片" in body or "管理" in body or pg2.locator("table").count() > 0),
                    body[:120].replace("\n", " "))

                # Open upload settings tab and save a unique closed-message value.
                pg2.get_by_role("button", name="上传设置", exact=True).click()
                pg2.wait_for_selector("#closed-msg", timeout=10000)
                original = pg2.input_value("#closed-msg")
                new_msg = f"E2E 设置持久化验证 {int(time.time())}"
                pg2.fill("#closed-msg", new_msg)
                with pg2.expect_response(
                    lambda r: r.url.endswith("/api/settings/save") and r.request.method == "POST"
                ) as resp_info:
                    pg2.get_by_role("button", name="保存上传设置").click()
                saved = resp_info.value
                saved_json = saved.json()
                save_ok = saved.status == 200 and saved_json.get("uploadClosedMessage") == new_msg
                pg2.wait_for_timeout(250)
                toast = pg2.locator(".toast").inner_text() if pg2.locator(".toast").count() else ""
                # Reload and verify the value persisted via the real API.
                pg2.reload(wait_until="networkidle")
                if pg2.locator("#closed-msg").count() == 0:
                    pg2.get_by_role("button", name="上传设置", exact=True).click()
                pg2.wait_for_selector("#closed-msg", timeout=10000)
                persisted_ui = pg2.input_value("#closed-msg") == new_msg
                persisted_api = requests.get(BASE + "/api/site", timeout=10).json().get("uploadClosedMessage") == new_msg
                rec("admin upload settings save persists after reload",
                    bool(save_ok and persisted_ui and persisted_api),
                    f"http={saved.status} toast={toast!r} ui={persisted_ui} api={persisted_api}")
                # Restore the original message through the UI as well.
                pg2.fill("#closed-msg", original)
                with pg2.expect_response(
                    lambda r: r.url.endswith("/api/settings/save") and r.request.method == "POST"
                ) as resp_restore:
                    pg2.get_by_role("button", name="保存上传设置").click()
                assert resp_restore.value.status == 200
            rec("no uncaught JS errors (admin)", len(aerr) == 0, "; ".join(aerr[:3]))
            ctx2.close()

            # ---------- Mobile viewport ----------
            ctx3 = browser.new_context(
                viewport={"width": 390, "height": 844},
                device_scale_factor=2, is_mobile=True, has_touch=True,
            )
            pg3 = ctx3.new_page()
            pg3.goto(BASE, wait_until="networkidle")
            pg3.wait_for_timeout(500)
            overflow = pg3.evaluate(
                "document.documentElement.scrollWidth <= document.documentElement.clientWidth + 2")
            rec("mobile layout has no horizontal overflow", overflow,
                f"scrollW={pg3.evaluate('document.documentElement.scrollWidth')} clientW={pg3.evaluate('document.documentElement.clientWidth')}")
            rec("mobile shows upload UI", pg3.locator("input[type=file]").count() >= 1)
            ctx3.close()
        finally:
            browser.close()

    print("\n=== pending physical-device checks (not faked) ===")
    for item in [
        "Windows Chrome / Edge 真机渲染",
        "iPhone Safari 真机（含 PWA/文件选择）",
        "真实网络下的上传速度数值",
    ]:
        print("PENDING", item)

    passed = sum(1 for _, ok, _ in results if ok)
    failed = [n for n, ok, _ in results if not ok]
    print(f"\nSUMMARY {passed}/{len(results)} passed; failed={failed}")
    return 0 if not failed else 1


if __name__ == "__main__":
    sys.exit(run())
