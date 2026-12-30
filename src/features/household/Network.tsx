import { useState } from "react";
import { tr } from "../../i18n";
import { DeviceIcon } from "../../components/DeviceIcon";
import { IconChevronDown, IconHistory, IconHome, IconShieldCheck } from "../../components/v5/KubaiIcons";
import { CapsuleSeg, SignalBars } from "../../components/v5/UniFiPrimitives";
import { fmtBytes } from "../../lib/format";
import { HostList } from "./Infrastructure";
import { Accounting, Gateway, Traffic } from "./Traffic";
import { clientPaths, type Device, type Rates } from "./model";
import { Empty, More, NodeImage, Pair, Panel, Provenance, Query, State, Summary, label, mbps, spanTime, stamp, unit, useHome } from "./ui";

import { classifyWifiRssi, isWeakWifiRssi, WIFI_GOOD_DBM } from "../../lib/signalTone";
import { available, deviceMatches, rankDevices, wirelessRows, type DeviceSort, type Metric } from "./insights";

function DeviceRow({ device: d, rates, preview, signal, basis = "rate", flows }: {
  device: Device; rates?: Rates & { ms?: number }; basis?: Metric; flows?: number; preview?: boolean; signal?: boolean;
}) {
  const { open, data } = useHome();
  const paths = preview && available(data,"connections") ? clientPaths(data.view, d.id).map(label) : [];
  return <button className={"hh-line hh-device" + (preview ? " hh-quick" : "")} onClick={() => open(d.id)}>
    <span className="hh-object">
      <DeviceIcon name={d.name} mac={d.mac} size={30}/>
      <span><strong>{d.name || d.mac || d.id}
        {data.protected.includes(d.id) && <IconShieldCheck size={14} aria-label={tr("已保护")}/>}</strong>
        <small>{d.addresses?.join(", ") || d.mac || "—"}</small>
        {preview && (d.ap || !!d.rssi) && <small className="hh-signal">{d.ap}
          {!!d.rssi && <><SignalBars dbm={d.rssi}/>{unit(d.rssi," dBm")}</>}</small>}
        {preview && <small>{tr("实际出口")} · {paths.join(" / ") || tr("未知")}</small>}</span>
    </span>
    {!preview && <><span>{d.ap || "—"}<small>{d.band}</small></span>
      <span><SignalBars dbm={d.rssi}/>{unit(d.rssi || undefined, " dBm")}<small>{d.ssid}</small></span></>}
    {!preview && <State value={d.status}/>}
    {signal ? <span>{d.connectedSeconds == null ? "—" : spanTime(d.connectedSeconds * 1000)}</span>
      : <span className="hh-amount">{basis === "rate"
        ? <Pair up={mbps(rates?.upload)} down={mbps(rates?.download)}/>
        : <Pair up={rates?.upload} down={rates?.download} value={fmtBytes}/>}
        {!preview && <small>{[rates?.ms && spanTime(rates.ms), flows != null && tr("{0} 条连接",flows)].filter(Boolean).join(" / ")}</small>}
      </span>}
  </button>;
}

function Recent({ query = "", filter = "all", order = "download", preview = false, basis = "rate", ascending = false }: {
  query?: string; filter?: string; order?: DeviceSort; preview?: boolean; basis?: Metric; ascending?: boolean;
}) {
  const { data } = useHome();
  const devices = data.view.devices.filter((d) => deviceMatches(d,query) &&
    (filter === "all" || (filter === "fixed" ? d.fixed : filter === "wireless" ? d.ap || d.apId : d.status === filter)));
  const ranked = rankDevices(devices, available(data,"devices") ? data.traffic : [], basis, order, ascending);
  const rows = preview ? ranked.filter((r) => (r.score ?? 0) > 0).slice(0,5) : ranked;
  if (!rows.length) return <Empty>{preview ? tr("暂无可归属的活动流量") :
    data.view.devices.length ? tr("没有匹配项") : tr("需要地址图或无线关联快照")}</Empty>;
  return <>{!preview && <Summary items={[
    [tr("匹配终端"),rows.length], [tr("在线"),rows.filter((r) => r.device.status === "online").length],
    [tr("身份冲突"),rows.filter((r) => r.device.conflict || r.device.status === "conflict").length],
    [tr("流量已测"),available(data,"devices") ? rows.filter((r) => r.value.upload != null && r.value.download != null).length : undefined],
  ]}/>}
  {rows.map(({device, value, flows}) =>
    <DeviceRow key={device.id} device={device} rates={value} preview={preview} basis={basis} flows={flows}/>)}</>;
}

