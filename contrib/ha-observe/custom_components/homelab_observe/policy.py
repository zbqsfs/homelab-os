"""Explicit projections only. No entity discovery, service calls or registry writes."""
import base64
import hashlib
import hmac
import ipaddress
import json
import re

PATH = "/api/homelab_observe/v1/ha"
TOKEN = "X-HomeLab-Read"
FIELDS = {"presence": "occupancy", "lux": "illuminance", "battery": "battery"}
PRIVATE = tuple(map(ipaddress.ip_network, ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))


def require(condition):
    if not condition:
        raise ValueError("invalid reader policy or data")


def obj(items):
    result = dict(items)
    require(len(items) == len(result))
    return result


def identifier(value):
    require(isinstance(value, str) and re.fullmatch(r"[a-zA-Z0-9_.:-]{1,96}", value))
    return value


def parse(raw, now):
    p = json.loads(raw, object_pairs_hook=obj)
    require(isinstance(p, dict) and type(p.get("enabled")) is bool)
    if not p["enabled"]:
        require(len(p) == 1)
        return None
    require(set(p) == {"enabled", "host", "bind", "client", "port", "expires",
                       "ticketSHA256", "rooms", "bluetooth"})
    require(type(p["port"]) is int and 1 <= p["port"] <= 65535)
    require(type(p["expires"]) is int and now < p["expires"])
    require(len(p["host"]) <= 253 and "." in p["host"])
    require(all(re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", part)
                for part in p["host"].split(".")))
    require(any(c.isalpha() for c in p["host"]))
    for addr in (p["bind"], p["client"]):
        require(isinstance(addr, str) and any(ipaddress.IPv4Address(addr) in net for net in PRIVATE))
    require(p["bind"] != p["client"])
    require(re.fullmatch("[a-f0-9]{64}", p["ticketSHA256"]) and int(p["ticketSHA256"], 16))
    require(type(p["rooms"]) is list and 1 <= len(p["rooms"]) <= 64)
    require(type(p["bluetooth"]) is list and len(p["bluetooth"]) <= 64)
    rooms, devices, entities, entries = {}, set(), set(), set()
    for group in ("rooms", "bluetooth"):
        for row in p[group]:
            key = identifier(row["id"])
            name = row["name"]
            require(name and name == name.strip() and name.isprintable() and
                    len(name) <= 64 and len(name.encode()) <= 128)
            if group == "rooms":
                require(set(row) - {"presence", "lux"} == {"id", "name", "area_id"})
                require("presence" in row or "lux" in row)
                require(key not in rooms and row["area_id"] not in rooms.values())
                rooms[key] = identifier(row["area_id"])
                metrics = ("presence", "lux")
            else:
                require(set(row) - {"freshness"} == {"id", "name", "roomId", "device_id", "battery"})
                require(row["roomId"] in rooms and key not in devices)
                devices.add(key)
                identifier(row["device_id"])
                metrics = ("battery", "freshness")
            for metric in metrics:
                if metric not in row:
                    continue
                ref = row[metric]
                require(set(ref) == {"entity_id", "registry_id", "platform"})
                kind = "binary_sensor" if metric == "presence" else "sensor"
                entity = ref["entity_id"]
                require(re.fullmatch(kind + r"\.[a-z0-9_]{1,128}", entity))
                registry_id = identifier(ref["registry_id"])
                require(entity not in entities and registry_id not in entries)
                entities.add(entity)
                entries.add(registry_id)
                identifier(ref["platform"])
                if group == "bluetooth":
                    require(ref["platform"] == "bthome")
    return p


