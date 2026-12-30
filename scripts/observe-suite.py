#!/usr/bin/env python3
"""Build the portable observer suite. Only code, static assets and disabled examples enter the release."""
import argparse
import gzip
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
AGENT = ROOT / "agent"
PROFILE = ROOT / "deploy" / "observe"
READERS = {
    "INPUTS": "inputs/hl-inputs",
    "HA": "reader/hl-ha-read",
    "MIHOMO": "controller/hl-mihomo-read",
}
EXE = {*READERS.values(), "gateway/hlctl", "gateway/homelab",
       "gateway/bundle/homelab-observe", "startup/homelab-collect"}
HEX = re.compile("[0-9a-f]{64}")
PATH = re.compile(r"[a-zA-Z0-9_][a-zA-Z0-9_./-]*")
sys.dont_write_bytecode = True
module = importlib.util.spec_from_file_location("observe_package", ROOT / "scripts/observe-package.py")
gateway = importlib.util.module_from_spec(module)
module.loader.exec_module(gateway)


def check(ok, why):
    if not ok:
        raise ValueError(why)


def sha(raw):
    return hashlib.sha256(raw).hexdigest()


def canonical(obj):
    return json.dumps(obj, sort_keys=True, separators=(",", ":")).encode("ascii")


def valid_path(p):
    return isinstance(p, str) and PATH.fullmatch(p) and all(n not in ("", ".", "..") for n in p.split("/"))


def plain(path, limit=2 << 20):
    # Check the original components before resolving '..', which could hide a symlink.
    path = Path.cwd() / path
    check(not any(p.is_symlink() for p in (path, *path.parents)), "input path contains a symlink")
    check(path.is_file() and path.stat().st_nlink == 1 and 0 < path.stat().st_size <= limit,
          "expected a bounded regular input")
    return path.read_bytes()


def previous(path, approved):
    # Never take an installer, actual configuration, or a device identity from the prior host.
    raw = plain(path)
    check(sha(raw) == approved, "previous manifest not approved")
    p = json.loads(raw)
    check(canonical(p) == raw and set(p) == {"Kit", "Archive", "Files", "New"}, "previous manifest format")
    check(HEX.fullmatch(p["Kit"]) and HEX.fullmatch(p["Archive"]), "previous kit digest")
    new, files = p["New"], p["Files"]
    check(set(new) == {"ID", "Assets", "Template"} and sha(canonical(new["Assets"])) == new["ID"],
          "previous bundle mismatch")
    check(new["Template"] == plain(AGENT / "internal/lifecycle/homelab-observe.init.example").decode(),
          "a changed registration template requires separate migration")
    expected = set(EXE) | {"reader/endpoint.example.json", "inputs/endpoint.example.json",
                            "gateway/examples/homelab-observe.init.example"}
    check(expected <= set(files) and 1 < len(files) < 1200, "incomplete previous inventory")
    for name, record in files.items():
        check(valid_path(name) and (name.startswith("gateway/") or name in expected)
              and set(record) == {"Hash", "Mode"} and HEX.fullmatch(record["Hash"])
              and record["Mode"] == (0o700 if name in EXE else 0o600), "invalid previous member")
    check(files["gateway/examples/homelab-observe.init.example"]["Hash"] == sha(new["Template"].encode()),
          "previous template mismatch")
    check({"homelab-observe", "dist/index.html"} <= set(new["Assets"])
          and {n.removeprefix("gateway/bundle/"): v["Hash"] for n, v in files.items()
               if n.startswith("gateway/bundle/")} == new["Assets"], "previous asset mismatch")
    return p


def compile_go(tmp, command, spec=None):
    out = tmp / command
    env = dict(os.environ, GOOS="linux", GOARCH="amd64", GOAMD64="v1", GOWORK="off",
               GOTOOLCHAIN="local", CGO_ENABLED="0", GOFLAGS="-mod=readonly")
    flags = []
    if spec is not None:
        source = tmp / "pinned.go"
        source.write_text("package main\nconst pinned = " + json.dumps(canonical(spec).decode()) + "\n")
        overlay = tmp / "overlay.json"
        overlay.write_bytes(canonical({"Replace": {str(AGENT / "cmd/hl-suite/pinned.go"): str(source)}}))
        flags = ["-overlay", str(overlay)]
    subprocess.run(["go", "build", *flags, "-trimpath", "-buildvcs=false", "-ldflags=-s -w",
                    "-o", str(out), "./cmd/" + command], cwd=AGENT, env=env, check=True)
    data = plain(out, 128 << 20)
    check(data[:6] == b"\x7fELF\x02\x01" and data[18:20] == b">\0", "expected Linux amd64")
    return data


def startup(files):
    src = plain(PROFILE / "homelab-collect.init.example")
    for key, path in READERS.items():
        marker = ("@" + key + "_SHA256@").encode()
        check(src.count(marker) == 1, "missing reader marker")
        src = src.replace(marker, sha(files[path]).encode())
    check(b"_SHA256@" not in src, "unresolved executable digest")
    subprocess.run(["/bin/sh", "-n"], input=src, check=True)
    return src


