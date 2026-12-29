import { useEffect, useRef, useState } from "react";
import { tr } from "../../i18n";
import { fmtBytes } from "../../lib/format";
import { HttpError, httpGet, httpPost, httpRaw } from "../../lib/http";
import { CapsuleSeg, ConfirmDialog } from "../../components/v5/UniFiPrimitives";
import { IconLock, IconSpeed } from "../../components/v5/KubaiIcons";
import { Pair, Panel, Provenance, Row, stamp, useHome } from "./ui";

const paths = [
  { id: "lan", label: tr("内网"), from: tr("浏览器"), to: tr("控制台"), via: tr("不经代理") },
  { id: "wan", label: tr("外网"), from: tr("网关"), to: tr("获准的测速服务"), via: tr("核验网关出口") },
  { id: "proxy", label: tr("代理"), from: tr("网关"), to: tr("获准的测速服务"), via: tr("指定代理路径") },
];
type Target = { id: string; kind: string; server: string };
type Limits = { targets: Target[]; bytes: number; timeoutSec: number; intervalSec: number };
type Result = {
  id: string; started: number; state: string; verified: boolean;
  upload: number; download: number; uploadMbps?: number; downloadMbps?: number;
};
type Task = { ctrl: AbortController; id?: string };

const endpoint = "/api/v1/household/probe";
const headers = (id: string) => ({ "X-HL-Probe": id });
const stateLabels: Record<string,string> = {
  running: tr("测速中…"), done: tr("已完成"), cancelled: tr("已取消"), timeout: tr("超时"),
  unverified: tr("出口未通过核验"), failed: tr("测速失败"), busy: tr("任务占用或冷却中"),
};

async function measureLAN(id: string, size: number, signal: AbortSignal): Promise<Result> {
  if (size !== 1048576) throw new Error("Unrecognized test size");
  const payload = new Uint8Array(size);
  for (let i = 0; i < size; i += 65536) crypto.getRandomValues(payload.subarray(i, i + 65536));
  const start = performance.now();
  const upload = await httpPost<Result>(endpoint + "/upload", payload, {
    signal, headers: { ...headers(id), "Content-Type": "application/octet-stream" },
  });
  const upMs = performance.now() - start;
  if (upload.state !== "uploaded" || upload.upload !== size) throw new Error("Incomplete probe upload");
  const downStart = performance.now();
  const down = await httpRaw(endpoint + "/download", { headers: headers(id), signal, cache: "no-store", timeoutMs: 0 });
  if (!down.ok || down.headers.get("Content-Type") !== "application/octet-stream" ||
    down.headers.has("Content-Encoding") || Number(down.headers.get("Content-Length")) !== size ||
    (await down.arrayBuffer()).byteLength !== size) throw new Error("Incomplete probe download");
  const downMs = performance.now() - downStart;
  const result = await httpGet<Result>(endpoint + "/status", { headers: headers(id), signal });
  if (result.state !== "done" || !result.verified || result.download !== size || !(upMs > 0 && downMs > 0)) {
    throw new Error("Unverified test");
  }
  return { ...result, uploadMbps: size * 8 / upMs / 1000, downloadMbps: size * 8 / downMs / 1000 };
}

async function cancel(id: string) {
  const options = { headers: headers(id), timeoutMs: 2500 };
  const result = await httpPost<Result>(endpoint + "/cancel", {}, options);
  if (result.state !== "running") return result;
  return httpGet<Result>(endpoint + "/status", options);
}

