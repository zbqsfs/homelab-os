import { useState } from "react";
import { CapsuleSeg, ConfirmDialog } from "../../components/v5/UniFiPrimitives";
import { IconArrowDownToLine, IconEye, IconLock, IconPause, IconPlay, IconRefresh } from "../../components/v5/KubaiIcons";
import { keepPageFor } from "../../engine/pageUpdate";
import { tr, readLangPreference, saveLangPreference, type LangPreference } from "../../i18n";
import { httpPost } from "../../lib/http";
import { sourceState } from "./insights";
import { Empty, Entry, More, NodeRef, Panel, Row, State, Summary, sourceNames, spanTime, stamp, useHome } from "./ui";

const causes: Record<string,string> = {
  read: tr("读取失败，请核对接口、字段和访问范围"),
  expired: tr("快照过期或不完整"),
  credential: tr("凭据无效，请检查读取授权"),
  missing: tr("尚未收到本地快照，请检查发布程序"),
  invalid: tr("快照校验失败，请检查签名和格式"),
};
const modes = {
  local: tr("本机读取"), signed: tr("签名快照"), https: "HTTPS", controller: tr("控制器"),
};
const providers: Record<string,string> = {
  ips:"Homeport", nav:"Homeport", status:"Homeport", wan:"netifd", devices:"nlbwmon / conntrack",
  version:"Mihomo", configs:"Mihomo", proxies:"Mihomo", connections:"Mihomo",
  ac:"TP-Link AC", pve:"PVE", nas:"DSM", ha:"Home Assistant",
};

export function Sources() {
  const { data, reload } = useHome();
  const [filter, setFilter] = useState("all");
  const entries = data.sources.map((s) => {
    const state = sourceState(s,data.time);
    const group = state === "ok" || state === "unconfigured" ? state : "other";
    const reason = s.reason && Object.hasOwn(causes,s.reason) ? causes[s.reason]
      : state === "stale" ? tr("请检查发布时间和设备时钟")
      : state === "unknown" ? tr("请核对来源时钟") : undefined;
    return { s, state, group, reason };
  });
  const rows = entries.filter((e) => filter === "all" || e.group === filter);
  const count = (key: string) => entries.filter((e) => e.group === key).length;
  return <>
    <Panel title={tr("数据源")} tools={<button onClick={reload} className="u5-btn u5-btn-secondary">
      <IconRefresh size={15}/>{stamp(data.time)}</button>}>
      <Summary items={[[tr("已配置"),entries.length - count("unconfigured")],[tr("正常"),count("ok")],
        [tr("待检查"),count("other")],[tr("未接入"),count("unconfigured")]]}/>
      <div className="hh-toolbar"><CapsuleSeg value={filter} onChange={setFilter} ariaLabel={tr("接入状态")}
        options={[{id:"all",label:tr("全部")},{id:"ok",label:tr("正常")},{id:"other",label:tr("待检查")},
          {id:"unconfigured",label:tr("未接入")}]}/></div>
      {rows.map(({s,state,reason}) => <div className="hh-line hh-source" key={s.id}>
        <span><strong>{sourceNames[s.id] ?? s.id}</strong><small>{providers[s.id]}</small>
          {s.mode && <small>{modes[s.mode]}</small>}</span>
        <span><State value={state}/>{reason && <small>{reason}</small>}</span>
        <span><small>{tr("采样时间")}</small>{stamp(s.sampledAt,true)}
          {s.sampledAt != null && s.sampledAt <= data.time && <small>{tr("距今 {0}",spanTime(data.time-s.sampledAt))}</small>}</span>
        <span><small>{tr("接收时间")}</small>{stamp(s.receivedAt,true)}</span>
        <span><small>{tr("有效期至")}</small>{stamp(s.expiresAt,true)}
          {state === "ok" && s.expiresAt != null && <small>{tr("剩余 {0}",spanTime(s.expiresAt-data.time))}</small>}</span>
      </div>)}
      {!rows.length && <Empty>{tr("没有匹配项")}</Empty>}
    </Panel>
    <Panel title={tr("管理入口")}>
      <div className="hh-actions">{Object.keys(data.links).map((name) => <Entry name={name} key={name}/>)}
        {!Object.keys(data.links).length && <span>{tr("未配置 HTTPS 入口")}</span>}</div>
    </Panel>
  </>;
}

