import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { createServer } from "vite";

let flow;
let stats;
let types;
let builders;
let vite;
test.before(async () => {
  vite = await createServer({
    configFile: false, appType: "custom", optimizeDeps: { noDiscovery: true }, esbuild: { jsx: "automatic" },
    server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  });
  flow = await vite.ssrLoadModule("/src/features/topology/flowTube.ts");
  types = await vite.ssrLoadModule("/src/features/topology/topologyTypes.ts");
  builders = await vite.ssrLoadModule("/src/features/topology/topologyBuilders.ts");
  stats = await vite.ssrLoadModule("/src/features/clients/latencyStats.ts");
});
test.after(() => vite.close());

const read = (p) => readFileSync(new URL(`../${p}`, import.meta.url), "utf8");
const edge = (from, to, x1, y1, x2, y2) => ({ id: `${from}-${to}`, from, to, x1, y1, x2, y2 });

test("topology tubes are evenly sampled and run on behind a device to its fork", () => {
  const [trunk, leaf] = flow.buildTubes([edge("isp", "gw", 0, 0, 100, 0), edge("gw", "tv", 160, 0, 400, 200)], false, 14);
  assert.equal(trunk.path.x.at(-1), 160);
  assert.equal(leaf.path.x.at(-1), 414);
  const gaps = Array.from({ length: leaf.path.count - 1 }, (_, i) =>
    Math.hypot(leaf.path.x[i + 1] - leaf.path.x[i], leaf.path.y[i + 1] - leaf.path.y[i]));
  assert.ok(Math.max(...gaps) - Math.min(...gaps) < 0.2);
});

test("tube width follows the rate, idle links have none, and both directions stay visible", () => {
  assert.equal(flow.tubeWidth(0), 0);
  const widths = [0.001, 0.1, 5, 500].map(flow.tubeWidth);
  assert.deepEqual([...widths].sort((a, b) => a - b), widths);
  assert.ok(widths[3] <= flow.TUBE_MAX_WIDTH);
  assert.equal(flow.uploadShare(1, 0), 0);
  assert.equal(flow.uploadShare(0, 1), 1);
  assert.equal(flow.uploadShare(100, 0.01), 0.15);
});

test("a very large tree keeps the particle count bounded", () => {
  const edges = Array.from({ length: 200 }, (_, i) => edge("gw", `c${i}`, 0, 0, 300, i * 90));
  const total = flow.particleCounts(flow.buildTubes(edges, false)).reduce((a, b) => a + b, 0);
  assert.ok(total <= flow.MAX_PARTICLES);
});

test("latency summary leaves lost packets out of the averages", () => {
  assert.deepEqual(stats.summarizeLatency([1, -1, 3, -1]), { received: 2, lossPct: 50, min: 1, avg: 2, max: 3 });
  assert.deepEqual(stats.summarizeLatency([]), { received: 0, lossPct: 0, min: 0, avg: 0, max: 0 });
});

test("the latency test and the topology controls stay reachable from the interface", () => {
  for (const shell of ["Desktop", "Mobile"]) assert.match(read(`src/features/clients/ClientDetail${shell}Shell.tsx`), /<LatencyTestButton/);
  assert.match(read("src/components/UniFiFlowTopology.tsx"), /<TopologyControls[^>]*onOrientationChange=\{setOrientation\}/);
});