function RadioSummary() {
  const { data: { view, sources }, open } = useHome();
  const ha = sources.find((s) => s.id === "ha");
  return <Panel title={tr("无线接入")} tools={<More to="wifi">{tr("射频")}</More>}>
    {view.aps.map((a) => <button key={a.id} className="hh-line hh-radio" onClick={() => open(a.id)}>
      <span className="hh-object"><NodeImage node={{...a,kind:"ap"}}/>
        <span><strong>{a.name}</strong><small>{[a.model,a.ip].filter(Boolean).join(" · ")}</small>
          {a.radios?.map((r,i) => <small key={i}>{r.band} · CH {r.channel ?? "—"}
            {r.widthMHz != null && " · " + unit(r.widthMHz," MHz")}</small>)}</span></span>
      <span>{a.clients == null ? "—" : tr("{0} 台终端", a.clients)}</span><State value={a.status}/>
    </button>)}
    {!view.aps.length && <Empty>{tr("未接入接入点状态")}</Empty>}
    <a className="hh-line hh-radio" href="#rooms">
      <span className="hh-object"><IconHome size={22} variant="line-duo"/>
        <span>Home Assistant<small>{stamp(ha?.sampledAt,true)}</small></span></span>
      <span>{ha?.status === "ok" && <>{tr("房间")} {view.rooms.length}<small>{tr("蓝牙")} {view.bluetooth.length}</small></>}</span>
      <State value={ha?.status ?? "unconfigured"}/>
    </a>
  </Panel>;
}

export function Overview() {
  const { data: { view } } = useHome();
  const [order, setOrder] = useState<"upload"|"download">("download");
  return <>
    <div className="hh-overview">
      <Traffic/><Gateway/>
      <Panel title={<More to="devices">{tr("活跃终端")}</More>} tools={<CapsuleSeg value={order} onChange={setOrder}
        options={[{id:"upload",label:tr("上传")},{id:"download",label:tr("下载")}]}/>}>
        <Recent preview order={order}/>
      </Panel>
      <RadioSummary/>
      <Panel title={tr("基础设施")} tools={<More to="hosts">{tr("主机")}</More>}>
        <HostList nodes={view.nodes.filter((n) => ["host","vm"].includes(n.kind))}/>
      </Panel>
    </div>
    <Accounting/>
    <Provenance ids={["wan","devices","ac","ips","connections","nas","ha","pve"]} links={["router","homeport"]}/>
  </>;
}

const bases = [
  {id:"rate",label:tr("平均速率")},{id:"window",label:tr("窗口流量")},{id:"measured",label:tr("今日已测")},
] as const;
const directions = [
  {id:"total",label:tr("收发合计")},{id:"upload",label:tr("上传")},{id:"download",label:tr("下载")},{id:"flows",label:tr("连接数")},
] as const;

export function Devices() {
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState("all");
  const [order, setOrder] = useState<DeviceSort>("total");
  const [basis, setBasis] = useState<Metric>("rate");
  const [ascending, setAscending] = useState(false);
  return <>
    <Panel title={tr("网络终端")} tools={<Query value={query} setValue={setQuery}/>}>
      <div className="hh-toolbar">
        <CapsuleSeg options={[{id:"all",label:tr("全部")},{id:"online",label:tr("在线")},
          {id:"wireless",label:"Wi-Fi"},{id:"fixed",label:tr("固定")},{id:"conflict",label:tr("冲突")}]}
          value={filter} onChange={setFilter}/>
        <CapsuleSeg<Metric> options={bases} value={basis} onChange={setBasis} ariaLabel={tr("流量指标")}/>
      </div>
      <details className="hh-sort">
        <summary>{tr("流量排行")}<span>{directions.find((o) => o.id === order)?.label} {ascending ? tr("升序") : tr("降序")}</span>
          <IconChevronDown size={16}/></summary>
        <div className="hh-toolbar">
          <CapsuleSeg<DeviceSort> value={order} onChange={setOrder} options={directions} ariaLabel={tr("排行依据")}/>
          <button className="u5-btn u5-btn-secondary" onClick={() => setAscending(!ascending)}>
            {ascending ? tr("切换到降序") : tr("切换到升序")}
          </button>
        </div>
      </details>
      {basis === "measured" && <div className="hh-track">{tr("仅统计今日启动后当前设备绑定的连续采样，时长见每行。")}</div>}
      <Recent query={query} filter={filter} order={order} basis={basis} ascending={ascending}/>
    </Panel>
    <Provenance ids={["ips","ac","devices"]} links={["router","homeport","ac"]}/>
  </>;
}

