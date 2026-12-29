"""Exercise a confirmed LAN probe against a loopback-only Go and nginx fixture."""

import argparse
import os
import runpy
import shutil
import tempfile
from contextlib import ExitStack
from pathlib import Path

from playwright.sync_api import sync_playwright

ROOT = Path(__file__).resolve().parents[1]
# Share the existing TLS fixture and process cleanup without invoking its main.
fixture = runpy.run_path(str(ROOT / "scripts/observe-browser-test.py"))
ready = fixture["ready"]
run = fixture["run"]
launch = fixture["launch"]
wait_for = fixture["wait_for"]
ORIGIN = "https://localhost:18443"
PROBE = ORIGIN + "/api/v1/household/probe"
SIZE = 1 << 20


def proxy(work):
    cmd = fixture["proxy"](work)
    path = work / "nginx.conf"
    config = path.read_text().replace("17443", "18443").replace("17418", "18418")
    # Copy the authenticated location, then adjust the exact upload path
    # only. All other requests keep the 64 KiB cap from the shipped example.
    start = config.index("    location / {")
    end = config.index("\n    }", start) + len("\n    }")
    original = config[start:end]
    upload = (original.replace("location / {", "location = /api/v1/household/probe/upload {")
              .replace("proxy_read_timeout 75s;", "proxy_read_timeout 25s;")
              .replace("client_max_body_size 64k;", """proxy_request_buffering off;
        proxy_send_timeout 10s;
        client_body_timeout 8s;
        client_max_body_size 1m;"""))
    if ("listen 127.0.0.1:18443 ssl;" not in config or config.count("listen ") != 1
            or "proxy_pass http://127.0.0.1:18418;" not in upload
            or "include header.conf;" not in upload or "proxy_request_buffering off;" not in upload):
        raise RuntimeError("unexpected test proxy configuration")
    path.write_text(config[:start] + upload + "\n" + config[start:])
    return cmd


def verify(browser, output):
    context = browser.new_context(viewport={"width": 320, "height": 740}, locale="zh-CN",
                                  color_scheme="dark", reduced_motion="reduce", service_workers="block",
                                  ignore_https_errors=True, timezone_id="Asia/Shanghai")
    page = context.new_page()
    page.set_default_timeout(15000)
    errors, requests = [], []

    def intercept(route):
        if route.request.url.startswith(ORIGIN + "/"):
            route.continue_()
        else:
            errors.append("unexpected non-fixture request")
            route.abort()

    def record(response):
        if response.url.startswith(PROBE):
            action = response.url[len(PROBE):]
            requests.append((response.request.method, action, response.status))
            print(*requests[-1], flush=True)
        elif response.status >= 400:
            errors.append(f"HTTP {response.status}")

    context.route("**/*", intercept)
    page.on("pageerror", lambda e: errors.append(str(e)))
    page.on("response", record)
    page.goto(ORIGIN + "/#speed")
    password = page.locator("input[type=password]")
    password.fill("SyntheticOnly!89")
    with page.expect_response(PROBE) as options:
        password.press("Enter")
    assert options.value.json()["targets"] == [{"id": "lan", "kind": "lan", "server": "localhost:18443"}]
    start = page.locator(".hh-speed button")
    confirm = page.locator("[role=dialog]").get_by_role("button", name="确认", exact=True)
    start.click()
    confirm.wait_for()
    assert requests == [("GET", "", 200)], "probe must wait for explicit confirmation"

    with page.expect_response(PROBE + "/status") as pending:
        confirm.click()
    result = pending.value.json()
    assert result["verified"] and result["state"] == "done"
    assert result["upload"] == result["download"] == SIZE
    assert requests[1:] == [("POST", "/start", 200), ("POST", "/upload", 200),
                            ("GET", "/download", 200), ("GET", "/status", 200)]
    page.locator(".hh-speed").get_by_text("已完成", exact=True).wait_for()
    assert page.locator(".hh-speed .hh-pair span").count() == 2
    assert page.locator(".hh-speed").inner_text().count("Mbps") == 2
    page.screenshot(path=output / "probe-lan.png", full_page=True, animations="disabled")
    print("PASS confirmation and LAN transfer, bytes per direction", SIZE, flush=True)

    start.click()
    with page.expect_response(PROBE + "/start") as cooldown:
        confirm.click()
    assert cooldown.value.status == 429
    page.get_by_text("任务占用或冷却中", exact=True).wait_for()
    for width in (320, 390, 768, 1440):
        page.set_viewport_size({"width": width, "height": 875})
        page.wait_for_function("() => innerWidth < 768 ? !!document.querySelector('.hh-head') : !!document.querySelector('.hh-top')")
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), width
    assert len(requests) == 6 and not errors, (requests, errors)
    context.close()
    print("PASS cooldown, no external requests, viewport widths 320/390/768/1440", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="directory for probe-lan.png")
    args = parser.parse_args()
    if not (ROOT / "dist/index.html").is_file():
        raise SystemExit("run pnpm build first")
    if ready(18418) or ready(18443):
        raise SystemExit("loopback test ports 18418 and 18443 must be free")
    os.umask(0o077)
    args.output.mkdir(mode=0o700, parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as tmp, ExitStack() as stack:
        work = Path(tmp).resolve()
        shutil.copytree(ROOT / "dist", work / "dist")
        nginx = proxy(work)
        env = {**os.environ, "HL_TEST_PROBE_BROWSER": str(work), "TMPDIR": str(work), "GOPROXY": "off"}
        run("go", "test", "-c", "-o", work / "probe.test", "./internal/observe", cwd=ROOT / "agent", env=env)
        agent = launch(stack, work / "probe.test", "-test.run=^TestProbeBrowserFixture$",
                       cwd=ROOT / "agent/internal/observe", env=env)
        wait_for(lambda: (work / "header.conf").exists() and ready(18418), agent)
        run(*nginx, "-t")
        edge = launch(stack, *nginx, "-g", "daemon off;")
        wait_for(lambda: ready(18443), edge)
        with sync_playwright() as pw:
            browser = pw.chromium.launch(executable_path=shutil.which("chromium"), headless=True,
                                         args=["--disable-dev-shm-usage", "--disable-background-networking"])
            verify(browser, args.output)
            browser.close()


if __name__ == "__main__":
    main()
