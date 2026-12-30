import { useEffect, useState } from "react";
import { tr } from "../../i18n";
import { fmtBytes, fmtMbps, fmtUptimeZh } from "../../lib/format";
import { httpPost } from "../../lib/http";
import { CenteredModal, ModalHeader, CapsuleSeg } from "../../components/v5/UniFiPrimitives";
import { Events } from "./Network";
import { Empty, Entry, NodeImage, NodeRef, Outside, Pair, Row, State, label, mbps, spanTime, stamp, unit, useHome } from "./ui";
import { available, measured } from "./insights";
import { clientPaths, type Device, type SiteNode } from "./model";

const intents = [
  ["pause", tr("暂停上网")], ["download", tr("下载限速")], ["upload", tr("上传限速")],
  ["quota", tr("流量配额")], ["schedule", tr("每周排期")], ["role", tr("设备角色")],
  ["isolate", tr("设备隔离")], ["dhcp", tr("DHCP 保留")], ["dns", tr("DNS 重写")], ["forward", tr("端口映射")],
];
const reasons: Record<string,string> = {
  protected: tr("受保护的设备"), conflict: tr("身份冲突"), unknown: tr("缺少可靠的设备身份"),
  observe: tr("当前为只读模式"), error: tr("无法验证，操作已锁定"),
};

function Preview({ id }: { id: string }) {
  const [action, choose] = useState("pause");
  const [plan, setPlan] = useState<{ scope?: string; reason: string }>();
  useEffect(() => {
    const ctrl = new AbortController();
    setPlan(undefined);
    void httpPost<{ scope: string; reason: string }>("/api/v1/household/preview", { id, action }, {signal:ctrl.signal})
      .then((response) => { if (!ctrl.signal.aborted) setPlan(response); })
      .catch((_error) => { if (!ctrl.signal.aborted) setPlan({reason:"error"}); });
    return () => ctrl.abort();
  }, [action, id]);
  return <>
    <div className="hh-actions hh-intents">{intents.map(([key,name]) =>
      <button className="u5-btn u5-btn-secondary" key={key} aria-pressed={action === key} onClick={() => choose(key)}>{name}</button>)}</div>
    <Row name={tr("执行点")}>{plan?.scope}</Row>
    <Row name={tr("限制原因")}>{plan ? reasons[plan.reason] ?? reasons.error : tr("检查中")}</Row>
    {action === "isolate" && <p>{tr("网关规则无法覆盖所有同网段通信。")}</p>}
    <Entry name="router"/>
  </>;
}

function ClientInfo({ device: d }: { device: Device }) {
  const { data } = useHome();
  const resolved = !d.conflict && d.status === "online";
  const r = resolved && available(data,"devices") ? data.traffic.find((r) => r.id === d.id) : undefined;
  const rate = measured(r,"rate");
  const window = measured(r,"window");
  const today = measured(r,"measured");
  return <>
    <Row name="MAC">{d.mac}</Row>
    <Row name={tr("地址")}>{d.addresses?.join(", ") || "—"}</Row>
    <Row name={tr("地址规划")}>{d.plan}</Row>
    <Row name={tr("分组")}>{d.groups?.join(", ") || "—"}</Row>
    <Row name={tr("来源")}>{d.sources?.map(label).join(", ") || "—"}</Row>
    <Row name={tr("最后确认")}>{stamp(d.lastSeen, true)}</Row>
    <Row name={r?.windowMs ? `${r.windowMs / 1000} s ${tr("平均")}` : tr("客户端吞吐")}>
      <Pair up={mbps(rate.upload)} down={mbps(rate.download)}/>
    </Row>
    <Row name={tr("窗口流量")}><Pair value={fmtBytes} up={window.upload} down={window.download}/></Row>
    <Row name={today.ms ? tr("今日已测 {0}",spanTime(today.ms)) : tr("今日已测")}>
      <Pair value={fmtBytes} up={today.upload} down={today.download}/>
    </Row>
    <Row name={tr("连接跟踪")}>{r?.flows}</Row>
    <Row name={tr("实际出口")}>{(resolved && available(data,"connections") && clientPaths(data.view,d.id).map(label).join(" / ")) || "—"}</Row>
    <Row name={tr("接入点")}>{d.apId ? <NodeRef id={d.apId}/> : d.ap}</Row>
    <Row name={tr("频段")}>{[d.ssid,d.band].filter(Boolean).join(" / ") || "—"}</Row>
    <Row name="RSSI">{unit(d.rssi, " dBm")}</Row>
    <Row name={tr("关联时长")}>{d.connectedSeconds === 0 ? "0 s" : fmtUptimeZh(d.connectedSeconds)}</Row>
    {d.haTotal != null && <Row name={tr("HA 可用实体")}>{d.haAvailable ?? "—"} / {d.haTotal}</Row>}
    {d.addressHistory?.map((a,i) => <details className="hh-fold" key={i}>
      <summary>{a.ip} {a.historical ? tr("历史") : a.fixed ? tr("固定") : ""} {a.conflict ? tr("冲突") : ""}</summary>
      <Row name={tr("备注")}>{a.label}</Row>
      <Row name={tr("来源")}>{a.sources?.map(label).join(", ") || "—"}</Row>
      <Row name={tr("开始时间")}>{stamp(a.since, true)}</Row>
      <Row name={tr("租约到期")}>{stamp(a.leaseUntil, true)}</Row>
    </details>)}
  </>;
}

