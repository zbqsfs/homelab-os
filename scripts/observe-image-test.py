"""Exercise built observer binaries against a new private, disconnected tree."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import subprocess
import tempfile

EXAMPLES = Path(__file__).resolve().parents[1] / "deploy" / "observe"


def fingerprint(root):
    records = {}
    for file in sorted(root.rglob("*")):
        fields = [file.lstat().st_mode]
        if file.is_symlink():
            fields.append(os.readlink(file))
        elif file.is_file():
            fields.append(hashlib.sha256(file.read_bytes()).hexdigest())
        records[str(file.relative_to(root))] = fields
    return records


def exercise(work, ctl, bundle):
    root = work / "image"
    private = work / "config"
    root.mkdir(mode=0o700)
    private.mkdir(mode=0o700)
    for d in ("etc/init.d", "etc/rc.d", "lib/upgrade/keep.d", "mnt/hl-data/apps"):
        (root / d).mkdir(parents=True)
    marker = root / ".hlctl-offline.json"
    shutil.copyfile(EXAMPLES / "offline.example.json", marker)
    for name in ("site", "observe"):
        shutil.copyfile(EXAMPLES / f"{name}.example.json", private / f"{name}.json")

    def invoke(op, *params, blocked=False):
        result = subprocess.run(
            [ctl, op, "-root", root, *params], check=False, capture_output=True, text=True
        )
        report = json.loads(result.stdout)
        if (result.returncode != 0) != blocked:
            raise RuntimeError(f"{op} {report} {result.stderr}")
        print(op, "blocked" if blocked else "ok", report.get("phase"), report.get("release", ""))
        return report

    def pin(directory):
        return subprocess.check_output([ctl, "digest", "-bundle", directory], text=True).strip()

    sha = pin(bundle)
    # Only execute a locally built and separately trusted binary. Both flags
    # exit before any listener, data source, system or service startup.
    observer = bundle / "homelab-observe"
    subprocess.run(
        [observer, "-init-auth", "-out", private / "auth.json"],
        input=secrets.token_urlsafe(32).encode(),
        check=True,
    )
    subprocess.run([observer, "-check", "-data", private], check=True)
    baseline = fingerprint(root)
    release = ["-bundle", bundle, "-sha256", sha]
    first = [*release, "-config", private]
    invoke("plan", *first)
    invoke("install", "-bundle", bundle, "-sha256", "0" * 64, "-config", private, blocked=True)
    if fingerprint(root) != baseline:
        raise RuntimeError("preflight modified the target")
    invoke("install", *first)
    invoke("verify")
    subprocess.run(["sh", "-n", root / "etc/init.d/homelab-observe"], check=True)
    new = work / "next"
    shutil.copytree(bundle, new)
    with (new / "dist/index.html").open("ab") as f:
        f.write(b"\n<!-- offline upgrade test -->\n")
    newer = ["-bundle", new, "-sha256", pin(new)]
    invoke("upgrade", *newer)
    invoke("verify")
    if invoke("rollback")["release"] != sha:
        raise RuntimeError("prior revision not restored")
    invoke("disable")
    invoke("uninstall", "-keep-data")
    invoke("install", *release)
    revision = invoke("uninstall", "-keep-data")["revision"]
    invoke("plan", "-action", "purge")
    invoke("purge", blocked=True)
    invoke("purge", "-confirm-purge", revision)
    invoke("purge", "-confirm-purge", revision)
    report = invoke("audit")
    kept = "mnt/hl-data/.homelab-lifecycle"
    remaining = {k: v for k, v in fingerprint(root).items()
                 if k != kept and not k.startswith(kept + "/")}
    if report["phase"] != "clean" or remaining != baseline:
        raise RuntimeError("unexpected image residue")

    # A separate image exercises the manual-only driver, including the
    # digest review boundary. It must leave every system directory unchanged.
    image = work / "trial"
    image.mkdir()
    for d in ("etc/init.d", "etc/rc.d", "lib/upgrade/keep.d", "mnt/hl-data/apps"):
        (image / d).mkdir(parents=True)
    shutil.copyfile(marker, image / marker.name)
    root = image
    original = fingerprint(root)
    plan = invoke("trial-plan", "-action", "install", *first)
    invoke("trial-install", *first, "-confirm-plan", "0" * 64, blocked=True)
    if fingerprint(root) != original:
        raise RuntimeError("manual plan or rejected change modified the image")
    invoke("trial-install", *first, "-confirm-plan", plan["planDigest"])
    invoke("trial-verify")
    plan = invoke("trial-plan", "-action", "disable")
    invoke("trial-disable", "-confirm-plan", plan["planDigest"])
    plan = invoke("trial-plan", "-action", "uninstall")
    invoke("trial-uninstall", "-keep-data", "-confirm-plan", plan["planDigest"])
    report = invoke("trial-verify")
    final = {k: v for k, v in fingerprint(root).items()
             if not k.startswith(("mnt/hl-data/apps/hl-home", kept))}
    if final != original or report["phase"] != "retained":
        raise RuntimeError("manual image changed system files or lost data")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("hlctl", type=Path)
    parser.add_argument("bundle", type=Path)
    args = parser.parse_args()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix="observer-image-") as d:
        exercise(Path(d).resolve(), args.hlctl.resolve(), args.bundle.resolve())


if __name__ == "__main__":
    main()
