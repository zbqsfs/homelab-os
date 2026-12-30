import { useState } from "react";
import { fmtBytes } from "../../lib/format";
import { tr } from "../../i18n";
import { CapsuleSeg } from "../../components/v5/UniFiPrimitives";
import { DeviceIcon } from "../../components/DeviceIcon";
import { IconChevronDown } from "../../components/v5/KubaiIcons";
import { available, groupFlows, knownOwner, type FlowSort } from "./insights";
import { matching, type Device, type View } from "./model";
import { Accounting, Traffic } from "./Traffic";
import { Empty, More, Pair, Panel, Provenance, Query, Row, State, label, unit, useHome } from "./ui";

function ProxyOrigin() {
  return <Provenance ids={["version","configs","proxies","connections"]} links={["openclash","pcc"]}/>;
}

export function ProxyOverview() {
  const { data } = useHome();
  const proxy = data.view.proxy;
  const live = available(data,"connections");
  const active = proxy.connections.filter((row) => row.kind === "proxy");
  const byId = new Map(data.view.devices.map((d) => [d.id,d]));
  return <>
    <div className="hh-double">
      <Traffic comparison/>
      <Panel title="Mihomo" tools={<More to="groups">{tr("策略组")}</More>}>
        <Row name={tr("内核版本")}>{proxy.version}</Row>
        <Row name={tr("代理模式")}>{label(proxy.mode)}</Row>
        <Row name={tr("活动连接")}>{live
          ? proxy.connections.length : undefined}</Row>
        <Row name={tr("内核累计")}><Pair value={fmtBytes} up={live ? proxy.uploadTotal : undefined} down={live ? proxy.downloadTotal : undefined}/></Row>
        <Row name={tr("订阅与守护")}>{tr("由外部管理")}</Row>
      </Panel>
      <Panel title={tr("当前选择")} tools={<More to="flows">{tr("实际出口")}</More>}>
        {proxy.groups.slice(0, 5).map((g) => <Row key={g.name} name={g.name}>{g.chain?.join(" → ") || "—"}</Row>)}
        {!proxy.groups.length && <Empty/>}
      </Panel>
    </div>
    <div className="hh-double">
      {(["device","exit"] as const).map((key) => <Panel key={key}
        title={key === "device" ? tr("代理活跃终端") : tr("代理实际出口")}
        tools={<More to="flows">{tr("筛选")}</More>}>
        {live ? <Ranks byId={byId} rows={active} group={key} order="total" limit={5}/> : <Empty>{tr("暂无有效连接快照")}</Empty>}
      </Panel>)}
    </div>
    <Accounting/><ProxyOrigin/>
  </>;
}

export function Groups() {
  const { data: { view } } = useHome();
  const [query, setQuery] = useState("");
  const rows = view.proxy.groups.filter((g) => matching(query, g.name, g.type, ...(g.options ?? [])));
  return <>
    <Panel title={tr("策略组")} tools={<Query value={query} setValue={setQuery}/>}>
      {rows.map((g) => <details key={g.name} className="hh-group">
        <summary><span><strong>{g.name}</strong><small>{label(g.type)}</small></span>
          <span>{g.chain?.join(" → ") || g.selected || "—"}<small>{unit(g.delayMs," ms")}</small></span>
          <State value={g.status}/><IconChevronDown size={16}/></summary>
        <div className="hh-options">{g.options?.map((name, index) =>
          <span key={index} className={name === g.selected ? "hh-selected" : ""}>{name}</span>)}</div>
      </details>)}
      {!rows.length && <Empty>{query ? tr("没有匹配项") : tr("未接入策略组")}</Empty>}
      <Row name={tr("节点与规则")}>{tr("由外部管理")}</Row>
    </Panel>
    <ProxyOrigin/>
  </>;
}

const kinds = [
  { id: "all", label: tr("全部") }, { id: "proxy", label: tr("代理") },
  { id: "direct", label: tr("直连") }, { id: "reject", label: tr("拒绝") },
  { id: "unknown", label: tr("未知") },
];

type Flow = View["proxy"]["connections"][number];
type Mode = "flows" | "device" | "exit";