test("wake-on-LAN is offered only for wired devices, once", () => {
  for (const shell of ["Desktop", "Mobile"]) assert.doesNotMatch(read(`src/features/clients/ClientDetail${shell}Shell.tsx`), /唤醒/);
  assert.match(read("src/components/control/DevicePauseControls.tsx"), /\{wired && \([\s\S]*网络唤醒/);
  assert.match(read("src/features/clients/ClientDetailView.tsx"), /wired=\{client\.band === "wired"\}/);
});

test("folded access points survive a reload and bad saved data falls back to the defaults", () => {
  const got = types.restoreCollapsed('{"ap:02:00:00:00:00:01":true,"cat-iot":false,"wired":"no"}');
  assert.equal(got["ap:02:00:00:00:00:01"], true);
  assert.equal(got["cat-iot"], false);
  assert.equal(got.wired, true);
  for (const bad of [null, "null", "{", "3"]) assert.deepEqual(types.restoreCollapsed(bad), types.COLLAPSED_DEFAULT);
});

test("turning the tree fits it whole, even right after a group was opened", () => {
  assert.match(read("src/components/UniFiFlowTopology.tsx"), /userPositioned\.current = false; anchor\.current = null; \}, \[orientation,/);
});

test("gateway title prefers host and virtual gateway label over splitting Virtual Gateway", () => {
  assert.equal(types.resolveGatewayTitle({ host: "Shadow-GW", model: "Virtual Gateway (QEMU/KVM)", virtualized: true }), "Shadow-GW");
  assert.equal(types.resolveGatewayTitle({ host: "", model: "Virtual Gateway (QEMU/KVM)", virtualized: true }), "虚拟网关");
  assert.equal(types.resolveGatewayTitle({ host: "localhost", model: "Router-X", virtualized: false }), "Router-X");
});

test("desktop topology renders multi-column pods without 1220px clipping and excludes duplicate AP clients", () => {
  const mkClient = (i, extra) => ({
    id: `c-${i}`, name: `Device-${i}`, hostname: `dev-${i}`, model: "", mac: `02:00:00:00:00:${String(i).padStart(2, "0")}`,
    ip: `192.0.2.${i}`, fixedIp: false, localDns: "--", zone: "internal", kind: "pc-tower", online: true,
    historyRx: [], policy: "rule", topApps: [], blockedAdsToday: 0, ...extra,
  });
  const apNodes = [{
    id: "ap-main", name: "Example AP", model: "Example-AX", location: "", ip: "192.0.2.2", mac: "02:00:00:00:01:01",
    backhaul: "ETH", channel5g: "CH 44 / 80 MHz", channel24g: "CH 8 / 20 MHz", clients5g: 4, clients24g: 9, clientsIot: 0, clientsWired: 0, online: true,
  }];
  const clients = [
    mkClient(2, { ip: "192.0.2.2", mac: "02:00:00:00:01:01", name: "Example AP", band: "wired", uplinkNodeId: "router" }),
    ...Array.from({ length: 6 }, (_, i) => mkClient(10 + i, { name: `Server-${i}`, role: "server", band: "wired", uplinkNodeId: "router" })),
    ...Array.from({ length: 4 }, (_, i) => mkClient(30 + i, { name: `Phone-${i}`, kind: "iphone", band: "5g", uplinkNodeId: "ap-main", signalDbm: -48 })),
    ...Array.from({ length: 9 }, (_, i) => mkClient(50 + i, { name: `IoT-${i}`, kind: "smart-plug", band: "2.4g", uplinkNodeId: "ap-main", signalDbm: -55 })),
  ];
  const filtered = types.filterTopologyClients(clients, {
    showOnline: true, showOffline: false, onlyActiveRate: false, uplinkFilter: "all", bandFilter: "all", query: "", apNodes,
  });
  assert.equal(filtered.some((c) => c.ip === "192.0.2.2"), false, "AP node must not duplicate as client card");
  const { livingGroups, wiredDirect, bedroomClients } = types.groupTopologyClients(filtered, "link");
  const graph = builders.buildHorizontalGraph({
    snap: { router: { host: "Shadow-GW", model: "Virtual Gateway (QEMU/KVM)", virtualized: true }, apNodes, clients, wanOnline: true },
    groupBy: "link", livingGroups, wiredDirect, bedroomClients, onlineCount: filtered.length,
    collapsed: types.DESKTOP_COLLAPSED_DEFAULT, narrow: false, orientation: "horizontal",
  });
  assert.equal(graph.nodes.find((n) => n.id === "gateway")?.title, "Shadow-GW");
  assert.ok(graph.canvasW > 1220, `expected full unclipped pod width > 1220, got ${graph.canvasW}`);
  assert.ok(graph.pods.some((p) => p.collapsibleKey === "router-infra" && p.cols === 3));
  const iotPod = graph.pods.find((p) => p.collapsibleKey === "band-24g");
  assert.ok(iotPod && iotPod.cols === 3);
  const iotLeafXs = new Set(graph.nodes.filter((n) => n.podId === iotPod.id && n.kind !== "ssid").map((n) => Math.round(n.x)));
  assert.equal(iotLeafXs.size, 3, "9-device 2.4G pod must arrange across 3 distinct X columns");
  assert.ok(graph.spotEdges.length > graph.edges.length, "spotlight edges must include pod members");
});
