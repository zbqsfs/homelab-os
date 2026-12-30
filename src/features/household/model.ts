export type Device = {
 id:string; name:string; mac?:string; addresses:string[]; groups:string[]; sources:string[];
 plan?:string; fixed?:boolean; conflict?:boolean; status:string; // online|unknown|conflict
 apId?:string; ap?:string; band?:string; rssi?:number; ssid?:string; connectedSeconds?:number;
 haAvailable?:number; haTotal?:number; lastSeen?:number; leaseUntil?:number;
 addressHistory?: {ip:string;plan?:string;label?:string;fixed?:boolean;historical?:boolean;conflict?:boolean;since?:number;leaseUntil?:number;sources:string[]}[];
}
export type SiteNode = {
 id:string; name:string; kind:string; // host|vm|bridge|interface|ac|ap|container|service|device
 status:string; // online|offline|unknown|running|stopped|...
 parentId?:string; // display convenience, use edges for full graph
 ip?:string; model?:string; cpu?:number; memoryUsed?:number; memoryTotal?:number; speedMbps?:number
}
export type View = {
 devices:Device[];
 nodes:SiteNode[]; edges:{from:string;to:string;kind:string;source:string;basis:string}[]; // basis observed|declared|inferred
 aps:{id:string; name:string; mac?:string; model?:string; ip?:string; status:string; clients?:number;
 radios:{band:string;channel?:number;widthMHz?:number;powerDbm?:number;ssids:string[]}[]}[];
 services:{id:string;name:string;group?:string;status:string;url?:string;hostId?:string;containerIds:string[];checkedAt?:number}[];
 containers:{id:string;name:string;hostId:string;project?:string;service?:string;status:string;health?:string;network?:string;ip?:string;ports:string[];standby?:boolean}[];
 volumes:{id:string;name:string;hostId:string;kind:string;total?:number;used?:number;status:string}[];
 rooms:{id:string;name:string;presence?:boolean;lux?:number;status:string;updatedAt?:number}[];
 bluetooth:{id:string;name:string;roomId?:string;battery?:number;mac?:string;source?:string;status:string}[];
 proxy:{version?:string;mode?:string;groups:{name:string;type:string;selected?:string;chain:string[];options:string[];status:string;delayMs?:number}[];
 connections:{id:string;sourceIp?:string;network?:string;chain:string[];upload:number;download:number;kind:string;deviceId?:string}[]; // kind proxy|direct|reject|unknown, first chain entry actual exit, anonymous ID
 uploadTotal?:number;downloadTotal?:number}
}

export type Rates = { upload?: number; download?: number; proxyUpload?: number; proxyDownload?: number }
export type DeviceTraffic = Rates & {
  id: string; flows?: number; windowMs?: number; uploadBytes?: number; downloadBytes?: number
  measuredUpload?: number; measuredDownload?: number; measuredMs?: number
}
export type Source = {
  id: string; status: string; mode?: "local" | "signed" | "https" | "controller"; sampledAt?: number; receivedAt?: number; expiresAt?: number; reason?: string
}
export type Reading = {
  view: View
  time: number
  paused: boolean
  probeEnabled?: boolean
  sources: Source[]
  links: Record<string, string>
  wan: Rates & {
    device?: string; l3?: string; proto?: string; up?: boolean; speedMbps?: number
    latencyMs?: number; logicalUpload?: number; logicalDownload?: number; directUpload?: number; directDownload?: number
  }
  samples: (Rates & { time: number })[]
  hours: { time: number; upload: number; download: number }[]
  traffic: DeviceTraffic[]
  events: { time: number; id: string; kind: string; before?: string; after?: string }[]
  protected: string[]
  retentionDays: number
  storageError?: boolean
}

export function normalizeReading(input: Reading): Reading {
  if (!Number.isFinite(input.time) || !Array.isArray(input.sources) || !input.view || !input.wan) {
    throw new Error("Invalid household response")
  }
  // Go can encode an empty slice as null.
  const v = input.view
  return {
    ...input,
    samples: input.samples ?? [], events: input.events ?? [], hours: input.hours ?? [], traffic: input.traffic ?? [],
    protected: input.protected ?? [], links: input.links ?? {},
    view: {
      devices: v.devices ?? [], nodes: v.nodes ?? [], edges: v.edges ?? [], aps: v.aps ?? [],
      services: v.services ?? [], containers: v.containers ?? [], volumes: v.volumes ?? [],
      rooms: v.rooms ?? [], bluetooth: v.bluetooth ?? [],
      proxy: { ...v.proxy, groups: v.proxy?.groups ?? [], connections: v.proxy?.connections ?? [] },
    },
  }
}

export function safeEntry(raw?: string): string | undefined {
  if (!raw || /[\s\\]/.test(raw) || !/^https:\/\/[^/]/i.test(raw)) return
  try {
    const url = new URL(raw)
    if (url.username || url.password || url.search || url.hash || !url.hostname) return
    return url.href
  } catch (_error) {
    return
  }
}

// IPs are insufficient for attribution. Only the server resolves identity.
export function clientPaths(view: View, id: string) {
  const paths = view.proxy.connections.filter((c) => c.deviceId === id).map((c) => c.kind)
  return Array.from(new Set(paths))
}

export function matching(query: string, ...fields: (string | undefined)[]) {
  return fields.some((value) => value?.toLocaleLowerCase().includes(query.trim().toLocaleLowerCase()))
}

export function hourlySeries(time: number, rows: Reading["hours"]) {
  const hour = 3600000
  const end = Math.floor(time / hour) * hour
  const byHour = new Map(rows.map((item) => [item.time, item]))
  return Array.from({ length: 24 }, (_, i) => byHour.get(end - (23 - i) * hour))
}

const day = 86400000
const utc8 = 8 * 3600000
const midnight = (time: number) => Math.floor((time + utc8) / day) * day - utc8

export function dailySeries(time: number, rows: Reading["hours"]) {
  const end = midnight(time)
  const totals = new Map<number,Reading["hours"][number]>()
  let start = end
  for (const item of rows) {
    const key = midnight(item.time)
    if (!Number.isFinite(key) || key < end - 90 * day || item.time > time) continue
    start = Math.min(start,key)
    const prev = totals.get(key)
    totals.set(key, {
      time: key,
      upload: (prev?.upload ?? 0) + item.upload,
      download: (prev?.download ?? 0) + item.download,
    })
  }
  return Array.from({length: (end - start) / day + 1}, (_,i) => totals.get(start + i * day))
}

// The recorder keeps at most one point per second. Gaps must stay blank.
export function sampleSeries(time: number, samples: Reading["samples"], count: number) {
  const end = Math.floor(time / 1000)
  const points = new Map(samples.map((p) => [Math.floor(p.time / 1000),p]))
  return Array.from({length:count}, (_,i) => points.get(end + 1 - count + i))
}
