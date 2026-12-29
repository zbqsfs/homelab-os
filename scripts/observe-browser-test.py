"""Isolated post-build HTTPS, login and viewport checks. No device access."""

import argparse
import http.client
import json
import os
import shutil
import socket
import ssl
import subprocess
import tempfile
import time
from contextlib import ExitStack
from pathlib import Path

from playwright.sync_api import sync_playwright

ROOT = Path(__file__).resolve().parents[1]
PAGES = {
    "network": "overview devices topology wifi",
    "mihomo": "proxy groups flows speed",
    "apps": "services containers storage",
    "infra": "hosts rooms ble timeline",
    "settings": "sources access privacy",
}
VIEWPORTS = [
    "320-740-zh-dark", "390-844-zh-light", "402-874-zh-light",
    "768-1024-en-dark", "1024-768-zh-dark", "1194-834-zh-light",
    "1440-900-zh-light", "1440-900-en-dark",
]


def run(*args, **kw):
    subprocess.run(args, check=True, **kw)


def proxy(work):
    # Reuse the production example. Only the test machine's loopback address
    # is allowed. Test certificates and proxy secret are temporary.
    site = (ROOT / "deploy/observe/nginx.conf.example").read_text()
    site = (site.replace("192.0.2.1:443", "127.0.0.1:17443")
            .replace("192.0.2.101;", "127.0.0.1;")
            .replace("console.home.example", "localhost")
            .replace("Host localhost;", "Host localhost:17443;")
            .replace("/etc/nginx/private/console.example.chain.pem", "test.crt")
            .replace("/etc/nginx/private/console.example.key", "test.key")
            .replace("/etc/nginx/private/homelab-observe-header.conf", "header.conf")
            .replace("127.0.0.1:4180", "127.0.0.1:17418"))
    assert "listen 127.0.0.1:17443 ssl;" in site and site.count("listen ") == 1
    (work / "nginx.conf").write_text("""worker_processes 1;
error_log logs/error.log error;
pid logs/nginx.pid;
events { worker_connections 128; }
http {
 access_log off;
 client_body_temp_path body;
 proxy_temp_path proxy;
 fastcgi_temp_path fast;
 scgi_temp_path scgi;
 uwsgi_temp_path uwsgi;
""" + site + "\n}\n")
    (work / "logs").mkdir()
    run("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
        "-keyout", "test.key", "-out", "test.crt", "-days", "1",
        "-subj", "/CN=localhost", "-addext", "subjectAltName=DNS:localhost",
        cwd=work, stderr=subprocess.DEVNULL)
    return ["nginx", "-p", str(work) + "/", "-c", "nginx.conf"]


def wait_for(condition, process):
    for _ in range(200):
        if process.poll() is not None:
            raise RuntimeError("fixture process stopped")
        if condition():
            return
        time.sleep(0.05)
    raise TimeoutError("fixture readiness timeout")


def launch(stack, *cmd, **kw):
    process = stack.enter_context(subprocess.Popen(cmd, **kw))
    stack.callback(process.terminate)
    return process


def ready(port):
    # nginx -t may leave a pid file before workers accept connections.
    with socket.socket() as conn:
        conn.settimeout(.2)
        return conn.connect_ex(("127.0.0.1",port)) == 0


def check_hop(work):
    conn = http.client.HTTPConnection("127.0.0.1", 17418, timeout=3)
    conn.request("GET", "/", headers={"X-Forwarded-Proto": "https", "X-HL-Proxy": "00"})
    assert conn.getresponse().status == 403
    conn.close()
    tls = ssl.create_default_context(cafile=str(work / "test.crt"))
    for headers, code in [({"Host": "other.example"}, 421),
                          ({"X-HL-Proxy": "bad", "X-Forwarded-For": "198.51.100.8"}, 200)]:
        conn = http.client.HTTPSConnection("localhost", 17443, context=tls, timeout=5)
        conn.request("GET", "/api/v1/auth/status", headers=headers)
        r = conn.getresponse()
        assert r.status == code, (r.status, code)
        if code == 200:
            assert not json.loads(r.read())["authenticated"]
        conn.close()
    print("PASS TLS, SNI, Host, header replacement, unauthenticated and direct access", flush=True)


