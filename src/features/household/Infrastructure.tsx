import { useState } from "react";
import { tr } from "../../i18n";
import { DeviceIcon } from "../../components/DeviceIcon";
import { ContainerLogo } from "../../components/ContainerLogo";
import { HardwareGlyph } from "../../components/HardwareGlyph";
import { IconHome, IconLock, IconMap } from "../../components/v5/KubaiIcons";
import { CapsuleSeg } from "../../components/v5/UniFiPrimitives";
import { fmtBytes, fmtMbps } from "../../lib/format";
import { Empty, Meter, More, NodeImage, NodeRef, Outside, Panel, Provenance, Query, Row, State, Summary, label, stamp, unit, useHome } from "./ui";
import { available, compareNumber, condition, volumeUsage } from "./insights";
import { matching, type SiteNode, type View } from "./model";

export function Services() {
  const { data, open } = useHome();
  const { view } = data;
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState("all");
  const names = new Map(view.nodes.map((n) => [n.id,n.name]));
  const matches = view.services.filter((row) => matching(query, row.name, row.group, row.id, row.hostId,
    names.get(row.hostId ?? ""), ...(row.containerIds ?? []).map((id) => names.get(id))));
  const rows = matches.filter((s) => filter === "all" || condition(s.status) === filter);
  const count = (state: string) => available(data,"status") ? matches.filter((s) => condition(s.status) === state).length : undefined;
  return <>
    <Panel title={tr("服务目录")} tools={<Query value={query} setValue={setQuery}/>}>
      {available(data,"nav") && <Summary items={[[tr("匹配服务"),matches.length],[tr("正常"),count("ok")],
        [tr("异常"),count("bad")],[tr("其他状态"),count("other")]]}/>}
      <div className="hh-toolbar"><CapsuleSeg value={filter} onChange={setFilter} ariaLabel={tr("服务状态")}
        options={[{id:"all",label:tr("全部")},{id:"ok",label:tr("正常")},{id:"bad",label:tr("异常")},{id:"other",label:tr("其他")}]}/></div>
      {rows.map((s) => <div key={s.id} className="hh-line hh-service">
        <button className="hh-object" onClick={() => open(s.id)}>
          <ContainerLogo name={s.name} image="" size={30}/>
          <span><strong>{s.name}</strong><small>{s.group ?? s.id}</small></span>
        </button>
        <NodeRef id={s.hostId}/>
        <span><State value={s.status}/><small>{stamp(s.checkedAt, true)}</small></span>
        <span><Outside url={s.url}>{tr("访问")}</Outside></span>
      </div>)}
      {!rows.length && <Empty>{view.services.length ? tr("没有匹配项") : tr("需要接入 Homeport 导航")}</Empty>}
    </Panel>
    <Provenance ids={["nav", "status"]} links={["homeport"]}/>
  </>;
}

export function Containers() {
  const { data, open } = useHome();
  const { view } = data;
  const [query, setQuery] = useState("");
  const [kind, setKind] = useState("all");
  const names = new Map(view.nodes.map((n) => [n.id,n.name]));
  const matches = view.containers.filter((row) => matching(query, row.name, row.project, row.service,
    row.ip, row.network, row.hostId, names.get(row.hostId), ...(row.ports ?? [])));
  const failed = (row: View["containers"][number]) => condition(row.status) === "bad" || condition(row.health) === "bad";
  const rows = matches.filter((row) => kind === "all" || (kind === "bad" ? failed(row) : kind === "standby" ? row.standby : row.status === kind));
  return <>
    <Panel title={tr("容器清单")} tools={<Query value={query} setValue={setQuery}/>}>
      {available(data,"nas") && <Summary items={[[tr("匹配容器"),matches.length],
        [tr("运行中"),matches.filter((c) => c.status === "running").length],
        [tr("异常"),matches.filter(failed).length],[tr("备用"),matches.filter((c) => c.standby).length]]}/>}
      <div className="hh-toolbar"><CapsuleSeg ariaLabel={tr("容器状态")} options={[
        {id:"all",label:tr("全部")},{id:"running",label:tr("运行中")},{id:"bad",label:tr("异常")},
        {id:"exited",label:tr("已退出")},{id:"standby",label:tr("备用")},
      ]} value={kind} onChange={setKind}/></div>
      {rows.map((c) => <div key={c.id} className="hh-line hh-container">
        <button className="hh-object" onClick={() => open(c.id)}>
          <ContainerLogo name={c.name} image="" size={30}/>
          <span><strong>{c.name}</strong><small>{[c.project,c.service].filter(Boolean).join(" / ") || "—"}</small></span>
        </button>
        <NodeRef id={c.hostId}/>
        <span>{c.network || "—"}<small>{c.ip || c.ports?.join(", ") || "—"}</small></span>
        <span><State value={c.status}/><small>{[c.standby && tr("回退保留"),c.health && label(c.health)].filter(Boolean).join(" / ") || "—"}</small></span>
      </div>)}
      {!rows.length && <Empty>{view.containers.length ? tr("没有匹配项") : tr("需要 NAS 只读容器清单")}</Empty>}
    </Panel>
    <Provenance ids={["nas"]} links={["dsm"]}/>
  </>;
}

