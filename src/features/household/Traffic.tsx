import { useLayoutEffect, useRef, useState } from "react";
import { tr } from "../../i18n";
import { fmtBytes, fmtMbps } from "../../lib/format";
import { IconGlobe } from "../../components/v5/KubaiIcons";
import { CapsuleSeg, DualAreaChart, OutlineSeg } from "../../components/v5/UniFiPrimitives";
import { useCompactLayout } from "../../hooks/useCompactLayout";
import { dailySeries, hourlySeries, sampleSeries } from "./model";
import { Empty, More, Pair, Panel, Row, State, mbps, stamp, unit, useHome } from "./ui";

function History() {
  const { data } = useHome();
  const [period,setPeriod] = useState("hours");
  const daily = period === "days";
  const rows = (daily ? dailySeries : hourlySeries)(data.time, data.hours);
  const [at, select] = useState<number>();
  const selected = at == null ? undefined : rows.find((r) => r?.time === at);
  const measured = rows.filter((row) => row !== undefined);
  const max = Math.max(1, ...measured.map((r) => r.upload + r.download));
  return <div className="hh-chart-body">
    <Pair value={fmtBytes}
      up={selected?.upload ?? (measured.length ? measured.reduce((acc,r) => acc + r.upload, 0) : undefined)}
      down={selected?.download ?? (measured.length ? measured.reduce((acc,r) => acc + r.download, 0) : undefined)}/>
    {measured.length ? <div className={"hh-bars" + (daily ? " hh-days" : "")}>
      {rows.map((r,i) => r ? <button key={r.time} aria-pressed={at === r.time}
        aria-label={stamp(r.time, true) + " ↑ " + fmtBytes(r.upload) + " ↓ " + fmtBytes(r.download)}
        onClick={() => select(at === r.time ? undefined : r.time)}>
        <i style={{height: (r.upload / max * 100) + "%"}}/>
        <i style={{height: (r.download / max * 100) + "%"}}/>
      </button> : <span key={"gap" + i}/>)}
    </div> : <div className="hh-bars"><Empty/></div>}
    <div className="hh-chart-foot">
      <span>{selected ? stamp(selected.time,true).slice(0, daily ? 5 : 11)
        : daily ? tr("{0} 天有采样", measured.length) : tr("{0} 个小时有采样", measured.length)}</span>
      <CapsuleSeg value={period} onChange={(next) => {select(undefined);setPeriod(next);}} options={[
        {id:"hours",label:tr("近 24 小时")},{id:"days",label:tr("每日")},
      ]}/>
    </div>
  </div>;
}

function Realtime({ proxy, peak }: { proxy: boolean; peak?: number }) {
  const { data: { wan, samples, paused, time } } = useHome();
  const ref = useRef<HTMLDivElement>(null);
  const [size, resize] = useState(128);
  useLayoutEffect(() => {
    const target = ref.current;
    if (!target) return;
    const observer = new ResizeObserver(([entry]) => resize(Math.max(12, Math.floor((entry.contentRect.width + 1) / 3))));
    observer.observe(target);
    return () => observer.disconnect();
  }, []);
  const points = sampleSeries(paused ? samples.at(-1)?.time ?? time : time, samples, size);
  const up = proxy ? "proxyUpload" : "upload";
  const down = proxy ? "proxyDownload" : "download";
  const times = points.map((p) => p ? stamp(p.time) : "");
  const available = times.filter(Boolean);
  return <div className="hh-chart-body" ref={ref}>
    <Pair up={paused ? undefined : mbps(wan[up])} down={paused ? undefined : mbps(wan[down])}/>
    <DualAreaChart upSeries={points.map((p) => mbps(p?.[up]))} downSeries={points.map((p) => mbps(p?.[down]))}
      height={152} yMax={peak} timeLabels={times}/>
    <div className="hh-chart-foot">
      <span>{available[0] || "—"}</span><span>{proxy ? "Mihomo" : (wan.device || wan.l3 || "WAN")}</span><span>{available.at(-1) || "—"}</span>
    </div>
  </div>;
}

