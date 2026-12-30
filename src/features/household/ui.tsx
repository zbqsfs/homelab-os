import { createContext, useContext, type ReactNode } from "react";
import type { ThemePreference } from "../../utils/theme";
import { tr } from "../../i18n";
import { fmtMbps } from "../../lib/format";
import { DeviceIcon } from "../../components/DeviceIcon";
import { HardwareGlyph } from "../../components/HardwareGlyph";
import { ContainerLogo } from "../../components/ContainerLogo";
import { IconArrowDown, IconArrowUp, IconChevronRight, IconExternalLink, IconSearch } from "../../components/v5/KubaiIcons";
import { sourceState } from "./insights";
import { safeEntry, type Reading, type SiteNode } from "./model";

export const Household = createContext<{
  data: Reading;
  themePref: ThemePreference; setThemePref: (pref: ThemePreference) => void;
  open: (id: string) => void;
  reload: () => void;
} | null>(null);

export function useHome() {
  const home = useContext(Household);
  if (!home) throw new Error("Household provider missing");
  return home;
}

export function stamp(ms?: number, date = false) {
  if (!ms || !Number.isFinite(ms)) return "—";
  const local = new Date(ms + 8 * 3600000);
  if (!Number.isFinite(local.getTime())) return "—";
  const iso = local.toISOString();
  return date ? iso.slice(5, 19).replace("T", " ") : iso.slice(11, 19);
}

export function unit(n: number | undefined, suffix: string) {
  return n == null || !Number.isFinite(n) ? "—" : n + suffix;
}

export function mbps(n?: number) {
  return n == null ? NaN : n * 8 / 1000000;
}

const states: Record<string, string> = {
  failed: tr("失败"), error: tr("错误"), degraded: tr("降级"), dead: tr("终止"), restarting: tr("重启中"),
  created: tr("已创建"), starting: tr("启动中"), no_update: tr("未更新"),
  host: tr("宿主机"), vm: tr("虚拟机"), bridge: tr("网桥"), interface: tr("接口"), switch: tr("交换机"),
  container: tr("容器"), service: tr("服务"), device: tr("终端"), ap: tr("接入点"), ac: tr("无线控制器"),
  volume: tr("存储卷"), pool: tr("存储池"), global: tr("全局"), rule: tr("规则"),
  direct: tr("直连"), proxy: tr("代理"), reject: tr("拒绝"),
  Selector: tr("手动选择"), URLTest: tr("自动选择"), Fallback: tr("故障转移"), LoadBalance: tr("负载均衡"),
  hosts: tr("承载"), manages: tr("管理"), associated: tr("无线关联"), bridges: tr("桥接"),
  endpoint: tr("端点"), owns: tr("所属"), provides: tr("提供服务"), contains: tr("包含"),
  manual: tr("手填"), lease: tr("租约"), history: tr("历史"), dhcp: "DHCP", wifi: "Wi-Fi",
  site: tr("站点"), pve: "PVE", nas: "NAS", nav: tr("服务目录"), ha: "HA",
  ok: tr("正常"), up: tr("正常"), healthy: tr("健康"), active: tr("运行中"), available: tr("可用"),
  running: tr("运行中"), stopped: tr("已停止"), exited: tr("已退出"), paused: tr("已暂停"),
  offline: tr("离线"), online: tr("在线"), unknown: tr("未知"), pending: tr("采集中"),
  stale: tr("已过期"), unavailable: tr("不可用"), denied: tr("权限不足"), unconfigured: tr("未接入"),
  unsupported: tr("不支持"), conflict: tr("冲突"), down: tr("异常"), unhealthy: tr("异常"),
  cycle: tr("策略循环"), missing: tr("缺失节点"), disabled: tr("未启用"), standby: tr("备用"),
};

export function label(state?: string) {
  if (!state) return "—";
  return Object.hasOwn(states, state) ? states[state] : state;
}

export function State({ value }: { value?: string }) {
  const color = ["ok","healthy","available","up","active","online","running"].includes(value ?? "") ? "ok"
    : ["down","unhealthy","conflict","error","failed","dead","degraded"].includes(value ?? "") ? "bad"
    : ["stale","denied","unavailable"].includes(value ?? "") ? "warn" : "ink-3";
  return <span className="hh-state" style={{color: "var(--u5-" + color + ")"}}>{label(value)}<i /></span>;
}

export function Panel({ title, tools, children, className = "" }: {
  title: ReactNode; tools?: ReactNode; children: ReactNode; className?: string;
}) {
  return <section className={"ui-panel hh-panel " + className}>
    <header><h2>{title}</h2>{tools}</header>{children}
  </section>;
}

export function More({ to, children }: { to: string; children: ReactNode }) {
  return <a href={"#" + to} className="u5-btn u5-btn-ghost hh-more">{children}<IconChevronRight size={14} /></a>;
}

export function Outside({ url, children }: { url?: string; children: ReactNode }) {
  const href = safeEntry(url);
  return href ? <a className="u5-btn u5-btn-ghost hh-more" target="_blank" referrerPolicy="no-referrer"
    rel="noreferrer noopener" href={href}>{children}<IconExternalLink size={14}/></a> : null;
}