function NodeInfo({ node }: { node: SiteNode }) {
  const { data: { view } } = useHome();
  const container = view.containers.find((c) => c.id === node.id);
  const service = view.services.find((s) => s.id === node.id);
  return <>
    <Row name={tr("类型")}>{label(node.kind)}</Row>
    <Row name="ID">{node.id}</Row>
    {node.ip && <Row name="IP">{node.ip}</Row>}
    {node.model && <Row name={tr("型号")}>{node.model}</Row>}
    {node.parentId && <Row name={tr("上级节点")}><NodeRef id={node.parentId}/></Row>}
    {["host","vm"].includes(node.kind) && <>
      <Row name="CPU">{unit(node.cpu,"%")}</Row>
      <Row name={tr("内存")}>{fmtBytes(node.memoryUsed)} / {fmtBytes(node.memoryTotal)}</Row>
      <Entry name={/^(nas|vmm):/.test(node.id) ? "dsm" : "pve"}/>
    </>}
    {node.kind === "interface" && <Row name={tr("协商速率")}>{fmtMbps(node.speedMbps)}</Row>}
    {["ap","ac"].includes(node.kind) && <Entry name="ac"/>}
    {service && <>
      {service.hostId && service.hostId !== node.parentId && <Row name={tr("所属主机")}><NodeRef id={service.hostId}/></Row>}
      <Row name={tr("最后巡检")}>{stamp(service.checkedAt,true)}</Row>
      <Outside url={service.url}>{tr("访问")}</Outside><Entry name="homeport"/>
    </>}
    {container && <>
      <Row name="Compose">{[container.project,container.service].filter(Boolean).join(" / ") || "—"}</Row>
      <Row name={tr("网络")}>{container.network}</Row>
      <Row name={tr("端口")}>{container.ports?.join(", ") || "—"}</Row>
      {container.standby && <Row name={tr("用途")}>{tr("回退保留")}</Row>}
      <Entry name="dsm"/>
    </>}
  </>;
}

function Relations({ id }: { id: string }) {
  const { data: { view } } = useHome();
  const rows = view.edges.filter((e) => e.from === id || e.to === id);
  return <>
    {rows.map((e,i) => <Row key={i} name={<>{e.to === id ? "←" : "→"} {label(e.kind)}
      <small>{label(e.source)} / {e.basis === "observed" ? tr("实测") : e.basis === "declared" ? tr("手填") : tr("推断")}</small></>}>
      <NodeRef id={e.to === id ? e.from : e.to}/>
    </Row>)}
    {!rows.length && <Empty>{tr("未确认关联关系")}</Empty>}
  </>;
}

export function Details({ id }: { id: string }) {
  const { data: { view }, open } = useHome();
  const [tab, select] = useState("info");
  const d = view.devices.find((d) => d.id === id);
  const node = view.nodes.find((n) => n.id === id) ?? (d && {...d,kind:"device"});
  const close = () => open("");
  return <CenteredModal open onClose={close} ariaLabel={node?.name ?? tr("详情")} maxWidth={532}>
    <ModalHeader title={node?.name ?? tr("目标已不可用")} badge={node && <State value={node.status}/>}
      icon={node && <NodeImage node={node}/>} onClose={close}/>
    {node && <div className="hh-detail">
      <CapsuleSeg value={tab} onChange={select} options={[
        {id:"info",label:tr("详情")},{id:"links",label:tr("关联")},{id:"events",label:tr("事件")},
        ...(d ? [{id:"plan",label:tr("预览")}] : []),
      ]}/>
      {tab === "info" && (d ? <ClientInfo device={d}/> : <NodeInfo node={node}/>)}
      {tab === "links" && <Relations id={id}/>}
      {tab === "events" && <Events id={id}/>}
      {tab === "plan" && d && <Preview id={id}/>}
    </div>}
  </CenteredModal>;
}