export function Storage() {
  const { data: { view } } = useHome();
  const volumes = view.volumes.map((v) => ({ v, ...volumeUsage(v) }))
    .sort((a,b) => compareNumber(a.percent,b.percent));
  return <>
    {!!volumes.length && <Panel title={tr("存储概况")}>
      <Summary items={[[tr("存储池"),volumes.filter(({v}) => v.kind === "pool").length],
        [tr("存储卷"),volumes.filter(({v}) => v.kind === "volume").length],
        [tr("已测容量"),volumes.filter((v) => v.percent != null).length],
        [tr("最高使用率"),unit(volumes[0]?.percent,"%")]]}/>
    </Panel>}
    <div className="hh-cards">
      {volumes.map(({ v, percent, free }) => <Panel key={v.id} title={<><HardwareGlyph kind="drive" size="xs"/>{v.name}</>}
        tools={<State value={v.status}/>}>
        <Row name={tr("所属主机")}><NodeRef id={v.hostId}/></Row>
        <Row name={tr("类型")}>{label(v.kind)}</Row>
        <Row name={tr("已用 / 总量")}>{fmtBytes(v.used)} / {fmtBytes(v.total)}</Row>
        <Row name={tr("剩余容量")}>{fmtBytes(free)}</Row>
        <Row name={tr("使用率")}>{unit(percent,"%")}</Row>
        <div className="hh-capacity"><Meter value={percent}/></div>
      </Panel>)}
      {!view.volumes.length && <Panel title={tr("存储空间")}><Empty>{tr("需要卷容量和状态快照")}</Empty></Panel>}
    </div>
    <Panel title={tr("文件与共享")} tools={<IconLock size={16}/>}>
      <Row name="Drive">{tr("未授权文件浏览根目录")}</Row>
      <Row name="Samba">{tr("由外部管理")}</Row>
    </Panel>
    <Provenance ids={["nas","pve"]} links={["dsm","pve"]}/>
  </>;
}

export function HostList({ nodes }: { nodes: SiteNode[] }) {
  const { open } = useHome();
  return <>{nodes.map((n) => <div key={n.id} className="hh-line hh-host">
    <button className="hh-object" onClick={() => open(n.id)}>
      <NodeImage node={n}/><span><strong>{n.name}</strong><small>{n.ip || n.model || label(n.kind)}</small></span>
    </button>
    <span>CPU {unit(n.cpu, "%")}<Meter value={n.cpu}/></span>
    <span>{tr("内存")} {fmtBytes(n.memoryUsed)}<Meter value={n.memoryUsed} total={n.memoryTotal ?? -1}/></span>
    <State value={n.status}/>
  </div>)}
  {!nodes.length && <Empty>{tr("未接入主机快照")}</Empty>}</>;
}