def assemble(tmp, reviewed, prior):
    core = tmp / "core.tar.gz"
    gateway.pack(core, reviewed)
    files = {}
    with tarfile.open(core, "r:gz") as package:
        for item in package:
            base, name = item.name.split("/", 1)
            key = "gateway/" + name
            check(base == gateway.NAME and item.isfile() and valid_path(name) and key not in files
                  and item.mode == (0o700 if key in EXE else 0o600), "core layout")
            files[key] = package.extractfile(item).read()
    assets = {name.removeprefix("gateway/bundle/"): sha(data) for name, data in files.items()
              if name.startswith("gateway/bundle/")}
    release = {"ID": sha(canonical(assets)), "Assets": assets,
               "Template": files["gateway/examples/homelab-observe.init.example"].decode()}
    check(files["gateway/BUNDLE.sha256"] == (release["ID"] + "\n").encode(), "bundle ID")
    for name in READERS.values():
        cmd = Path(name).name
        files[name] = compile_go(tmp, cmd)
        if cmd == "hl-mihomo-read":
            continue
        example = plain(AGENT / "cmd" / cmd / "endpoint.example.json")
        value = json.loads(example)
        if cmd == "hl-inputs":
            check(value == dict(version=1, interval=30, home="off", pve="off", nas="off"), "inputs default")
        else:
            check(value == dict(version=1, enabled=False, interval=30), "HA default")
        files[str(Path(name).parent / "endpoint.example.json")] = example
    files["startup/homelab-collect"] = startup(files)
    inventory = {n: {"Hash": sha(b), "Mode": 0o700 if n in EXE else 0o600} for n, b in files.items()}
    spec = {"Archive": sha(core.read_bytes()), "New": release, "Files": inventory}
    if prior is not None:
        spec["Previous"] = prior
    kit = sha(canonical(spec))
    # Export one generation only. Ownership of previous generations is not inherited.
    upgrade = canonical({k: spec[k] for k in ("Archive", "New", "Files")} | {"Kit": kit})
    result = {"suite/" + n: (v, inventory[n]["Mode"]) for n, v in files.items()}
    result["suite/hl-suite"] = (compile_go(tmp, "hl-suite", spec), 0o700)
    result["hl-site"] = (compile_go(tmp, "hl-site"), 0o700)
    result["upgrade.json"] = (upgrade, 0o600)
    result["suite.example.json"] = (plain(PROFILE / "suite.example.json"), 0o600)
    for name in ("SUITE", "INPUTS", "HA-READER"):
        result["docs/" + name + ".zh-CN.md"] = (plain(ROOT / "docs" / (name + ".zh-CN.md")), 0o600)
    result["SHA256SUMS"] = ("".join(sha(data) + "  " + name + "\n"
                                  for name, (data, _) in sorted(result.items())).encode(), 0o600)
    print("kit", kit)
    print("upgrade.json", sha(upgrade))
    return result


def write_archive(output, files):
    # Explicit directory entries matter on BusyBox tar. Never follow links or overwrite an older kit.
    dirs = {str(p) for name in files for p in Path(name).parents if str(p) != "."}
    with output.open("xb") as dest, gzip.GzipFile(filename="", fileobj=dest, mode="wb", mtime=0) as gz, \
            tarfile.open(fileobj=gz, mode="w", format=tarfile.USTAR_FORMAT) as tar:
        for name in sorted(dirs | set(files)):
            check(valid_path(name), "unsafe release path")
            item = tarfile.TarInfo(name)
            if name in dirs:
                item.type = tarfile.DIRTYPE
                item.mode = 0o700
                tar.addfile(item)
            else:
                data, item.mode = files[name]
                item.size = len(data)
                tar.addfile(item, io.BytesIO(data))
    print("suite archive", sha(output.read_bytes()))


def main():
    os.umask(0o077)
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--reviewed-assets", required=True)
    cli.add_argument("--output", required=True, type=Path)
    cli.add_argument("--previous", type=Path, help="upgrade.json from the installed release")
    cli.add_argument("--previous-sha256", help="independently recorded digest of that manifest")
    args = cli.parse_args()
    if bool(args.previous) != bool(args.previous_sha256):
        cli.error("supply both --previous and --previous-sha256")
    if args.output.exists() or args.output.is_symlink() or args.output.resolve().is_relative_to(ROOT):
        cli.error("choose a new archive path outside the checkout")
    prior = previous(args.previous, args.previous_sha256) if args.previous else None
    with tempfile.TemporaryDirectory() as directory:
        files = assemble(Path(directory).resolve(), args.reviewed_assets, prior)
        write_archive(args.output, files)


if __name__ == "__main__":
    try:
        main()
    except (ValueError, TypeError, AttributeError, KeyError, OSError) as error:
        raise SystemExit("suite build rejected: " + (str(error) if type(error) is ValueError else type(error).__name__)) from None
