import { StrictMode, useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { AuthGate } from "../../components/v5/AuthGate";
import { ErrorBoundary } from "../../components/ErrorBoundary";
import { DockGlass } from "../../components/v5/DockGlass";
import { CapsuleSeg } from "../../components/v5/UniFiPrimitives";
import { IconGlobe, IconHome, IconSettings, IconGrid, IconServer, IconEye, IconRefresh } from "../../components/v5/KubaiIcons";
import { useAuth } from "../../hooks/useAuth";
import { useTheme } from "../../hooks/useTheme";
import { useCompactLayout } from "../../hooks/useCompactLayout";
import { pollVisible } from "../../engine/visiblePolling";
import { httpGet } from "../../lib/http";
import { tr } from "../../i18n";
import { normalizeReading, type Reading } from "./model";
import { Household, stamp } from "./ui";
import { Overview, Devices, Wifi, Timeline } from "./Network";
import { Topology } from "./Topology";
import { ProxyOverview, Groups, Connections } from "./Proxy";
import { Speed } from "./Speed";
import { Services, Containers, Storage, Hosts, Rooms, Bluetooth } from "./Infrastructure";
import { Sources, Access, Privacy } from "./Settings";
import { Details } from "./Details";
import "./household.css";

const sections = [
  { id: "network", name: tr("网络"), icon: IconHome, pages: [
    { id: "overview", label: tr("概览"), component: Overview },
    { id: "devices", label: tr("设备"), component: Devices },
    { id: "topology", label: tr("拓扑"), component: Topology },
    { id: "wifi", label: "Wi-Fi", component: Wifi },
  ] },
  { id: "mihomo", name: tr("代理"), icon: IconGlobe, pages: [
    { id: "proxy", label: tr("总览"), component: ProxyOverview },
    { id: "groups", label: tr("策略"), component: Groups },
    { id: "flows", label: tr("连接"), component: Connections },
    { id: "speed", label: tr("测速"), component: Speed },
  ] },
  { id: "apps", name: tr("服务"), icon: IconGrid, pages: [
    { id: "services", label: tr("目录"), component: Services },
    { id: "containers", label: tr("容器"), component: Containers },
    { id: "storage", label: tr("存储"), component: Storage },
  ] },
  { id: "infra", name: tr("设施"), icon: IconServer, pages: [
    { id: "hosts", label: tr("主机"), component: Hosts },
    { id: "rooms", label: tr("房间"), component: Rooms },
    { id: "ble", label: tr("蓝牙"), component: Bluetooth },
    { id: "timeline", label: tr("事件"), component: Timeline },
  ] },
  { id: "settings", name: tr("设置"), icon: IconSettings, pages: [
    { id: "sources", label: tr("数据源"), component: Sources },
    { id: "access", label: tr("权限"), component: Access },
    { id: "privacy", label: tr("偏好"), component: Privacy },
  ] },
];

function Dock({ section }: { section: string }) {
  const [collapsed, setCollapsed] = useState(false);
  useEffect(() => {
    let last = window.scrollY;
    function scroll() {
      const y = window.scrollY;
      if (y < 40 || y - last < -14) setCollapsed(false);
      else if (y - last > 12 || (last < 90 && y >= 90)) setCollapsed(true);
      last = y;
    }
    window.addEventListener("scroll", scroll, { passive: true });
    return () => window.removeEventListener("scroll", scroll);
  }, []);
  return <nav className="u5-m-dock-wrap" aria-label={tr("底部主导航")}>
    <div data-glass-host="" className="u5-m-dock-pill" data-collapsed={collapsed} onClick={() => setCollapsed(false)}>
      <DockGlass value={section} collapsed={collapsed} />
      {sections.map(({ id, name, icon: Icon, pages }) => {
        const active = section === id;
        return <button key={id} data-section={id} className={"u5-m-dock-btn" + (active ? " on" : "")}
          aria-current={active ? "page" : undefined} aria-hidden={collapsed && !active}
          tabIndex={collapsed && !active ? -1 : 0} onClick={() => { if (!collapsed) location.hash = pages[0].id; }}>
          {active && <span aria-hidden="true" data-glass-highlight="" className="u5-m-dock-highlight"/>}
          <Icon key={active ? "on" : "off"} size={20} variant={active ? "fill" : "outline"}/>{name}
        </button>;
      })}
    </div>
  </nav>;
}

function Header({ section, page, time, reload, compact }: {
  section: typeof sections[number]; page: string; time: number; reload: () => void; compact: boolean;
}) {
  if (compact) return <header className="hh-head">
    <CapsuleSeg ariaLabel={section.name} value={page} options={section.pages} onChange={(id) => { location.hash = id; }}/>
  </header>;
  return <header className="u5-topbar hh-top">
    <nav>{sections.map(({ id, name, icon: Icon, pages }) => {
      const active = section.id === id;
      return <div key={id}>
        <a className="u5-top-tab" data-section={id} aria-label={name} title={name} href={"#" + pages[0].id}>
          <Icon size={18} variant={active ? "fill" : "outline"}/>{!active && <span>{name}</span>}
        </a>
        {active && pages.map((item) => <a key={item.id} href={"#" + item.id} data-page={item.id}
          className={"u5-top-tab" + (page === item.id ? " on" : "")} aria-current={page === item.id ? "page" : undefined}>
          {item.label}</a>)}
      </div>;
    })}</nav>
    <div className="hh-actions"><a className="hh-link" href="#access"><IconEye size={16}/>{tr("只读")}</a>
      <time>{stamp(time)}</time>
      <button className="u5-btn u5-btn-ghost u5-btn-icon" aria-label={tr("刷新")} onClick={reload}><IconRefresh size={16}/></button>
    </div>
  </header>;
}

function useReading() {
  const [data, setData] = useState<Reading>();
  const [failed, setFailed] = useState(false);
  const [version, update] = useState(0);
  useEffect(() => {
    let active: AbortController | undefined;
    return pollVisible(async () => {
      const ctrl = active = new AbortController();
      try {
        const value = await httpGet<Reading>("/api/v1/household", {
          cache: "no-store", timeoutMs: 6000, signal: ctrl.signal,
        });
        if (!ctrl.signal.aborted) {
          setData(normalizeReading(value));
          setFailed(false);
        }
      } catch (_error) {
        if (!ctrl.signal.aborted) setFailed(true);
      }
    }, () => active?.abort(), 2500, true);
  }, [version]);
  return { data, failed, reload: () => update((v) => v + 1) };
}

function Unavailable({ retry }: { retry: () => void }) {
  return <div role="alert" className="hh-failed">{tr("无法连接控制台")}
    <button className="u5-btn u5-btn-secondary" onClick={retry}>{tr("重试")}</button>
  </div>;
}

function Console({ themePref, setThemePref }: ReturnType<typeof useTheme>) {
  const { data, failed, reload } = useReading();
  const [hash, setHash] = useState(() => location.hash.slice(1));
  const [selected, open] = useState("");
  const compact = useCompactLayout();
  const main = useRef<HTMLElement>(null);
  useEffect(() => {
    function change() {
      open("");
      setHash(location.hash.slice(1));
      main.current?.scrollTo({top: 0});
      window.scrollTo({top: 0});
    }
    window.addEventListener("hashchange", change);
    return () => window.removeEventListener("hashchange", change);
  }, []);
  const section = sections.find(({ pages }) => pages.some((p) => p.id === hash)) ?? sections[0];
  const page = section.pages.find((p) => p.id === hash) ?? section.pages[0];
  const Content = page.component;
  if (!data) return failed ? <Unavailable retry={reload}/> : <div className="hh-failed">{tr("加载中…")}</div>;
  return <Household.Provider value={{ data, open, reload, themePref, setThemePref }}>
    <div className="hh-shell">
      <Header section={section} page={page.id} time={data.time} reload={reload} compact={compact}/>
      <main ref={main} className={compact ? "" : "u5-main-scroll"}>
        <div className="hh-content">
          {failed && <div className="hh-alert" role="alert">{tr("连接中断，以下为 {0} 的快照", stamp(data.time, true))}
            <button className="u5-btn u5-btn-secondary" onClick={reload}>{tr("重试")}</button></div>}
          {data.paused && <a className="hh-alert" href="#privacy">{tr("采集已暂停，查看偏好设置")}</a>}
          {data.storageError && <div className="hh-alert" role="alert">{tr("历史写入失败，请检查数据盘")}</div>}
          <Content/>
        </div>
      </main>
      {compact && <Dock section={section.id} key={page.id}/>}
      {selected && <Details id={selected} key={selected}/>}
    </div>
  </Household.Provider>;
}

function App() {
  const theme = useTheme();
  const { authState, unlock, retry } = useAuth();
  if (authState === "locked") return <AuthGate onUnlocked={unlock}/>;
  if (authState === "offline") return <Unavailable retry={retry}/>;
  if (authState === "checking") return null;
  return <Console {...theme}/>;
}

createRoot(document.getElementById("root")!).render(
  <StrictMode><ErrorBoundary><App/></ErrorBoundary></StrictMode>,
);