export function Hosts() {
  const { data: { view }, open } = useHome();
  const group = (kinds: string[]) => view.nodes.filter((n) => kinds.includes(n.kind));
  const ports = group(["interface","bridge","switch","ac"]);
  const machines = group(["host","vm"]);
  const vms = group(["vm"]);
  return <>
    <Panel title={tr("宿主机")} tools={<More to="topology">{tr("拓扑")}</More>}>
      {!!machines.length && <Summary items={[[tr("宿主机"),group(["host"]).length],[tr("虚拟机"),vms.length],
        [tr("运行中虚拟机"),vms.length ? vms.filter((n) => condition(n.status) === "ok").length : undefined],
        [tr("桥接与端口"),ports.filter((n) => n.kind === "interface" || n.kind === "bridge").length]]}/>}
      <HostList nodes={group(["host"])}/>
    </Panel>
    <Panel title={tr("虚拟机")}><HostList nodes={vms}/></Panel>
    <Panel title={tr("网桥与端口")}>
      {ports.map((n) => <div className="hh-line hh-port" key={n.id}>
        <button className="hh-object" onClick={() => open(n.id)}><NodeImage node={n}/><strong>{n.name}</strong></button>
        <NodeRef id={n.parentId}/><span>{fmtMbps(n.speedMbps)}</span><State value={n.status}/>
      </div>)}
      {!ports.length && <Empty/>}
    </Panel>
    <details className="ui-panel hh-panel hh-fold">
      <summary>{tr("硬件传感器")}</summary>
      <Row name="SMART / RAPL">{tr("未接入")}</Row>
      <Row name={tr("风扇与温度")}>{tr("未接入")}</Row>
      <Row name="PoE">{tr("未接入")}</Row>
    </details>
    <Provenance ids={["wan","pve","nas","ac"]} links={["router","pve","dsm"]}/>
  </>;
}

export function Rooms() {
  const { data: { view } } = useHome();
  return <>
    <Panel title={<><IconMap size={17}/>{tr("房间示意图")}</>} tools={<More to="ble">{tr("蓝牙")}</More>}>
      {view.rooms.length ? <div className="hh-rooms">{view.rooms.map((room) => <div key={room.id}
        className={room.presence === true ? "hh-occupied" : ""}>
        <div className="hh-object"><IconHome variant="line-duo" size={20}/><strong>{room.name}</strong></div>
        <div>{room.presence == null ? <State value={room.status}/> : room.presence ? tr("有人") : tr("无人")}</div>
        <div>{unit(room.lux, " lx")}</div>
        <small>{stamp(room.updatedAt, true)}</small>
      </div>)}</div> : <Empty>{tr("需要 HA 区域与实体快照")}</Empty>}
      <Row name={tr("无线走测")}>{tr("需要核准的户型坐标与现场信号采样")}</Row>
    </Panel>
    <Provenance ids={["ha","ac"]} links={["ha"]}/>
  </>;
}

function BleRow({ item }: { item: View["bluetooth"][number] }) {
  const { data: { view } } = useHome();
  return <div className="hh-line hh-ble">
    <div className="hh-object"><DeviceIcon name={item.name} mac={item.mac} size={28}/>
      <span><strong>{item.name}</strong><small>{item.mac || item.id}</small></span></div>
    <span>{view.rooms.find((r) => r.id === item.roomId)?.name ?? "—"}<small>{item.source}</small></span>
    <span>{tr("电池")} {unit(item.battery, "%")}<Meter value={item.battery}/></span>
    <State value={item.status}/>
  </div>;
}

export function Bluetooth() {
  const { data: { view } } = useHome();
  const [query, setQuery] = useState("");
  const rows = view.bluetooth.filter((b) => matching(query, b.name, b.mac, b.source));
  return <>
    <Panel title={tr("蓝牙终端")} tools={<Query value={query} setValue={setQuery}/>}>
      {rows.map((b) => <BleRow key={b.id} item={b}/>)}
      {!rows.length && <Empty>{query ? tr("没有匹配项") : tr("需要 HA 蓝牙设备快照")}</Empty>}
    </Panel>
    <Provenance ids={["ha"]} links={["ha"]}/>
  </>;
}
