import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";
import { createLiveBaseSnapshot, mergeLiveTelemetry } from "../src/engine/liveAdapter.ts";

test("desktop keeps its header, mobile keeps navigation, and scrolling stays native", async t => {
  const vite = await createServer({
    configFile: false, appType: "custom", optimizeDeps: { noDiscovery: true }, esbuild: { jsx: "automatic" },
    server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  });
  t.after(() => vite.close());
  const { UniFiShell } = await vite.ssrLoadModule("/src/components/v5/UniFiShell.tsx");
  const snap = createLiveBaseSnapshot();
  const home = renderToStaticMarkup(createElement(UniFiShell, {
    snap,
    activeModule: "overview",
    tabs: [{ id: "overview", label: "概览" }],
    activeTab: "overview",
    onSelectModule: () => {},
    onSelectTab: () => {},
    themePref: "light",
    onCycleTheme: () => {},
    onOpenSearch: () => {},
    children: "正文",
  }));
  assert.match(home, /class="u5-topbar /);
  assert.match(home, /class="u5-rail /);
  assert.doesNotMatch(home, /class="u5-m-dock-wrap /);
  assert.match(home, /aria-label="主导航"/);
  assert.match(home, /aria-label="模块页面"/);
  assert.doesNotMatch(home, /共享存储|\/drive|容器服务|\/docker|\/containers/);
  const railHtml = home.match(/<aside class="u5-rail[\s\S]*?<\/aside>/)?.[0] ?? "";
  assert.equal((railHtml.match(/class="u5-rail-btn/g) ?? []).length, 9);
  const css = readFileSync(new URL("../src/index.css", import.meta.url), "utf8");
  assert.match(css, /\*\s*\{\s*scrollbar-width: none/);
  assert.match(css, /\*::-webkit-scrollbar\s*\{\s*display: none/);
  assert.doesNotMatch(css, /body\s*\{[^}]*overflow-y:\s*hidden/);
});

test("client trends use distinct live samples from the same device and missing signal stays unknown", () => {
  const device = { mac: "02:00:00:00:00:01", ip: "192.168.0.8", hostname: "sample", online: true };
  const sample = (prev, timestamp, props) => mergeLiveTelemetry(prev, {
    timestamp, system: {}, ports: [], clients: [{ ...device, ...props }],
  });
  const one = sample(createLiveBaseSnapshot(), 1000, { rxMbps: 1 });
  assert.equal(one.clients[0].experiencePct, undefined);
  const two = sample(one, 3000, { rxMbps: 2, snr: 35 });
  assert.equal(two.clients[0].experiencePct, 100);
  assert.deepEqual(sample(two, 3000, { rxMbps: 2 }).clients[0].historyRx, [1, 2]);
  assert.deepEqual(sample(two, 5000, { online: false }).clients[0].historyRx, []);
  assert.deepEqual(sample(two, 5000, { mac: "02:00:00:00:00:02", rxMbps: 3 }).clients[0].historyRx, [3]);
});