const titles: Record<string, string> = {
  router: "LuCI", homeport: "Homeport", ac: "TP-Link AC", ha: "HA", pve: "PVE", dsm: "DSM",
  openclash: "OpenClash", pcc: "PCC",
};
export const sourceNames: Record<string,string> = {
  ips: tr("地址图"), nav: tr("服务目录"), status: tr("服务巡检"), ac: tr("无线关联"), wan: "WAN",
  devices: tr("设备流量"), pve: "PVE", ha: "HA", nas: "NAS", version: tr("内核版本"),
  configs: tr("代理模式"), proxies: tr("策略组"), connections: tr("实时连接"),
};

export function Entry({ name }: { name: string }) {
  const { data } = useHome();
  return <Outside url={data.links[name]}>{titles[name]}</Outside>;
}

function age(now: number, sampled: number) {
  const seconds = Math.floor((now - sampled) / 1000);
  if (seconds < 0 || seconds >= 86400) return stamp(sampled, true);
  if (seconds < 60) return tr("{0} 秒前",seconds);
  if (seconds < 3600) return tr("{0} 分钟前",Math.floor(seconds / 60));
  return tr("{0} 小时前",Math.floor(seconds / 3600));
}

export function Provenance({ ids, links = [] }: { ids: string[]; links?: string[] }) {
  const { data } = useHome();
  return <footer className="hh-provenance">
    <a className="hh-link" href="#sources">{tr("数据源")}<IconChevronRight size={14}/></a>
    {ids.map((id) => {
      const s = data.sources.find((s) => s.id === id);
      return <span key={id}>{sourceNames[id]} <State value={s ? sourceState(s,data.time) : "unconfigured"}/>
        {s?.sampledAt && <time title={stamp(s.sampledAt, true)}>{age(data.time,s.sampledAt)}</time>}
      </span>;
    })}
    <div className="hh-actions">{links.map((key) => <Entry key={key} name={key}/>)}</div>
  </footer>;
}

export function Empty({ children = tr("暂无采样") }: { children?: ReactNode }) {
  return <div className="hh-empty">{children}</div>;
}

export function Row({ name, children }: { name: ReactNode; children?: ReactNode }) {
  return <div className="hh-row"><span>{name}</span><div>{children ?? "—"}</div></div>;
}

export function Query({ value, setValue }: { value: string; setValue: (value: string) => void }) {
  return <label className="u5-search hh-search"><IconSearch size={16}/>
    <input type="search" value={value} placeholder={tr("搜索")} aria-label={tr("搜索")}
      onChange={(event) => setValue(event.currentTarget.value)}/></label>;
}

export function Meter({ value, total = 100 }: { value?: number; total?: number }) {
  if (value == null || total <= 0 || value < 0 || value > total) return null;
  return <div aria-hidden="true" className="hh-meter"><span style={{width: value / total * 100 + "%"}}/></div>;
}

export function Pair({ up, down, value = fmtMbps }: {
  up?: number; down?: number; value?: (n?: number) => string;
}) {
  return <div className="hh-pair">
    <span aria-label={tr("上传") + " " + value(up)}><IconArrowUp strokeWidth={2.8} size={15}/>{value(up)}</span>
    <span aria-label={tr("下载") + " " + value(down)}><IconArrowDown strokeWidth={2.8} size={15}/>{value(down)}</span>
  </div>;
}

export function NodeImage({ node }: { node: Pick<SiteNode, "name"|"kind"|"id"> }) {
  const { kind, name } = node;
  if (kind === "container" || kind === "service") return <ContainerLogo name={name} image="" size={24}/>;
  if (kind === "device") return <DeviceIcon name={name} size={28}/>;
  return <span className="hh-glyph"><HardwareGlyph size="xs" kind={
    kind === "ap" ? "fit-ap" : kind === "ac" || kind === "bridge" || kind === "switch" ? "switch" :
    kind === "interface" ? "ethernet-adapter" : node.id.startsWith("nas:") ? "drive" :
    kind === "host" ? "pc-tower" : "virtual-machine"
  }/></span>;
}

export function NodeRef({ id }: { id?: string }) {
  const { data, open } = useHome();
  const ap = data.view.aps.find((a) => a.mac && "device:" + a.mac === id);
  const found = data.view.nodes.find((node) => node.id === (ap?.id ?? id));
  if (!found) return <span>{id || "—"}</span>;
  return <button className="u5-btn u5-btn-ghost hh-ref" onClick={() => open(found.id)}>
    <NodeImage node={found}/><span>{found.name}</span>
  </button>;
}

export function Summary({ items }: { items: [string, ReactNode][] }) {
  return <dl className="hh-summary">{items.map(([title, value]) =>
    <div key={title}><dt>{title}</dt><dd>{value ?? "—"}</dd></div>)}</dl>;
}

export function spanTime(ms?: number) {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return "—";
  if (ms < 1000) return unit(Math.floor(ms)," ms");
  const seconds = Math.floor(ms / 1000);
  if (seconds < 60) return tr("{0} 秒",seconds);
  if (seconds < 3600) return tr("{0} 分 {1} 秒",Math.floor(seconds / 60),seconds % 60);
  return tr("{0} 小时 {1} 分",Math.floor(seconds / 3600),Math.floor(seconds % 3600 / 60));
}