export function Wifi() {
  const { data, open } = useHome();
  const { view } = data;
  const [target, setSelected] = useState("");
  const [query, setQuery] = useState("");
  const [frequency, setBand] = useState("");
  const [weak, setWeak] = useState(false);
  const selected = view.aps.some((a) => a.id === target) ? target : "";
  const valid = available(data,"ac");
  const devices = valid ? view.devices : [];
  const bands = Array.from(new Set(wirelessRows(devices,selected,"","",false).flatMap((d) => d.band ? [d.band] : []))).sort();
  const band = bands.includes(frequency) ? frequency : "";
  const matches = wirelessRows(devices,selected,query,band,false);
  const measured = matches.filter((d) => classifyWifiRssi(d.rssi) !== "unknown");
  const poor = measured.filter((d) => isWeakWifiRssi(d.rssi));
  const rows = weak ? poor : matches;
  return <>
    <div className="hh-cards">{view.aps.map((a) => <Panel key={a.id}
      title={<button className="hh-object" onClick={() => open(a.id)}><NodeImage node={{...a,kind:"ap"}}/>{a.name}</button>}
      tools={<State value={a.status}/>}>
      <div className="hh-line hh-radio-info">
        <span>{a.model}<small>{a.ip}</small></span>
        <button className="u5-btn u5-btn-secondary" aria-pressed={a.id === selected}
          onClick={() => setSelected(a.id === selected ? "" : a.id)}>{tr("终端")} {a.clients ?? "—"}</button>
      </div>
      {a.radios?.map((r, i) => <div className="hh-line hh-radio" key={i}>
        <span>{r.band}<small>{r.ssids?.join(", ") || "—"}</small></span>
        <span>CH {r.channel ?? "—"}<small>{unit(r.widthMHz," MHz")}</small></span>
        <span>{unit(r.powerDbm," dBm")}</span>
      </div>)}
      {!a.radios?.length && <Empty>{tr("未接入射频数据")}</Empty>}
    </Panel>)}</div>
    <Panel title={tr("无线关联")} tools={selected
      ? <button className="u5-btn u5-btn-secondary" onClick={() => setSelected("")}>{tr("全部")}</button>
      : <More to="rooms">{tr("房间")}</More>}>
      <div className="hh-toolbar">
        <Query value={query} setValue={setQuery}/>
        {!!bands.length && <CapsuleSeg options={[{id:"",label:tr("所有频段")},...bands.map((id) => ({id,label:id}))]}
          value={band} onChange={setBand} ariaLabel={tr("频段")}/>}
        <button className="u5-btn u5-btn-secondary" aria-pressed={weak} onClick={() => setWeak(!weak)}>{tr("仅弱信号")}</button>
      </div>
      <Summary items={[[tr("匹配终端"),valid ? matches.length : undefined],[tr("有信号记录"),valid ? measured.length : undefined],
        [tr("低于 {0} dBm",WIFI_GOOD_DBM),measured.length ? poor.length : undefined]]}/>
      {rows.map((d) => <DeviceRow key={d.id} device={d} signal/>)}
      {!rows.length && <Empty>{valid ? tr("没有匹配项") : tr("暂无无线关联")}</Empty>}
    </Panel>
    <Provenance ids={["ac","ips"]} links={["ac","homeport"]}/>
  </>;
}

const eventNames: Record<string,string> = {
  address: tr("地址变化"), ap: tr("接入点变更"), signal: tr("信号变化"), service: tr("服务状态"), wan: tr("线路状态"),
};

export function Events({ id, filter = "all" }: { id?: string; filter?: string }) {
  const { data, open } = useHome();
  const rows = data.events.filter((row) => (!id || id === row.id) && (filter === "all" || filter === row.kind));
  const [count, show] = useState(50);
  return <>
    {rows.sort((a, b) => b.time - a.time).slice(0, count).map((e, i) => {
      const node = data.view.nodes.find((n) => n.id === e.id);
      return <div className="hh-line hh-event" key={i}>
        <div>{!id && node ? <button className="hh-object" onClick={() => open(e.id)}>
          <NodeImage node={node}/><strong>{node.name}</strong></button> : <span>{!id && e.id}</span>}
          <small>{stamp(e.time, true)}</small></div>
        <div>{eventNames[e.kind] ?? e.kind}<small>{e.before || "—"} → {e.after || "—"}</small></div>
      </div>;
    })}
    {rows.length > count && <button className="u5-btn u5-btn-secondary" onClick={() => show(count + 50)}>{tr("加载更多")}</button>}
    {!rows.length && <Empty>{tr("暂无事件")}</Empty>}
  </>;
}

export function Timeline() {
  const [filter, setFilter] = useState("all");
  return <>
    <Panel title={<><IconHistory size={16}/>{tr("事件回看")}</>} tools={<More to="privacy">{tr("保留期限")}</More>}>
      <div className="hh-toolbar">
        <CapsuleSeg value={filter} onChange={setFilter} options={[{id:"all",label:tr("全部")},{id:"address",label:"IP"},
          {id:"ap",label:"AP"},{id:"signal",label:tr("信号")},{id:"service",label:tr("服务")},{id:"wan",label:"WAN"}]}/>
      </div>
      <Events filter={filter}/>
    </Panel>
    <Provenance ids={["wan","ips","ac","status"]}/>
  </>;
}
