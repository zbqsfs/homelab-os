import { useLayoutEffect, useMemo, useRef, useState } from "react";
import { tr } from "../../i18n";
import { IconMinus, IconPlus } from "../../components/v5/KubaiIcons";
import { CapsuleSeg } from "../../components/v5/UniFiPrimitives";
import type { SiteNode, View } from "./model";
import { Empty, NodeImage, Panel, Provenance, State, useHome } from "./ui";

type Slot = { x: number; y: number; node: SiteNode };
type Extent = { w: number; h: number };
const clamp = (n: number) => Math.max(0.5, Math.min(n, 2));

function layout(view: View, mode: string, size: Extent) {
  const nodes = view.nodes.filter((n) => {
    if (mode === "apps") return ["host","vm","container","service"].includes(n.kind);
    return !["service","container"].includes(n.kind) && (mode === "clients" || n.kind !== "device");
  });
  const ids = new Set(nodes.map((n) => n.id));
  const edges = view.edges.filter((e) => ids.has(e.from) && ids.has(e.to));
  const byId = new Map(nodes.map((n) => [n.id,n]));
  const children = new Map<string,string[]>();
  const parents = new Map<string,number>();
  for (const {from,to} of edges) {
    if (!children.has(from)) children.set(from,[]);
    children.get(from)!.push(to);
    parents.set(to,(parents.get(to) ?? 0) + 1);
  }
  const seen = new Set<string>();
  const columns: SiteNode[][] = [];
  let level = nodes.filter((n) => !parents.has(n.id));
  while (level.length) {
    // Keep parents of the same child together (e.g. switch and controller).
    const group = new Map<string,number>();
    const rank = new Map<string,number>();
    level.forEach((n,i) => {
      let pos = i;
      for (const id of children.get(n.id) ?? []) {
        if (!group.has(id)) group.set(id,i);
        pos = Math.min(pos,group.get(id)!);
      }
      rank.set(n.id,pos);
    });
    level.sort((a,b) => rank.get(a.id)! - rank.get(b.id)!);
    columns.push(level);
    const next = [];
    for (const n of level) {
      seen.add(n.id);
      for (const child of children.get(n.id) ?? []) {
        parents.set(child,parents.get(child)! - 1);
        if (!parents.get(child)) next.push(byId.get(child)!);
      }
    }
    level = next;
  }
  // A malformed cycle must not hang the renderer or hide affected nodes.
  if (seen.size < nodes.length) columns.push(nodes.filter((n) => !seen.has(n.id)));
  const rows = Math.max(...columns.map((c) => c.length), 1);
  const cell = {
    w: Math.max(152,Math.min(340,Math.floor(size.w / Math.max(1,columns.length)))),
    h: Math.max(78,Math.min(116,Math.floor(size.h / rows))),
  };
  const slots = new Map<string,Slot>();
  columns.forEach((col,i) => col.forEach((node,j) => slots.set(node.id, {
    node, x:(i + .5) * cell.w, y:(j + .5) * (rows / col.length) * cell.h,
  })));
  // A single leaf in its own column aligns to its incoming edges.
  for (const col of columns) {
    if (col.length !== 1) continue;
    const slot = slots.get(col[0].id)!;
    const from = edges.filter((e) => e.to === slot.node.id);
    if (from.length) slot.y = from.reduce((n,e) => n + slots.get(e.from)!.y,0) / from.length;
  }
  return { slots, edges, w:columns.length * cell.w, h:rows * cell.h };
}

function Graph({ mode }: { mode: string }) {
  const { data: { view }, open } = useHome();
  const [size, resize] = useState({w:0,h:0});
  const { slots, edges, w, h } = useMemo(() => layout(view, mode, size), [view, mode, size]);
  const canvas = useRef<HTMLDivElement>(null);
  const [zoom, setZoom] = useState(1);
  const last = useRef(0);
  useLayoutEffect(() => {
    const target = canvas.current;
    if (!target) return;
    const distance = (t: TouchList) => Math.hypot(t[0].clientX - t[1].clientX,t[0].clientY - t[1].clientY);
    function start(e: TouchEvent) {
      last.current = e.touches.length === 2 ? distance(e.touches) : 0;
    }
    function move(e: TouchEvent) {
      if (e.touches.length !== 2 || !last.current) return;
      e.preventDefault();
      const d = distance(e.touches);
      const factor = d / last.current;
      last.current = d;
      setZoom((n) => clamp(n * factor));
    }
    const observer = new ResizeObserver(([{contentRect}]) => resize({w:contentRect.width,h:contentRect.height}));
    observer.observe(target);
    target.addEventListener("touchstart",start,{passive:true});
    target.addEventListener("touchmove",move,{passive:false});
    return () => {
      observer.disconnect();
      target.removeEventListener("touchstart",start);
      target.removeEventListener("touchmove",move);
    };
  }, []);
  return <>
    <div className="hh-canvas" ref={canvas} tabIndex={0}>
      {!slots.size ? <Empty>{tr("尚无拓扑数据")}</Empty> : <div style={{width:w * zoom,height:h * zoom}}>
        <div className="hh-map" style={{width:w,height:h,transform:"scale(" + zoom + ")"}}>
          <svg width={w} height={h} aria-hidden="true">
            {edges.map((e,i) => {
              const a = slots.get(e.from)!;
              const b = slots.get(e.to)!;
              const mid = (a.x + b.x) / 2;
              return <path key={i} d={["M",a.x+58,a.y,"C",mid,a.y,mid,b.y,b.x-58,b.y].join(" ")}
                strokeWidth={1.5} stroke={e.basis === "observed" ? "var(--u5-blue)" : "var(--u5-ink-3)"}
                fill="none" strokeDasharray={e.basis === "declared" ? "5 4" : e.basis === "inferred" ? "1 4" : undefined}/>;
            })}
          </svg>
          {Array.from(slots.values(), ({node,x,y}) => <button key={node.id} className="hh-node"
            onClick={() => open(node.id)} style={{left:x,top:y}} title={node.name}>
            <NodeImage node={node}/><strong>{node.name}</strong><State value={node.status}/>
          </button>)}
        </div>
      </div>}
    </div>
    <div className="hh-toolbar hh-legend">
      <span><i/>{tr("实测")}</span><span><i/>{tr("手填")}</span><span><i/>{tr("推断")}</span>
      <div className="hh-actions">
        <button className="u5-btn u5-btn-icon u5-btn-secondary" onClick={() => setZoom(clamp(zoom - .2))}
          aria-label={tr("缩小")}><IconMinus size={16}/></button>
        <button className="u5-btn u5-btn-ghost" onClick={() => setZoom(1)}>{Math.round(zoom*100)}%</button>
        <button className="u5-btn u5-btn-icon u5-btn-secondary" onClick={() => setZoom(clamp(zoom + .2))}
          aria-label={tr("放大")}><IconPlus size={16}/></button>
      </div>
    </div>
  </>;
}

export function Topology() {
  const [mode, choose] = useState("infra");
  return <>
    <Panel title={tr("拓扑")} tools={<CapsuleSeg value={mode} onChange={choose} options={[
      {id:"infra",label:tr("设施")},{id:"clients",label:tr("终端")},{id:"apps",label:tr("服务")},
    ]}/>}>
      <Graph mode={mode} key={mode}/>
    </Panel>
    <Provenance ids={["pve","nas","ips","ac","nav"]} links={["pve","dsm","homeport"]}/>
  </>;
}