export function Access() {
  const { data } = useHome();
  return <>
    <Panel title={<><IconEye size={17}/>{tr("只读模式")}</>} tools={<More to="devices">{tr("设备预览")}</More>}>
      <Row name={tr("网关策略")}>{tr("需独立恢复通道和域授权")}</Row>
      <Row name={tr("救援监听")}>{tr("未启用")}</Row>
      <Row name={tr("测速与探测")}>{data.probeEnabled ? <More to="speed">{tr("仅限获准目标")}</More> : tr("仅限获准目标，当前禁用")}</Row>
      <Row name={tr("代理控制")}>{tr("由外部管理")} <Entry name="pcc"/></Row>
      <Row name={tr("服务与文件")}>{tr("由外部管理")} <Entry name="dsm"/></Row>
      <Row name="HA">{tr("仅允许读取快照")}</Row>
      <Row name="MCP / API Tokens">{tr("未启用")}</Row>
    </Panel>
    <Panel title={<><IconLock size={16}/>{tr("受保护的设备")}</>}>
      <div className="hh-actions">
        {data.protected.map((id) => <NodeRef key={id} id={id}/>)}
        {!data.protected.length && <span>{tr("保护清单未核实")}</span>}
      </div>
    </Panel>
  </>;
}

function PreferenceActions() {
  const { data, reload } = useHome();
  const [step, ask] = useState<"events"|"traffic"|"pause"|"resume"|"logout">();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  const labels = {
    events: tr("清除事件"), traffic: tr("清除流量历史"), pause: tr("暂停采集"),
    resume: tr("恢复采集"), logout: tr("退出登录"),
  };
  async function submit() {
    if (!step || busy) return;
    setBusy(true);
    setFailed(false);
    try {
      const res = await keepPageFor(httpPost<{ok: boolean}>(
        step === "logout" ? "/api/v1/auth/logout" : "/api/v1/household/preferences",
        step === "logout" ? {} : step === "resume" || step === "pause"
          ? {paused:step === "pause"} : {clear:step,confirm:true},
      ));
      if (!res.ok) throw new Error("Request not accepted");
      if (step === "logout") window.location.reload();
      else reload();
      ask(undefined);
    } catch (_err) {
      setFailed(true);
    } finally {
      setBusy(false);
    }
  }
  return <>
    <Panel title={tr("采集与隐私")} tools={<a className="u5-btn u5-btn-secondary" href="/api/v1/household/export" download>
      <IconArrowDownToLine size={15}/>{tr("脱敏摘要")}</a>}>
      <Row name={tr("采集任务")}>
        <button disabled={busy || data.storageError} className="u5-btn u5-btn-secondary" onClick={() => ask(data.paused ? "resume" : "pause")}>
          {data.paused ? <IconPlay size={15}/> : <IconPause size={15}/>}{data.paused ? labels.resume : labels.pause}
        </button>
      </Row>
      <Row name={tr("保留期限")}>{tr("{0} 天",data.retentionDays)}</Row>
      <div className="hh-actions hh-intents">
        {(["events","traffic"] as const).map((key) => <button key={key} className="u5-btn u5-btn-danger"
          onClick={() => ask(key)} disabled={busy || data.storageError}>{labels[key]}</button>)}
      </div>
    </Panel>
    <div className="hh-actions"><button className="u5-btn u5-btn-secondary" onClick={() => ask("logout")}>{labels.logout}</button></div>
    {step && <ConfirmDialog open busy={busy} title={labels[step]} confirmLabel={labels[step]}
      onConfirm={() => void submit()} danger={step === "events" || step === "traffic"}
      onCancel={() => { if (!busy) {ask(undefined); setFailed(false);} }}>
      {step === "logout" ? tr("所有控制台会话都将失效。") : step === "pause" ? tr("暂停后会停止所有来源的采集。")
        : step === "resume" ? tr("将重新读取已配置的数据源。") : tr("仅删除本控制台的对应历史，无法撤销。")}
      {failed && <span className="hh-alert" role="alert">{tr("操作失败，请重试")}</span>}
    </ConfirmDialog>}
  </>;
}

export function Privacy() {
  const { themePref, setThemePref } = useHome();
  const [failed, setFailed] = useState(false);
  function language(next: LangPreference) {
    if (saveLangPreference(next)) window.location.reload();
    else setFailed(true);
  }
  return <>
    <Panel title={tr("显示")}>
      <Row name={tr("主题")}><CapsuleSeg value={themePref} onChange={setThemePref} options={[
        {id:"system",label:tr("系统")},{id:"light",label:tr("浅色")},{id:"dark",label:tr("深色")},
      ]}/></Row>
      <Row name={tr("语言")}><CapsuleSeg value={readLangPreference()} onChange={language} options={[
        {id:"auto",label:tr("自动")},{id:"zh",label:tr("中文")},{id:"en",label:"English"},
      ]}/></Row>
      {failed && <span role="alert">{tr("无法保存语言设置")}</span>}
      <Row name={tr("时区")}>Asia/Shanghai</Row>
    </Panel>
    <PreferenceActions/>
  </>;
}
