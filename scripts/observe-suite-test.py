#!/usr/bin/env python3
"""No network, credentials, host access, or external release needed."""
import copy
import importlib.util
import json
import os
from pathlib import Path
import sys
import tarfile
import tempfile
import unittest

sys.dont_write_bytecode = True
module = importlib.util.spec_from_file_location("portable", Path(__file__).with_name("observe-suite.py"))
s = importlib.util.module_from_spec(module)
module.loader.exec_module(s)


class Packaging(unittest.TestCase):
    def setUp(self):
        d = tempfile.TemporaryDirectory()
        self.addCleanup(d.cleanup)
        self.root = Path(d.name).resolve()
        self.path = self.root / "upgrade.json"
        self.files = {n: n.encode() for n in s.EXE}
        self.files.update({
            "gateway/bundle/dist/index.html": b"synthetic",
            "inputs/endpoint.example.json": b"{}",
            "reader/endpoint.example.json": b"{}",
            "gateway/examples/homelab-observe.init.example": (
                s.AGENT / "internal/lifecycle/homelab-observe.init.example").read_bytes(),
        })
        assets = {n.removeprefix("gateway/bundle/"): s.sha(b) for n, b in self.files.items()
                  if n.startswith("gateway/bundle/")}
        self.item = {
            "Kit": s.sha(b"kit"), "Archive": s.sha(b"archive"),
            "Files": {n: dict(Hash=s.sha(b), Mode=0o700 if n in s.EXE else 0o600)
                      for n, b in self.files.items()},
            "New": {"Assets": assets, "ID": s.sha(s.canonical(assets)),
                    "Template": self.files["gateway/examples/homelab-observe.init.example"].decode()},
        }

    def test_exact_predecessor(self):
        raw = s.canonical(self.item)
        self.path.write_bytes(raw)
        self.assertEqual(s.previous(self.path, s.sha(raw)), self.item)
        with self.assertRaises(ValueError):
            s.previous(self.path, s.sha(b"foreign"))
        self.path.write_bytes(raw + b" ")
        with self.assertRaises(ValueError):
            s.previous(self.path, s.sha(self.path.read_bytes()))

    def test_relative_predecessor_and_link_refusal(self):
        raw = s.canonical(self.item)
        self.path.write_bytes(raw)
        build = self.root / "checkout"
        build.mkdir()
        (build / "alias").symlink_to(build, target_is_directory=True)
        (build / "file").symlink_to(self.path)
        cwd = Path.cwd()
        self.addCleanup(os.chdir, cwd)
        os.chdir(build)
        self.assertEqual(s.previous(Path("../upgrade.json"), s.sha(raw)), self.item)
        for path in ("file", "alias/../upgrade.json", "../checkout/alias/../upgrade.json"):
            with self.subTest(path=path), self.assertRaises(ValueError):
                s.previous(Path(path), s.sha(raw))
        Path("copy").hardlink_to(self.path)
        with self.assertRaises(ValueError):
            s.previous(Path("../upgrade.json"), s.sha(raw))

    def test_unknown_file_template_and_mode(self):
        for edit in ("foreign", "template", "mode", "asset", "device", "path"):
            p = copy.deepcopy(self.item)
            if edit == "foreign":
                p["Files"]["reader/ticket"] = p["Files"]["reader/endpoint.example.json"]
            if edit == "template":
                p["New"]["Template"] += "# changed"
            if edit == "mode":
                p["Files"]["gateway/hlctl"]["Mode"] = 0o777
            if edit == "asset":
                del p["Files"]["gateway/bundle/dist/index.html"]
            if edit == "device":
                p["Machine"] = "not a release property"
            if edit == "path":
                p["Files"]["gateway/../unexpected"] = p["Files"]["inputs/endpoint.example.json"]
            raw = s.canonical(p)
            self.path.write_bytes(raw)
            with self.subTest(edit=edit), self.assertRaises(ValueError):
                s.previous(self.path, s.sha(raw))

    def test_pins_follow_reader_content(self):
        before = s.startup(self.files)
        for path in s.READERS.values():
            self.assertIn(s.sha(self.files[path]).encode(), before)
            after = s.startup(self.files | {path: b"updated"})
            self.assertNotEqual(before, after)
            self.assertNotIn(s.sha(self.files[path]).encode(), after)

    def test_private_reproducible_and_exclusive(self):
        a, b = self.root / "a", self.root / "b"
        files = {"suite/tool": (b"tool", 0o700), "suite/data": (b"data", 0o600)}
        s.write_archive(a, files)
        s.write_archive(b, dict(reversed(list(files.items()))))
        self.assertEqual(a.read_bytes(), b.read_bytes())
        with self.assertRaises(FileExistsError):
            s.write_archive(a, files)
        with tarfile.open(a) as t:
            self.assertEqual([(m.name, m.mode) for m in t],
                             [("suite", 0o700), ("suite/data", 0o600), ("suite/tool", 0o700)])

    def test_only_disabled_examples(self):
        samples = {name: json.loads((s.AGENT / "cmd" / name / "endpoint.example.json").read_bytes())
                   for name in ("hl-inputs", "hl-ha-read")}
        self.assertEqual(samples["hl-inputs"], dict(version=1, interval=30, home="off", pve="off", nas="off"))
        self.assertEqual(samples["hl-ha-read"], dict(version=1, interval=30, enabled=False))
        self.assertIn("REPLACE-WITH-VERIFIED-ID", (s.PROFILE / "suite.example.json").read_text())


if __name__ == "__main__":
    unittest.main()