export function Traffic({ comparison = false }: { comparison?: boolean }) {
  const { data: { wan, samples } } = useHome();
  const compact = useCompactLayout();
  const [choice, choose] = useState(comparison ? "proxy" : "wan");
  const peak = comparison ? mbps(samples.reduce((acc, r) =>
    Math.max(acc, r.upload ?? 0, r.download ?? 0, r.proxyUpload ?? 0, r.proxyDownload ?? 0), 0)) : undefined;
  const second = comparison ? tr("代理") : tr("分时");
  const title = <><IconGlobe size={17} variant="line-duo"/>WAN
    <State value={wan.up == null ? "unknown" : wan.up ? "online" : "offline"}/></>;
  return compact ? <Panel title={choice === "proxy" ? tr("代理网速") : title} className="hh-chart"
    tools={<OutlineSeg value={choice} onChange={choose} options={[
      { id: "wan", label: "WAN" }, { id: comparison ? "proxy" : "hours", label: second },
    ]}/>}>
    {choice === "hours" ? <History/> : <Realtime proxy={choice === "proxy"}/>}
  </Panel> : <>
    <Panel title={title} className="hh-chart" tools={<span className="hh-muted">{tr("实时网速")}</span>}>
      <Realtime proxy={false} peak={peak}/>
    </Panel>
    <Panel title={comparison ? tr("代理网速") : tr("分时流量")} className="hh-chart" tools={
      comparison ? <More to="flows">{tr("连接")}</More> : <span className="hh-muted">{tr("流量累计")}</span>}>
      {comparison ? <Realtime proxy peak={peak}/> : <History/>}
    </Panel>
  </>;
}

export function Gateway() {
  const { data: { wan, view } } = useHome();
  const group = view.proxy.groups.find((g) => g.name === "GLOBAL") ?? view.proxy.groups[0];
  return <Panel title={tr("网关")} tools={<More to="hosts">{tr("端口")}</More>}>
    <Row name={tr("协议")}>{wan.proto?.toLowerCase() === "pppoe" ? "PPPoE" : wan.proto?.toUpperCase()}</Row>
    <Row name={tr("物理口")}>{wan.device} {fmtMbps(wan.speedMbps)}</Row>
    <Row name={tr("逻辑口")}>{wan.l3}</Row>
    <Row name={tr("线路延迟")}>{unit(wan.latencyMs," ms")}</Row>
    <Row name={tr("选中链")}><a href="#groups" className="hh-link">{group?.chain?.slice(-2).join(" → ") || "—"}</a></Row>
  </Panel>;
}

export function Accounting() {
  const { data: { wan } } = useHome();
  return <details className="ui-panel hh-panel hh-fold">
    <summary>{tr("流量口径与差异")}</summary>
    {wan.device && <Row name={wan.device}><Pair up={mbps(wan.upload)} down={mbps(wan.download)}/></Row>}
    <Row name={wan.l3 ?? tr("逻辑口")}><Pair up={mbps(wan.logicalUpload)} down={mbps(wan.logicalDownload)}/></Row>
    <Row name={tr("代理")}><Pair up={mbps(wan.proxyUpload)} down={mbps(wan.proxyDownload)}/></Row>
    <Row name={tr("直连")}><Pair up={mbps(wan.directUpload)} down={mbps(wan.directDownload)}/></Row>
    <p>{tr("上行为终端发出，下行为终端接收。设备速率来自 nlbwmon，连接跟踪按原始方向计数。代理和直连按 Mihomo 当前连接分别计算，拒绝和未知单列。")}</p>
    <p>{tr("WAN 优先统计物理口，未识别物理口时仅统计逻辑口。逻辑口不含链路开销，代理和直连只计可归属连接。短连接、网关自身流量和采样缺口可能造成差异。局域网内部互访可能不经过网关。")}</p>
  </details>;
}
