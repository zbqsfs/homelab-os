#!/usr/bin/env python3
"""Build a private reproducible Linux/amd64 release. Never connects to a host."""
import argparse
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
PROFILE = ROOT / "deploy/observe"
NAME = "homelab-observe-linux-amd64"
WEB = re.compile(r"dist/(?:assets/)?[A-Za-z0-9_][A-Za-z0-9._-]*\.(?:css|js|png|svg|html|ico|woff2|json|webmanifest)$")


def sha(data):
    return hashlib.sha256(data).hexdigest()


def digest(files):
    return sha(json.dumps({k: sha(v) for k,v in files.items()},sort_keys=True,separators=(",",":")).encode())


def assets():
    result = {}
    directory = ROOT / "dist"
    if directory.is_symlink() or not (directory / "index.html").is_file():
        raise SystemExit("build and review the web assets first")
    for f in sorted(directory.rglob("*")):
        path = f.relative_to(ROOT).as_posix()
        if f.is_symlink():
            raise SystemExit("links forbidden in distribution")
        if f.is_dir() and path=="dist/assets":
            continue
        if (not WEB.fullmatch(path) or f.name in {"site.json","observe.json","auth.json","api-tokens.json"}
                or not f.is_file() or f.stat().st_nlink!=1 or not 0<f.stat().st_size<=128<<20):
            raise SystemExit("unexpected distribution input")
        result[path]=f.read_bytes()
    if len(result)>=1000 or sum(map(len,result.values()))>128<<20:
        raise SystemExit("distribution too large")
    return result


def pack(output, reviewed):
    bundle=assets()
    if digest(bundle)!=reviewed:
        raise SystemExit("unreviewed static assets")
    env=dict(os.environ,GOOS="linux",GOARCH="amd64",GOAMD64="v1",CGO_ENABLED="0",
             GOWORK="off",GOFLAGS="-mod=readonly",GOTOOLCHAIN="local")
    def build(cmd):
        with tempfile.TemporaryDirectory() as tmp:
            f=Path(tmp)/"program"
            subprocess.run(["go","build","-trimpath","-buildvcs=false","-ldflags=-s -w","-o",str(f),"./cmd/"+cmd],
                           cwd=ROOT/"agent",check=True,env=env)
            return f.read_bytes()
    bundle["homelab-observe"]=build("homelab-observe")
    if sum(map(len,bundle.values()))>128<<20:
        raise SystemExit("bundle too large")
    members={"bundle/"+k:v for k,v in bundle.items()}
    members.update({"hlctl":build("hlctl"), "homelab":(PROFILE/"homelab").read_bytes(),
                    "tools/observe-package-test.sh":(ROOT/"scripts/observe-package-test.sh").read_bytes(),
                    "LICENSE":(ROOT/"LICENSE").read_bytes(),
                    "examples/homelab-observe.init.example":(ROOT/"agent/internal/lifecycle/homelab-observe.init.example").read_bytes(),
                    "BUNDLE.sha256":(digest(bundle)+"\n").encode(),
                    "README.zh-CN.md":(ROOT/"docs/PACKAGE.zh-CN.md").read_bytes()})
    for f in ["observe.example.json","site.example.json","offline.example.json","nginx.conf.example","observe.schema.json"]:
        members["examples/"+f]=(PROFILE/f).read_bytes()
    members["SHA256SUMS"]="".join(sha(members[k])+"  "+k+"\n" for k in sorted(members)).encode()
    raw=io.BytesIO()
    with gzip.GzipFile(filename="",fileobj=raw,mode="wb",mtime=0,compresslevel=6) as gz, \
            tarfile.open(fileobj=gz,mode="w",format=tarfile.USTAR_FORMAT) as tar:
        for k,v in sorted(members.items()):
            item=tarfile.TarInfo(NAME+"/"+k)
            item.size=len(v)
            item.mode=0o700 if k in ("homelab","hlctl","bundle/homelab-observe") else 0o600
            tar.addfile(item,io.BytesIO(v))
    with output.open("xb") as f:
        f.write(raw.getvalue())
    print(f"archive {sha(raw.getvalue())}\nbundle {digest(bundle)}\nassets {reviewed}")


def main():
    os.umask(0o077)
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument("--assets-digest",action="store_true")
    p.add_argument("--reviewed-assets")
    p.add_argument("--output",type=Path)
    args=p.parse_args()
    if args.assets_digest:
        print(digest(assets()))
    elif not args.reviewed_assets or not args.output:
        p.error("require --reviewed-assets and --output")
    else:
        pack(args.output,args.reviewed_assets)


if __name__=="__main__":
    main()