export function Speed() {
  const { data } = useHome();
  const [limits, setLimits] = useState<Limits>();
  const [error, setError] = useState(false);
  const [choice, choose] = useState("lan");
  const [selected, select] = useState("");
  const [confirm, ask] = useState(false);
  const [state, update] = useState("");
  const [result, setResult] = useState<Result>();
  const task = useRef<Task | null>(null);
  const busy = state === "running";
  const path = paths.find((p) => p.id === choice)!;
  const options = limits?.targets.filter((t) => t.kind === choice) ?? [];
  const target = options.find((t) => t.id === selected) ?? options[0];
  const enabled = data.probeEnabled;

  useEffect(() => {
    if (!enabled) return;
    const ctrl = new AbortController();
    void httpGet<Limits>(endpoint, {signal:ctrl.signal})
      .then((value) => { if (!ctrl.signal.aborted) setLimits(value); })
      .catch((_err) => { if (!ctrl.signal.aborted) setError(true); });
    return () => {
      ctrl.abort();
      task.current?.ctrl.abort();
    };
  }, [enabled]);

  function reset() {
    update("");
    setResult(undefined);
    ask(false);
  }

  async function start() {
    if (task.current || !limits || !target || !enabled) return;
    ask(false);
    update("running");
    setResult(undefined);
    const job: Task = { ctrl: new AbortController() };
    task.current = job;
    const signal = job.ctrl.signal;
    const timeout = window.setTimeout(() => job.ctrl.abort(new DOMException("Timeout","TimeoutError")), limits.timeoutSec * 1000);
    try {
      const started = await httpPost<Result>(endpoint + "/start", { id: target.id, confirm: true }, {signal});
      job.id = started.id;
      const summary = target.kind === "lan" ? await measureLAN(job.id, limits.bytes, signal)
        : await httpPost<Result>(endpoint + "/run", {}, {headers:headers(job.id), signal, timeoutMs:0});
      setResult(summary);
      update(summary.state);
    } catch (err) {
      if (job.id) {
        try {
          const partial = await cancel(job.id);
          if (partial.state !== "running") setResult(partial);
        } catch (_cancelError) {
          // The server also closes the request on disconnect and expires the job independently.
          setResult(undefined);
        }
      }
      update(signal.aborted ? signal.reason?.name === "TimeoutError" ? "timeout" : "cancelled"
        : err instanceof HttpError && err.status === 429 ? "busy" : "failed");
    } finally {
      window.clearTimeout(timeout);
      task.current = null;
    }
  }

  const bytes = limits ? fmtBytes(limits.bytes * 2) : "—";
  const locked = !enabled ? tr("只读模式下禁止主动测速")
    : error ? tr("无法读取测速授权") : !limits ? tr("加载中…") : tr("未授权此路径");
  const verified = state === "done" && result?.verified;
  const format = (n?: number) => n == null ? "—" : n.toFixed(2) + " Mbps";
  return <>
    <Panel title={<><IconSpeed size={18}/>{tr("测速")}</>} tools={<CapsuleSeg options={paths} value={choice}
      onChange={(value) => { if (!busy) { reset(); choose(value); select(""); } }}/>}>
      {enabled && target && limits ? <>
        {options.length > 1 && <div className="hh-actions hh-intents">{options.map((t) =>
          <button key={t.id} className="u5-btn u5-btn-secondary" disabled={busy} aria-pressed={t.id === target.id}
            onClick={() => { reset(); select(t.id); }}>{t.id}</button>)}</div>}
        <div className="hh-speed" aria-live="polite">
          {state && <span>{stateLabels[state] ?? tr("测速失败")}</span>}
          <Pair value={format} up={verified ? result.uploadMbps : undefined} down={verified ? result.downloadMbps : undefined}/>
          {busy ? <button className="u5-btn u5-btn-secondary" onClick={() => task.current?.ctrl.abort()}>{tr("取消")}</button>
            : <button className="u5-btn u5-btn-primary" onClick={() => ask(true)}>{tr("开始测速")}</button>}
        </div>
        <Row name={tr("服务器")}>{target.server}</Row>
        <Row name={tr("任务限制")}>{tr("{0} 秒内传输 {1}，间隔 {2} 秒", limits.timeoutSec, bytes, limits.intervalSec)}</Row>
        {result && <>
          <Row name={tr("开始时间")}>{stamp(result.started,true)}</Row>
          <Row name={tr("已计载荷")}><Pair value={fmtBytes} up={result.upload} down={result.download}/></Row>
          <Row name={tr("出口核验")}>{verified ? tr("已通过") : tr("未确认")}</Row>
        </>}
        <p>{tr("短时有效吞吐量包含请求延迟。载荷统计不含协议开销，失败时可能只记录部分数据。")}</p>
        {confirm && <ConfirmDialog open title={tr("开始测速")} onConfirm={() => void start()} onCancel={() => ask(false)}>
          <div className="hh-confirm">{path.from} ↔ {target.server} · {path.via} · {target.id}</div>
          <p>{tr("本次最多传输 {0} 测试载荷，可能产生流量费用。",bytes)}</p>
        </ConfirmDialog>}
      </> : <div className="hh-speed"><IconLock size={28} variant="line-duo"/>{locked}</div>}
      <Row name={tr("测量端点")}>{path.from} ↔ {path.to}</Row>
      <Row name={tr("选路")}>{path.via} {target && target.id}</Row>
      <Row name={tr("上传 / 下载")}>Mbps</Row>
      {!target && <Row name={tr("启用条件")}>{tr("单独授权目标，验证并发限制和任务回收")}</Row>}
    </Panel>
    <Provenance ids={["wan","configs"]} links={["router","openclash"]}/>
  </>;
}
