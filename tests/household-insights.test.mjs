import assert from "node:assert/strict";
import test from "node:test";
import { createServer } from "vite";

test("household read-only rankings and freshness", async (t) => {
  const vite = await createServer({
    configFile:false, appType:"custom", optimizeDeps:{ noDiscovery:true },
    server:{ middlewareMode:true, watch:null, hmr:false, ws:false },
  });
  t.after(() => vite.close());
  const m = await vite.ssrLoadModule("/src/features/household/insights.ts");
  const client = { id:"d1", name:"Tablet", mac:"02:00:00:00:00:01", addresses:["192.0.2.8"], status:"online" };
  const conflict = { ...client, id:"d2", conflict:true };
  const unknown = { ...client, id:"d3", status:"unknown" };
  const silent = { ...client, id:"d4" };
  const devices = [client,conflict,unknown,silent];
  const byId = new Map(devices.map((d) => [d.id,d]));
  await t.test("only fresh sources supply rankings", () => {
    const s = { id:"devices", status:"ok", sampledAt:1, expiresAt:9000 };
    assert.equal(m.available({sources:[s], time:8999},"devices"),true);
    assert.equal(m.available({sources:[s], time:8999, paused:true},"devices"),false);
    assert.equal(m.available({sources:[s], time:9000},"devices"),false);
    assert.equal(m.available({sources:[s], time:8999},"connections"),false);
    assert.equal(m.sourceState({...s,sampledAt:5002},1),"unknown");
    assert.equal(m.sourceState({...s,status:"denied"},9999),"denied");
  });
  await t.test("window average, bytes and measured daily deltas remain distinct", () => {
    const row = { id:"d1", windowMs:2000, upload:0, download:4, uploadBytes:0, downloadBytes:8,
      measuredUpload:10, measuredDownload:36, measuredMs:16000, flows:3 };
    assert.deepEqual(m.measured(row,"rate"),{upload:0,download:4,ms:2000});
    assert.deepEqual(m.measured(row,"window"),{upload:0,download:8,ms:2000});
    assert.deepEqual(m.measured(row,"measured"),{upload:10,download:36,ms:16000});
    assert.deepEqual(m.measured({...row,measuredMs:0},"measured"),{});
    assert.deepEqual(m.measured({...row,windowMs:null},"rate"),{});
    assert.equal(m.measured({windowMs:2000,uploadBytes:4},"rate").upload,undefined);
    const traffic = [row, {...row,id:"d4",download:0}, {...row,id:"d2",download:800}, {...row,id:"d3",download:900}];
    assert.deepEqual(m.rankDevices(devices,traffic,"rate","total").map((r) => r.score),[4,0,undefined,undefined]);
    assert.deepEqual(m.rankDevices(devices,traffic,"rate","download",true).map((r) => r.score),[0,4,undefined,undefined]);
    assert.deepEqual(m.rankDevices(devices,traffic,"measured","total").map((r) => r.score),[46,46,undefined,undefined]);
    assert.deepEqual(m.rankDevices(devices,traffic,"window","flows").map((r) => r.score),[3,3,undefined,undefined]);
  });
  await t.test("wireless selection and weak signal boundary", () => {
    const ap = { ...client, apId:"a", ap:"Main", ssid:"House", band:"5 GHz" };
    const rows = [...devices, ap, {...ap,rssi:-65}, {...ap,rssi:-66}, {...ap,rssi:-83}, {...ap,rssi:0}];
    assert.deepEqual(m.wirelessRows(rows,"a","hoUSE","5 GHz",true).map((d) => d.rssi),[-83,-66]);
    assert.equal(m.wirelessRows(rows,"a","","2.4 GHz",false).length,0);
    assert.equal(m.wirelessRows(rows,"b","","",false).length,0);
    assert.equal(m.wirelessRows(rows,"","02:00","","").length,5);
    assert.equal(m.deviceMatches(client,"192.0.2.8"),true);
  });
  await t.test("actual proxy exits ignore groups and non-proxy connections", () => {
    const flow = { kind:"proxy", chain:["A","choice"], upload:4, download:8, deviceId:"d1", sourceIp:"192.0.2.8" };
    const rows = [flow,{...flow,chain:["B","choice"],upload:30,download:0},{...flow,deviceId:undefined},
      {...flow,kind:"reject"},{...flow,kind:"unknown"},{...flow,kind:"direct"},{...flow,chain:[]}];
    const rank = m.groupFlows(rows,byId,"exit");
    assert.equal(rank.omitted,4);
    assert.deepEqual(rank.ranked.map((r) => [r.name,r.count,r.upload,r.download]),[["B",1,30,0],["A",2,8,16]]);
    assert.equal(m.groupFlows(rows,byId,"exit","count").ranked[0].name,"A");
    assert.equal(m.groupFlows(rows,byId,"exit","download").ranked[0].name,"A");
    const result = m.groupFlows([flow, {...flow,deviceId:undefined}, {...flow,deviceId:"d2"},
      {...flow,deviceId:"d3"}, {...flow,download:undefined},flow],byId,"device");
    assert.equal(result.omitted,3);
    assert.equal(result.ranked[0].count,3);
    assert.equal(result.ranked[0].download,undefined);
    assert.equal(result.ranked[0].upload,12);
  });
  await t.test("available volume capacity and explicit state classes", () => {
    assert.deepEqual(m.volumeUsage({used:0,total:10}),{free:10,percent:0});
    assert.deepEqual(m.volumeUsage({used:1,total:3}),{free:2,percent:33.3});
    for (const v of [{total:3},{used:10,total:9},{used:0,total:0},{used:-1,total:2}])
      assert.deepEqual(m.volumeUsage(v),{});
    assert.equal(m.condition("healthy"),"ok");
    assert.equal(m.condition("unhealthy"),"bad");
    assert.equal(m.condition("paused"),"other");
    assert.equal(m.condition(undefined),"other");
  });
});
