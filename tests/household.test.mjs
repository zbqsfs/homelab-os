import assert from "node:assert/strict";
import test from "node:test";
import { createServer } from "vite";

test("read-only household projection", async (t) => {
  const vite = await createServer({
    configFile: false, appType: "custom", optimizeDeps: { noDiscovery: true },
    server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  });
  t.after(() => vite.close());
  const model = await vite.ssrLoadModule("/src/features/household/model.ts");
  await t.test("partial source failures retain an empty state, not fabricated readings", () => {
    assert.throws(() => model.normalizeReading({ time: NaN }));
    const sample = model.normalizeReading({
      time: Date.UTC(2026, 0, 1), sources: [], wan: {}, view: { devices: null }, hours: null,
    });
    assert.deepEqual(sample.view.devices, []);
    assert.deepEqual(sample.view.proxy.connections, []);
    assert.deepEqual(sample.hours, []);
    assert.equal(sample.wan.download, undefined);
  });
  await t.test("only a resolved device id can identify an actual connection", () => {
    const view = { proxy: { connections: [
      { sourceIp: "192.0.2.10", kind: "direct" },
      { sourceIp: "192.0.2.10", kind: "proxy", deviceId: "d" },
      { kind: "proxy", deviceId: "d" },
      { kind: "reject", deviceId: "d" },
    ] } };
    assert.deepEqual(model.clientPaths(view,"d"), ["proxy", "reject"]);
    assert.deepEqual(model.clientPaths(view,"192.0.2.10"), []);
  });
  await t.test("sample windows preserve zeros, gaps and cross-midnight totals in UTC+8", () => {
    const time = Date.UTC(2026, 0, 1, 16);
    const first = { time: time - 2000, upload: 0 };
    const last = { time, download: 1 };
    assert.deepEqual(model.sampleSeries(time,[first,last],4), [undefined,first,undefined,last]);
    const hour = 3600000;
    const rows = [
      { time: time - 25*hour, upload: 1, download: 0 },
      { time: time - 2*hour, upload: 2, download: 1 },
      { time, upload: 3, download: 2 },
      { time: time + hour, upload: 4, download: 3 },
    ];
    assert.deepEqual(model.hourlySeries(time,rows).slice(-3), [rows[1],undefined,rows[2]]);
    assert.deepEqual(model.dailySeries(time+hour,rows), [
      { time: time - 48*hour, upload: 1, download: 0 },
      { time: time - 24*hour, upload: 2, download: 1 },
      { time, upload: 7, download: 5 },
    ]);
    assert.equal(model.dailySeries(time,rows)[2].upload, 3);
    assert.deepEqual(model.dailySeries(time,[rows[0],rows[2]])[1],undefined);
  });
  await t.test("external entry points reject embedded secrets and unsupported URLs", () => {
    for (const bad of ["javascript:alert(1)", "http://lab.invalid", "https://name@lab.invalid",
      "https://lab.invalid/#id", "https://lab.invalid/?key=v", "https:///bad", "https://lab.invalid/foo bar"]) {
      assert.equal(model.safeEntry(bad), undefined);
    }
    assert.equal(model.safeEntry("https://lab.invalid:8443/native"), "https://lab.invalid:8443/native");
  });
});
