"""Run from this directory with python3 -B test_policy.py. No HA instance or sockets."""
import base64
import hashlib
import importlib
import ipaddress
import json
import os
from datetime import datetime, timezone
from pathlib import Path
import secrets
import sys
import tempfile
import types
import unittest

HERE = Path(__file__).resolve().parent
PACKAGE = HERE / "custom_components" / "homelab_observe"
# Keep these unit tests independent of the HA runtime and any installed components.
scope = types.ModuleType("test_homelab_policy")
scope.__path__ = [str(PACKAGE)]
sys.modules[scope.__name__] = scope
policy = importlib.import_module(scope.__name__ + ".policy")
listener = importlib.import_module(scope.__name__ + ".listener")
Record = types.SimpleNamespace


class Headers(dict):
    def getall(self, key):
        return [self[key]]


class Check(unittest.TestCase):
    def setUp(self):
        self.now = 1800000000
        self.secret = "hlor1_" + base64.urlsafe_b64encode(secrets.token_bytes(32)).decode().rstrip("=")
        doc = json.loads((HERE / "sample.json").read_bytes())
        net = ipaddress.IPv4Network(((10 << 24) + (secrets.randbits(16) << 8), 24))
        doc.update(enabled=True, host="sensor.example.invalid", port=9443,
                   expires=self.now + 300, ticketSHA256=hashlib.sha256(self.secret.encode()).hexdigest(),
                   bind=str(net[8]), client=str(net[9]))
        self.p = policy.parse(json.dumps(doc), self.now)
        self.states, self.entries = {}, {}
        self.device = Record(id="demo_device", disabled_by=None, area_id="demo_space")
        self.area = Record(id="demo_space")
        self.readers = [Record(async_get_area=lambda k: self.area),
                        Record(async_get=self.entries.get),
                        Record(async_get=lambda k: self.device), self.states]
        stamp = datetime.fromtimestamp(self.now - 1, timezone.utc)
        for key, data in {"presence": ("off", None), "lux": ("0", "lx"), "battery": ("0", "%")}.items():
            tag = key == "battery"
            item = doc["bluetooth" if tag else "rooms"][0][key]
            name = item["entity_id"]
            self.entries[name] = Record(id=item["registry_id"], entity_id=name, platform=item["platform"],
                                        hidden_by=None, disabled_by=None, area_id=self.area.id,
                                        device_id=self.device.id if tag else None)
            self.states[name] = Record(entity_id=name, state=data[0], last_reported=stamp,
                                       last_updated=stamp, attributes={"device_class": policy.FIELDS[key],
                                       "unit_of_measurement": data[1], "unrelated": "not-released"})

    def test_default_and_expiration(self):
        self.assertIsNone(policy.parse((HERE / "policy.example.json").read_bytes(), self.now))
        with tempfile.TemporaryDirectory(dir=HERE) as tmp:
            self.assertIsNone(listener.prepare(Path(tmp)))
            f = Path(tmp) / "policy.json"
            f.write_text('{"enabled":false}')
            os.chmod(f, 0o600)
            self.assertIsNone(listener.prepare(Path(tmp)))
        for text in ('{"enabled":false,"enabled":false}', '{"enabled":true}', json.dumps(self.p)):
            with self.assertRaises(ValueError):
                policy.parse(text, self.now + 300)

    def test_only_direct_get(self):
        p = self.p
        meta = {"ssl_object": True, "peername": (p["client"], 1234), "sockname": (p["bind"], p["port"])}
        req = Record(method="GET", raw_path=policy.PATH, secure=True, can_read_body=False,
                     headers=Headers({"Host": p["host"] + ":9443", policy.TOKEN: self.secret}),
                     transport=Record(get_extra_info=meta.get))
        self.assertTrue(policy.allowed(req, p, self.now))
        for name, val in [("method", "POST"), ("raw_path", policy.PATH + "?all=1"),
                          ("secure", False), ("can_read_body", True)]:
            prior = getattr(req, name)
            setattr(req, name, val)
            self.assertFalse(policy.allowed(req, p, self.now))
            setattr(req, name, prior)
        req.headers["X-Forwarded-For"] = p["client"]
        self.assertFalse(policy.allowed(req, p, self.now))
        del req.headers["X-Forwarded-For"]
        req.headers[policy.TOKEN] = ""
        self.assertFalse(policy.allowed(req, p, self.now))
        req.headers[policy.TOKEN] = self.secret
        meta["peername"] = (p["bind"], 1234)
        self.assertFalse(policy.allowed(req, p, self.now))

    def test_projection_and_missing(self):
        out = policy.snapshot(self.p, self.now, *self.readers)
        self.assertEqual(out["bluetooth"][0]["battery"], 0)
        self.assertIs(out["rooms"][0]["presence"], False)
        self.assertEqual(out["rooms"][0]["lux"], 0)
        for forbidden in ("demo_", "unrelated", "registry_id", "device_id", "ticket"):
            self.assertNotIn(forbidden, json.dumps(out))
        old = policy.snapshot(self.p, self.now + 152, *self.readers)
        self.assertNotIn("battery", old["bluetooth"][0])
        self.assertNotIn("presence", old["rooms"][0])
        self.assertNotIn("lux", old["rooms"][0])
        self.device.area_id = "moved"
        with self.assertRaises(ValueError):
            policy.snapshot(self.p, self.now, *self.readers)

    def test_independent_freshness(self):
        tag = self.p["bluetooth"][0]
        ref = {"entity_id": "sensor.demo_recent", "registry_id": "demo_recent_ref",
               "platform": "bthome"}
        tag["freshness"] = ref
        name = ref["entity_id"]
        self.entries[name] = Record(id=ref["registry_id"], entity_id=name,
                                    platform=ref["platform"], hidden_by=None, disabled_by=None,
                                    device_id=self.device.id, area_id=None)
        recent = datetime.fromtimestamp(self.now + 151, timezone.utc)
        # Freshness uses metadata only. Reading the temperature value would fail.
        self.states[name] = Record(entity_id=name, last_reported=recent, last_updated=recent,
                                   attributes={"device_class": "temperature"})
        p = policy.parse(json.dumps(self.p), self.now)
        out = policy.snapshot(p, self.now + 152, *self.readers)
        self.assertEqual(out["bluetooth"][0]["battery"], 0)
        self.assertNotIn("demo_recent", json.dumps(out))
        self.entries[name].device_id = "moved"
        with self.assertRaises(ValueError):
            policy.snapshot(p, self.now + 152, *self.readers)

    def test_wrong_registration(self):
        next(iter(self.entries.values())).id = "different"
        with self.assertRaises(ValueError):
            policy.snapshot(self.p, self.now, *self.readers)


if __name__ == "__main__":
    unittest.main()
