import { isWeakWifiRssi } from "../../lib/signalTone";
import { matching, type Device, type DeviceTraffic, type Reading, type Source, type View } from "./model";

type Flow = View["proxy"]["connections"][number];
export type FlowGroup = { name: string; device?: Device; count: number; upload?: number; download?: number };
export type FlowSort = "total" | "upload" | "download" | "count";
export type DeviceSort = "total" | "upload" | "download" | "flows";
export type Metric = "rate" | "window" | "measured";

export function sourceState(source: Source, now: number) {
  if (source.status !== "ok") return source.status;
  if (source.sampledAt != null && source.sampledAt > now + 5000) return "unknown";
  return source.expiresAt != null && source.expiresAt <= now ? "stale" : "ok";
}

export function available(data: Reading, id: string) {
  return !data.paused && data.sources.some((s) => s.id === id && sourceState(s,data.time) === "ok");
}

function nonnegative(n?: number) {
  return n != null && Number.isFinite(n) && n >= 0 ? n : undefined;
}

export function compareNumber(a?: number, b?: number, ascending = false) {
  if (a == null) return b == null ? 0 : 1;
  if (b == null) return -1;
  return ascending ? a - b : b - a;
}

function added(a?: number, b?: number) {
  if (a == null || b == null || !Number.isSafeInteger(a) || !Number.isSafeInteger(b) || a < 0 || b < 0) return;
  if (Number.isSafeInteger(a + b)) return a + b;
}

export function measured(row: DeviceTraffic | undefined, basis: Metric) {
  const ms = basis === "measured" ? row?.measuredMs : row?.windowMs;
  if (row == null || ms == null || !Number.isFinite(ms) || ms <= 0) return {};
  const [upload, download] = basis === "measured" ? [row.measuredUpload, row.measuredDownload] :
    basis === "window" ? [row.uploadBytes, row.downloadBytes] : [row.upload, row.download];
  return { upload: nonnegative(upload), download: nonnegative(download), ms };
}

export function deviceMatches(d: Device, query: string) {
  return !query.trim() || matching(query, d.name, d.mac, d.ap, d.plan, d.band, d.ssid,
    ...(d.addresses ?? []), ...(d.groups ?? []));
}

export function rankDevices(devices: Device[], readings: DeviceTraffic[], basis: Metric, order: DeviceSort, ascending = false) {
  const byId = new Map(readings.map((r) => [r.id,r]));
  return devices.map((device) => {
    const row = device.status === "online" && !device.conflict ? byId.get(device.id) : undefined;
    const value = measured(row,basis);
    const flows = nonnegative(row?.flows);
    const score = order === "flows" ? flows : order !== "total" ? value[order] :
      value.upload == null || value.download == null ? undefined : value.upload + value.download;
    return { device, value, flows, score };
  }).sort((a,b) => compareNumber(a.score,b.score,ascending));
}

export function wirelessRows(devices: Device[], ap: string, query: string, band: string, weak: boolean) {
  return devices.filter((d) => (d.ap || d.apId) && (!ap || d.apId === ap) &&
    (!band || d.band === band) && (!weak || isWeakWifiRssi(d.rssi)) && deviceMatches(d,query))
    .sort((a,b) => compareNumber(a.rssi || undefined,b.rssi || undefined,true));
}

// Only server-resolved IDs can connect a flow to a device. A selector is
// not evidence of an actual exit. For proxy flows the leaf is always first.
export function knownOwner(row: Flow, byId: Map<string,Device>) {
  const device = row.deviceId ? byId.get(row.deviceId) : undefined;
  return device && !device.conflict && device.status === "online" ? device : undefined;
}

export function proxyLeaf(row: Flow) {
  return row.kind === "proxy" && row.chain?.[0]?.trim() ? row.chain[0] : undefined;
}

export function groupFlows(rows: Flow[], byId: Map<string,Device>, group: "device" | "exit", order: FlowSort = "total") {
  const groups = new Map<string, FlowGroup>();
  let omitted = 0;
  for (const row of rows) {
    const device = group === "device" ? knownOwner(row,byId) : undefined;
    const key = group === "device" ? device?.id : proxyLeaf(row);
    if (!key) { omitted++; continue; }
    const prev = groups.get(key);
    groups.set(key, {
      device, name: device?.name || device?.mac || key, count: (prev?.count ?? 0) + 1,
      upload: added(prev ? prev.upload : 0,row.upload), download: added(prev ? prev.download : 0,row.download),
    });
  }
  const score = (r: FlowGroup) => order === "total" ? added(r.upload,r.download) : r[order];
  const ranked = Array.from(groups.values()).sort((a,b) => compareNumber(score(a),score(b)) || b.count - a.count || a.name.localeCompare(b.name));
  return { ranked, omitted };
}

export function volumeUsage(v: {used?: number; total?: number}) {
  const used = nonnegative(v.used), total = nonnegative(v.total);
  if (used == null || !total || used > total) return {};
  return { percent: Math.round(used / total * 1000) / 10, free: total - used };
}

export function condition(value?: string) {
  if (["ok","healthy","active","running","up","online","available"].includes(value ?? "")) return "ok";
  if (["down","unhealthy","offline","unavailable","failed","dead","error","degraded"].includes(value ?? "")) return "bad";
  return "other";
}