def sweep(browser, output, spec):
    width, height, lang, theme = spec.split("-")
    context = browser.new_context(viewport={"width": int(width), "height": int(height)},
                                  ignore_https_errors=True, locale=lang, color_scheme=theme,
                                  reduced_motion="reduce", timezone_id="Asia/Shanghai")
    page = context.new_page()
    page.set_default_timeout(15000)
    faults = []
    page.on("pageerror", lambda err: faults.append(str(err)))
    page.on("response", lambda r: faults.append((r.status, r.url)) if r.status >= 400 else None)
    page.goto("https://localhost:17443/")
    password = page.locator("input[type=password]")
    password.fill("SyntheticOnly!89")
    password.press("Enter")
    page.wait_for_selector(".hh-content")
    for section, tabs in PAGES.items():
        page.locator(f'[data-section="{section}"]').click()
        for idx, name in enumerate(tabs.split()):
            compact = page.locator(".hh-head").count() > 0
            if compact:
                page.locator(".hh-head [role=tab]").nth(idx).click()
            else:
                page.locator(f'[data-page="{name}"]').click()
            page.wait_for_url("**/#" + name)
            page.wait_for_timeout(120)
            assert page.locator(".hh-content").count()
            page.screenshot(path=output / f"{spec}-{name}.png", animations="disabled")
            check = page.evaluate("""() => ({
              width: document.body.scrollWidth, viewport: innerWidth,
              cut: [...document.querySelectorAll('.hh-content *,header *')]
                .filter(el => el.clientWidth > 0 && el.scrollWidth > el.clientWidth + 2 &&
                  !el.closest('svg,.hh-canvas') && !el.matches('input') &&
                  getComputedStyle(el).textOverflow !== 'ellipsis')
                .map(el => [el.tagName,el.className,el.clientWidth,el.scrollWidth])
            })""")
            print(spec, name, check, flush=True)
            assert check["width"] <= int(width)
            if name == "devices":
                page.locator("button.hh-device").filter(has_text="Tablet").first.click()
                page.wait_for_selector("[role=dialog]")
                with page.expect_response("**/household/preview") as pending:
                    page.locator(".hh-detail [role=tab]").nth(3).click()
                assert pending.value.json()["allowed"] is False
                page.screenshot(path=output / f"{spec}-detail.png")
                page.keyboard.press("Escape")
            if name == "overview":
                if compact:
                    page.locator(".hh-chart").first.locator("[role=tab]").last.click()
                page.locator(".hh-bars button").last.click()
            if name == "topology":
                page.locator(".hh-content button").first.click()
                page.keyboard.press("Escape")
            if name == "privacy":
                with page.expect_download() as info:
                    page.locator("a[download]").click()
                summary = json.loads(info.value.path().read_text())
                assert set(summary) == {"hours", "services", "devices", "sources"}
    context.close()
    assert not faults, faults


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("viewport", nargs="*")
    args = parser.parse_args()
    args.output.mkdir(mode=0o700, parents=True, exist_ok=True)
    if not (ROOT / "dist/index.html").exists():
        raise SystemExit("run pnpm build first")
    os.umask(0o077)
    with tempfile.TemporaryDirectory() as tmp, ExitStack() as stack:
        work = Path(tmp).resolve()
        nginx = proxy(work)
        run("go", "test", "-c", "-o", work / "observe.test", "./internal/observe", cwd=ROOT / "agent")
        agent = launch(stack, work / "observe.test", "-test.run=^TestBrowserFixture$",
                       env={**os.environ, "HL_TEST_BROWSER": str(work), "TMPDIR": str(work)},
                       cwd=ROOT / "agent/internal/observe")
        wait_for((work / "header.conf").exists, agent)
        run(*nginx, "-t")
        edge = launch(stack, *nginx, "-g", "daemon off;")
        wait_for(lambda: ready(17418), agent)
        wait_for(lambda: ready(17443), edge)
        check_hop(work)
        with sync_playwright() as pw:
            browser = pw.chromium.launch(executable_path=shutil.which("chromium"), headless=True,
                                         args=["--disable-dev-shm-usage"])
            for spec in args.viewport or VIEWPORTS:
                sweep(browser, args.output, spec)
            browser.close()


if __name__ == "__main__":
    main()