def allowed(req, p, now):
    try:
        require(now < p["expires"] and req.method == "GET" and req.raw_path == PATH)
        require(not req.can_read_body and req.secure and req.transport)
        info = req.transport.get_extra_info
        require(info("ssl_object") and info("peername")[0] == p["client"])
        require(info("sockname")[:2] == (p["bind"], p["port"]))
        h = req.headers
        valid = {"host", "accept", "user-agent", TOKEN.lower(), "connection",
                 "accept-encoding", "content-length"}
        require(all(k.lower() in valid and len(h.getall(k)) == 1 for k in h))
        require(h["Host"] == f'{p["host"]}:{p["port"]}' and h.get("Content-Length", "0") == "0")
        text = h[TOKEN]
        require(re.fullmatch(r"hlor1_[A-Za-z0-9_-]{43}", text))
        payload = base64.urlsafe_b64decode(text[6:] + "=")
        require(any(payload) and base64.urlsafe_b64encode(payload).decode() == text[6:] + "=")
        return hmac.compare_digest(hashlib.sha256(text.encode()).hexdigest(), p["ticketSHA256"])
    except (AttributeError, TypeError, ValueError, KeyError, IndexError):
        return False


def snapshot(p, now, areas, entities, devices, states):
    """Read in one HA event-loop turn. Entity IDs and device IDs never leave HA."""
    require(now < p["expires"])
    aliases = {r["id"]: r["area_id"] for r in p["rooms"]}

    def reading(row, metric, confirmed=False):
        ref = row[metric]
        entity = ref["entity_id"]
        reg = entities.async_get(entity)
        require(reg and reg.id == ref["registry_id"] and reg.entity_id == entity and
                reg.platform == ref["platform"] and reg.disabled_by is None and reg.hidden_by is None)
        device = devices.async_get(reg.device_id) if reg.device_id else None
        if reg.device_id:
            require(device and device.id == reg.device_id and device.disabled_by is None)
        area = aliases[row.get("roomId", row["id"])]
        require((reg.area_id or (device and device.area_id)) == area)
        if "device_id" in row:
            require(device and reg.device_id == row["device_id"] and device.area_id == area)
        state = states.get(entity)
        if state is None or state.attributes.get("restored"):
            return "no_update", None, None
        require(state.entity_id == entity)
        report, updated = state.last_reported, state.last_updated
        require(report.utcoffset() is not None and updated.utcoffset() is not None)
        require(0 < updated.timestamp() <= report.timestamp() <= now)
        fresh = now - report.timestamp() < 150
        if metric == "freshness":
            # Only the report timestamp can corroborate a battery reading.
            require(state.attributes.get("device_class") == "temperature")
            return "available" if fresh else "no_update", None, None
        if not fresh and not (metric == "battery" and confirmed):
            return "no_update", None, None
        val = state.state
        if val in ("unknown", "unavailable"):
            return val, None, None
        require(state.attributes.get("device_class") == FIELDS[metric])
        if metric == "presence":
            require(val in ("on", "off"))
            value = val == "on"
        else:
            require(state.attributes.get("unit_of_measurement") == ("lx" if metric == "lux" else "%"))
            require(re.fullmatch(r"[0-9]{1,8}(?:\.[0-9]{1,8})?", val))
            value = float(val)
            if metric == "battery":
                require(value.is_integer() and value <= 100)
                value = int(value)
        return "available", value, int(updated.timestamp())

    out = {"version": 1, "updated": int(now), "rooms": [], "bluetooth": []}
    for group in ("rooms", "bluetooth"):
        for row in p[group]:
            alias = row.get("roomId", row["id"])
            area = areas.async_get_area(aliases[alias])
            require(area and area.id == aliases[alias])
            item = {"id": row["id"], "name": row["name"], "status": "no_update"}
            confirmed = False
            if group == "bluetooth":
                item.update(roomId=alias, source="BTHome")
                if "freshness" in row:
                    confirmed = reading(row, "freshness")[0] == "available"
            observed = []
            for metric in FIELDS:
                if metric not in row:
                    continue
                status, value, stamp = reading(row, metric, confirmed)
                if value is not None:
                    item[metric] = value
                    observed.append(stamp)
                if item["status"] != "available":
                    item["status"] = status
            if group == "rooms" and observed:
                item["updatedAt"] = min(observed)
            out[group].append(item)
    return out
