import { useState } from "react";
import { fmtBytes } from "../../lib/format";
import { tr } from "../../i18n";
import { CapsuleSeg } from "../../components/v5/UniFiPrimitives";
import { DeviceIcon } from "../../components/DeviceIcon";
import { IconChevronDown, IconLock, IconSpeed } from "../../components/v5/KubaiIcons";
import { matching } from "./model";
import { Accounting, Traffic } from "./Traffic";
import { Empty, More, Pair, Panel, Provenance, Query, Row, State, label, unit, useHome } from "./ui";

function ProxyOrigin() {
  return <Provenance ids={["version","configs","proxies","connections"]} links={["openclash","pcc"]}/>;
}

export function ProxyOverview() {
  const { data } = useHome();
  const proxy = data.view.proxy;
  return <>
    <div className="hh-double">
      <Traffic comparison/>
      <Panel title="Mihomo" tools={<More to="groups">{tr("策略组")}</More>}>
        <Row name={tr("内核版本")}>{proxy.version}</Row>
        <Row name={tr("代理模式")}>{label(proxy.mode)}</Row>
        <Row name={tr("活动连接")}>{data.sources.find((s) => s.id === "connections")?.status === "ok"
          ? proxy.connections.length : undefined}</Row>
        <Row name={tr("内核累计")}><Pair value={fmtBytes} up={proxy.uploadTotal} down={proxy.downloadTotal}/></Row>
        <Row name={tr("订阅与守护")}>{tr("由外部管理")}</Row>
      </Panel>
      <Panel title={tr("当前选择")} tools={<More to="flows">{tr("实际出口")}</More>}>
        {proxy.groups.slice(0, 5).map((g) => <Row key={g.name} name={g.name}>{g.chain?.join(" → ") || "—"}</Row>)}
        {!proxy.groups.length && <Empty/>}
      </Panel>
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

export function Connections() {
  const [query, setQuery] = useState("");
  const [kind, setKind] = useState("all");
  const [limit, increase] = useState(100);
  const { data: { view }, open } = useHome();
  const byId = new Map(view.devices.map((d) => [d.id,d]));
  const rows = view.proxy.connections.filter((c) => (kind === "all" || c.kind === kind)
    && (!query || matching(query, byId.get(c.deviceId ?? "")?.name, c.sourceIp, ...(c.chain ?? []))));
  return <>
    <Panel title={tr("实时连接")} tools={<Query value={query} setValue={setQuery}/>}>
      <div className="hh-toolbar"><CapsuleSeg value={kind} options={kinds} onChange={setKind}/></div>
      {rows.slice(0,limit).map((r) => {
        const d = byId.get(r.deviceId ?? "");
        return <div key={r.id} className="hh-line hh-flow">
          <button className="hh-object" disabled={!d} onClick={() => d && open(d.id)}>
            <DeviceIcon name={d?.name} mac={d?.mac} size={28}/>
            <span><strong>{d?.name || r.sourceIp || "—"}</strong>
              <small>{d && r.sourceIp} {r.network?.toUpperCase()}</small></span>
          </button>
          <span>{kinds.find((k) => k.id === r.kind)?.label ?? "—"}</span>
          <span>{r.chain?.[0] || "—"}<small>{r.chain?.slice(1).join(" ← ")}</small></span>
          <Pair up={r.upload} down={r.download} value={fmtBytes}/>
        </div>;
      })}
      {!rows.length && <Empty>{query ? tr("没有匹配项") : tr("暂无连接数据")}</Empty>}
      {rows.length > limit && <button className="u5-btn u5-btn-secondary" onClick={() => increase(limit + 100)}>{tr("加载更多")}</button>}
    </Panel>
    <ProxyOrigin/>
  </>;
}

const paths = [
  { id: "lan", label: tr("内网"), from: tr("浏览器"), to: tr("控制台"), via: tr("不经代理") },
  { id: "wan", label: tr("外网"), from: tr("网关"), to: tr("获准的测速服务"), via: tr("依实际选路") },
  { id: "proxy", label: tr("代理"), from: tr("网关"), to: tr("获准的测速服务"), via: tr("指定代理路径") },
];

export function Speed() {
  const [choice, choose] = useState("lan");
  const path = paths.find((p) => p.id === choice)!;
  return <>
    <Panel title={<><IconSpeed size={18}/>{tr("测速")}</>} tools={<CapsuleSeg options={paths} value={choice} onChange={choose}/>}>
      <div className="hh-speed"><IconLock size={28} variant="line-duo"/>{tr("只读模式下禁止主动测速")}</div>
      <Row name={tr("测量端点")}>{path.from} ↔ {path.to}</Row>
      <Row name={tr("选路")}>{path.via}</Row>
      <Row name={tr("上传 / 下载")}>Mbps</Row>
      <Row name={tr("启用条件")}>{tr("单独授权目标，验证并发限制和任务回收")}</Row>
    </Panel>
    <Provenance ids={["wan","configs"]} links={["router","openclash"]}/>
  </>;
}
