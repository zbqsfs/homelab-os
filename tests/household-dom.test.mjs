import test from "node:test";
import assert from "node:assert/strict";
import { Window } from "happy-dom";
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { createServer } from "vite";

test("household read-only views with synthetic readings", async (t) => {
  const win = new Window({ url:"https://example.invalid/", settings:{
    disableJavaScriptEvaluation:true, disableJavaScriptFileLoading:true, disableCSSFileLoading:true, disableIframePageLoading:true,
  } });
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  globalThis.window = win;
  for (const key of ["document","HTMLElement","Node","Event","KeyboardEvent","MouseEvent","ResizeObserver"]) globalThis[key] = win[key];
  globalThis.requestAnimationFrame = (cb) => setTimeout(() => cb(Date.now()),0);
  globalThis.cancelAnimationFrame = (id) => clearTimeout(id);
  const vite = await createServer({
    configFile:false, appType:"custom", optimizeDeps:{ noDiscovery:true }, esbuild:{ jsx:"automatic" },
    server:{ middlewareMode:true, watch:null, hmr:false, ws:false },
  });
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  t.after(async () => {
    await act(async () => root.unmount());
    await vite.close();
    await win.happyDOM.close();
  });
  const load = (name) => vite.ssrLoadModule("/src/features/household/" + name);
  const { normalizeReading } = await load("model.ts");
  const { Household } = await load("ui.tsx");
  const { Devices, Wifi } = await load("Network.tsx");
  const { Connections } = await load("Proxy.tsx");
  const { Sources } = await load("Settings.tsx");
  const { Services, Containers, Storage, Hosts } = await load("Infrastructure.tsx");
  const time = Date.UTC(2026,0,1);
  const data = normalizeReading({
    time, wan:{}, sources:[
      ...["devices","ac","connections","nav","status","nas","wan"].map((id) => ({id,status:"ok",sampledAt:time-1000,expiresAt:time+5000})),
      {id:"ha",status:"unavailable",reason:"invalid",mode:"signed"},
      {id:"proxies",status:"unavailable",reason:"private-reason"},
      {id:"pve",status:"unconfigured"},
    ],
    view:{
      devices:[
        {id:"one",name:"Tablet",status:"online",ap:"AP",apId:"a",band:"5 GHz",rssi:-65},
        {id:"two",name:"Watch",status:"online",ap:"AP",apId:"a",band:"2.4 GHz",rssi:-80},
      ],
      aps:[{id:"a",name:"AP",status:"online"}],
      services:[{id:"s",name:"Photos",status:"up"},{id:"z",name:"Disk",status:"down"}],
      containers:[{id:"c",name:"Media",status:"running",health:"unhealthy"},{id:"t",name:"Files",status:"running",health:"healthy"}],
      volumes:[{id:"v",kind:"volume",name:"Volume",used:10,total:40}],
      nodes:[{id:"node",kind:"vm",name:"Office",status:"running"}],
      proxy:{connections:[
        {id:"1",kind:"proxy",deviceId:"one",chain:["West","Manual"],upload:3,download:7},
        {id:"2",kind:"proxy",deviceId:"two",chain:["East","Manual"],upload:9,download:0},
        {id:"3",kind:"direct",chain:["DIRECT"],upload:99,download:99},
      ]},
    },
    traffic:[
      {id:"one",windowMs:2000,upload:1,download:2,uploadBytes:2,downloadBytes:4,measuredUpload:43,measuredDownload:99,measuredMs:18000},
      {id:"two",windowMs:2000,upload:4,download:5,uploadBytes:8,downloadBytes:10},
    ],
  });
  const render = async (page,reading=data) => act(async () => {
    root.render(createElement(Household.Provider,{value:{data:reading}},createElement(page)));
  });
  const rows = (selector) => [...container.querySelectorAll(selector)];
  const click = async (text) => {
    const button = rows("button").find((b) => b.textContent.trim() === text);
    assert.ok(button, "button " + text);
    await act(async () => button.click());
  };
  await t.test("device metrics and wireless filters", async () => {
    await render(Devices);
    assert.match(rows(".hh-device")[0].textContent,/Watch/);
    await click("窗口流量");
    assert.match(rows(".hh-device")[0].textContent,/10 B/);
    await click("今日已测");
    assert.match(rows(".hh-device")[0].textContent,/99 B/);
    assert.doesNotMatch(rows(".hh-device")[1].textContent,/0 B/);
    await render(Wifi);
    assert.equal(rows(".hh-device").length,2);
    await click("仅弱信号");
    assert.equal(rows(".hh-device").length,1);
    assert.match(rows(".hh-device")[0].textContent,/Watch/);
    await click("5 GHz");
    assert.equal(rows(".hh-device").length,0);
  });
  await t.test("proxy leaf, traffic order, attribution and unavailable snapshots", async () => {
    await render(Connections);
    assert.equal(rows(".hh-flow").length,3);
    await click("代理出口");
    assert.equal(rows(".hh-rank").length,2);
    assert.match(rows(".hh-rank")[0].textContent,/West/);
    await click("上传");
    assert.match(rows(".hh-rank")[0].textContent,/East/);
    await click("活跃终端");
    assert.equal(rows(".hh-rank").length,2);
    await render(Connections,{...data,paused:true});
    assert.equal(rows(".hh-rank").length,0);
  });
  await t.test("services, containers, storage, virtual machines and source checks", async () => {
    await render(Services);
    await click("异常");
    assert.equal(rows(".hh-service").length,1);
    assert.match(rows(".hh-service")[0].textContent,/Disk/);
    await render(Containers);
    await click("异常");
    assert.equal(rows(".hh-container").length,1);
    assert.match(rows(".hh-container")[0].textContent,/Media/);
    await render(Storage);
    assert.match(container.textContent,/30 B/);
    assert.match(container.textContent,/25%/);
    await render(Hosts);
    assert.match(container.textContent,/Office/);
    await render(Sources);
    assert.equal(rows(".hh-source").length,data.sources.length);
    assert.doesNotMatch(container.textContent,/private-reason/);
    await click("待检查");
    assert.equal(rows(".hh-source").length,2);
    assert.match(container.textContent,/签名和格式/);
    await click("未接入");
    assert.equal(rows(".hh-source").length,1);
  });
});