function Ranks({ rows, byId, group, order, limit, more }: {
  rows: Flow[]; byId: Map<string,Device>; group: "exit" | "device"; order: FlowSort; limit: number; more?: () => void;
}) {
  const { open } = useHome();
  const { ranked, omitted } = groupFlows(rows,byId,group,order);
  return <>
    <div className="hh-track">{tr("当前连接累计字节")}
      {omitted > 0 && <> / {group === "exit" ? tr("{0} 条无代理出口",omitted) : tr("{0} 条未归属",omitted)}</>}
    </div>
    {ranked.slice(0,limit).map(({device, name, count, upload, download},i) =>
      <div className="hh-line hh-rank" key={device?.id ?? name}>
        <span>{i + 1}</span>
        {device ? <button className="hh-object" onClick={() => open(device.id)}>
          <DeviceIcon name={device.name} mac={device.mac} size={26}/>
          <span><strong>{name}</strong><small>{device.mac}</small></span>
        </button> : <strong>{name}</strong>}
        <span>{tr("{0} 条",count)}</span>
        <Pair up={upload} down={download} value={fmtBytes}/>
      </div>)}
    {!ranked.length && <Empty>{group === "exit" ? tr("暂无可确认的代理出口") : tr("暂无可归属的连接")}</Empty>}
    {more && ranked.length > limit && <button className="u5-btn u5-btn-secondary" onClick={more}>{tr("加载更多")}</button>}
  </>;
}

export function Connections() {
  const [query, setQuery] = useState("");
  const [kind, setKind] = useState("all");
  const [limit, increase] = useState(100);
  const [mode, setMode] = useState<Mode>("flows");
  const [order, setOrder] = useState<FlowSort>("total");
  const { data, open } = useHome();
  const { view } = data;
  const live = available(data,"connections");
  const byId = new Map(view.devices.map((d) => [d.id,d]));
  const rows = live ? view.proxy.connections.filter((c) => {
    if (mode === "exit" ? c.kind !== "proxy" : kind !== "all" && c.kind !== kind) return false;
    const d = knownOwner(c,byId);
    return !query.trim() || matching(query, d?.name, d?.mac, c.sourceIp, c.network, ...(c.chain ?? []));
  }) : [];
  const more = () => increase(limit + 100);
  return <>
    <Panel title={tr("实时连接")} tools={<Query value={query} setValue={setQuery}/>}>
      <div className="hh-toolbar">
        <CapsuleSeg<Mode> options={[{id:"flows",label:tr("连接明细")},{id:"device",label:tr("活跃终端")},{id:"exit",label:tr("代理出口")}]}
          value={mode} onChange={setMode} ariaLabel={tr("连接视图")}/>
        {mode !== "exit" && <CapsuleSeg value={kind} options={kinds} onChange={setKind} ariaLabel={tr("连接类型")}/>}
        {mode !== "flows" && <CapsuleSeg<FlowSort> value={order} onChange={setOrder} ariaLabel={tr("排行依据")}
          options={[{id:"total",label:tr("收发合计")},{id:"upload",label:tr("上传")},{id:"download",label:tr("下载")},{id:"count",label:tr("连接数")}]}/>}
      </div>
      {!live ? <Empty>{tr("暂无有效连接快照")}</Empty> : mode !== "flows" ?
        <Ranks rows={rows} group={mode} order={order} byId={byId} limit={limit} more={more}/> : <>
        <div className="hh-track">{tr("{0} 条连接，流量为各自累计字节",rows.length)}</div>
        {rows.slice(0,limit).map((r) => {
          const d = knownOwner(r,byId);
          return <div key={r.id} className="hh-line hh-flow">
            <button className="hh-object" disabled={!d} onClick={() => d && open(d.id)}>
              <DeviceIcon name={d?.name} mac={d?.mac} size={28}/>
              <span><strong>{d?.name || d?.mac || r.sourceIp || "—"}</strong>
                <small>{d && r.sourceIp} {r.network?.toUpperCase()}</small></span>
            </button>
            <span>{kinds.find((k) => k.id === r.kind)?.label ?? "—"}</span>
            <span>{r.chain?.[0] || "—"}<small>{r.chain?.slice(1).join(" ← ")}</small></span>
            <Pair up={r.upload} down={r.download} value={fmtBytes}/>
          </div>;
        })}
        {!rows.length && <Empty>{query || kind !== "all" ? tr("没有匹配项") : tr("暂无连接数据")}</Empty>}
        {rows.length > limit && <button className="u5-btn u5-btn-secondary" onClick={more}>{tr("加载更多")}</button>}
      </>}
    </Panel>
    <ProxyOrigin/>
  </>;
}
