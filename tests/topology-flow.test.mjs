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

test("physical cascade topology roots at primary router, deduplicates switches/hypervisors, pins selfGateway, and keeps unknown wired devices", () => {
  const mkClient = (i, extra) => ({
    id: `c-${i}`, name: `Device-${i}`, hostname: `dev-${i}`, model: "", mac: `02:00:00:00:00:${String(i).padStart(2, "0")}`,
    ip: `192.0.2.${i}`, fixedIp: false, localDns: "--", zone: "internal", kind: "pc-tower", online: true,
    historyRx: [], policy: "rule", topApps: [], blockedAdsToday: 0, ...extra,
  });
  const apNodes = [{
    id: "ap-main", name: "Primary-Router", model: "Router-AX", location: "", ip: "192.0.2.1", mac: "02:00:00:00:01:01",
    backhaul: "ETH", channel5g: "CH 44 / 80 MHz", channel24g: "CH 8 / 20 MHz", clients5g: 3, clients24g: 9, clientsIot: 0, clientsWired: 0, online: true,
  }];
  const topologyLayout = {
    primaryRouter: { id: "primary-router", apNodeId: "ap-main", name: "Primary-Router", ip: "192.0.2.1", mac: "02:00:00:00:01:01", channel5g: "CH 44 / 80 MHz", channel24g: "CH 8 / 20 MHz", online: true },
    switches: [
      { id: "sw-1", name: "Switch-L1", ip: "192.0.2.20", mac: "02:00:00:00:01:10", uplink: "primary-router", uplinkPortLabel: "2.5GbE", online: true },
      { id: "sw-2", name: "Switch-L2", ip: "192.0.2.21", mac: "02:00:00:00:01:11", uplink: "sw-1", online: false },
    ],
    virtualizationHosts: [
      {
        id: "hv-1", name: "Hypervisor-1", ip: "192.0.2.30", mac: "02:00:00:00:01:20", uplink: "sw-2", online: true,
        members: [
          { name: "Side-GW", ip: "192.0.2.102", mac: "02:00:00:00:01:99", selfGateway: true, online: true },
          ...Array.from({ length: 5 }, (_, i) => ({ name: `VM-${i + 1}`, ip: `192.0.2.${40 + i}`, mac: `02:00:00:00:02:${String(i).padStart(2, "0")}`, role: "server", online: true })),
        ],
      },
    ],
    wiredAttachments: [
      { ip: "192.0.2.50", mac: "02:00:00:00:03:50", uplink: "primary-router", portLabel: "1GbE" },
    ],
    defaultWiredUplink: "sw-2",
  };
  const clients = [
    mkClient(1, { ip: "192.0.2.1", mac: "02:00:00:00:01:01", name: "Primary-Router", band: "wired", uplinkNodeId: "router" }),
    mkClient(20, { ip: "192.0.2.20", mac: "02:00:00:00:01:10", name: "Switch-L1", role: "switch", band: "wired", uplinkNodeId: "router" }),
    mkClient(21, { ip: "192.0.2.21", mac: "02:00:00:00:01:11", name: "Switch-L2", role: "switch", band: "wired", uplinkNodeId: "router" }),
    mkClient(30, { ip: "192.0.2.30", mac: "02:00:00:00:01:20", name: "Hypervisor-1", role: "hypervisor", band: "wired", uplinkNodeId: "router" }),
    ...Array.from({ length: 5 }, (_, i) => mkClient(40 + i, { ip: `192.0.2.${40 + i}`, mac: `02:00:00:00:02:${String(i).padStart(2, "0")}`, name: `VM-${i + 1}`, role: "server", band: "wired", uplinkNodeId: "router" })),
    mkClient(50, { ip: "192.0.2.50", mac: "02:00:00:00:03:50", name: "Direct-Box", band: "wired", uplinkNodeId: "router" }),
    mkClient(60, { ip: "192.0.2.60", mac: "02:00:00:00:03:60", name: "Workstation-A", band: "wired", uplinkNodeId: "router" }),
    mkClient(61, { ip: "192.0.2.61", mac: "02:00:00:00:03:61", name: "Unknown-Wired", band: "wired", uplinkNodeId: "router" }),
    ...Array.from({ length: 3 }, (_, i) => mkClient(70 + i, { name: `Phone-${i}`, kind: "iphone", band: "5g", uplinkNodeId: "ap-main", signalDbm: -55 })),
    ...Array.from({ length: 9 }, (_, i) => mkClient(80 + i, { name: `Sensor-${i}`, kind: "smart-plug", band: "2.4g", uplinkNodeId: "ap-main", signalDbm: -50 })),
  ];
  const filtered = types.filterTopologyClients(clients, {
    showOnline: true, showOffline: false, onlyActiveRate: false, uplinkFilter: "all", bandFilter: "all", query: "", apNodes, topologyLayout,
  });
  for (const excluded of ["192.0.2.1", "192.0.2.20", "192.0.2.21", "192.0.2.30"]) {
    assert.equal(filtered.some((c) => c.ip === excluded), false, `${excluded} backbone node must be deduplicated`);
  }
  const snap = {
    router: { host: "Side-GW", gatewayIp: "192.0.2.102", model: "Virtual Gateway", virtualized: true, wan1DownMbps: 12.5, wan1UpMbps: 3.2 },
    mihomo: { online: true, mode: "rule" },
    apNodes,
    topologyLayout,
    clients,
    wanOnline: true,
  };
  const { livingGroups, wiredDirect, bedroomClients } = types.groupTopologyClients(filtered, "link");
  const graph = builders.buildHorizontalGraph({
    snap, groupBy: "link", livingGroups, wiredDirect, bedroomClients, onlineCount: filtered.length,
    collapsed: types.DESKTOP_COLLAPSED_DEFAULT, narrow: false, orientation: "horizontal",
  });
  assert.equal(graph.nodes.find((n) => n.id === "primary-router")?.title, "Primary-Router");
  const sw1 = graph.nodes.find((n) => n.id === "sw-1");
  const sw2 = graph.nodes.find((n) => n.id === "sw-2");
  assert.ok(sw1 && sw1.online === true && sw1.portLabel === "2.5GbE");
  assert.ok(sw2 && sw2.online === false, "offline switch must stay offline in rendered graph");

  const hvPod = graph.pods.find((p) => p.collapsibleKey === "vhost:hv-1");
  assert.ok(hvPod && hvPod.count === 6 && hvPod.cols === 3);
  const hvMembers = graph.nodes.filter((n) => n.podId === hvPod.id && n.kind !== "ssid");
  assert.equal(hvMembers[0].roleBadge, "当前旁路由");
  assert.equal(hvMembers[0].rxMbps, 12.5);
  assert.equal(hvMembers[0].txMbps, 3.2);

  const directPod = graph.pods.find((p) => p.collapsibleKey === "primary-direct");
  assert.ok(directPod && directPod.title.includes("1GbE") && directPod.count === 1);
  const swWiredPod = graph.pods.find((p) => p.collapsibleKey === "sw-wired:sw-2");
  assert.ok(swWiredPod && swWiredPod.count === 2, "unknown wired device must fall back into defaultWiredUplink switch pod");
  assert.ok(graph.canvasW <= 1620, `expected compact 16:9 canvasW <= 1620, got ${graph.canvasW}`);

  // Ensure tucked lower-left direct pod does not overlap any other pod.
  for (const other of graph.pods) {
    if (other.id === directPod.id) continue;
    const overlap =
      directPod.x < other.x + other.w &&
      directPod.x + directPod.w > other.x &&
      directPod.y < other.y + other.h &&
      directPod.y + directPod.h > other.y;
    assert.equal(overlap, false, `direct pod overlaps ${other.id}`);
  }
  assert.ok(graph.spotEdges.some((e) => e.from === "isp" && e.to === "primary-router"));
  assert.ok(graph.spotEdges.some((e) => e.from === "sw-1" && e.to === "sw-2"));
  assert.ok(graph.spotEdges.some((e) => e.from === "sw-2" && e.to === "pod-vhost:hv-1"));
});

test("opticalModem renders between WAN and primaryRouter with downlink label, explicit switch models, and zero overlaps", async () => {
  const adapter = await vite.ssrLoadModule("/src/engine/liveAdapter.ts");
  const mkClient = (i, extra) => ({
    id: `c-${i}`, name: `Device-${i}`, hostname: `dev-${i}`, model: "", mac: `02:00:00:00:00:${String(i).padStart(2, "0")}`,
    ip: `192.0.2.${i}`, fixedIp: false, localDns: "--", zone: "internal", kind: "pc-tower", online: true,
    historyRx: [], policy: "rule", topApps: [], blockedAdsToday: 0, ...extra,
  });
  const topologyLayout = {
    opticalModem: {
      id: "optical-modem", name: "Optical-Modem", model: "ONT-Bridge", ip: "198.51.100.1", mac: "02:00:00:00:01:00",
      probePort: 80, downlinkPortLabel: "1GbE PPPoE", online: true, probeStatus: "tcp_ok", latencyMs: 1.5,
    },
    primaryRouter: { id: "primary-router", apNodeId: "ap-main", name: "Primary-Router", model: "Router-AX", ip: "192.0.2.1", mac: "02:00:00:00:01:01", online: true },
    switches: [
      { id: "sw-1", name: "Switch-L1", model: "Switch-2008", ip: "192.0.2.2", mac: "02:00:00:00:01:10", uplink: "primary-router", uplinkPortLabel: "1GbE", online: true },
      { id: "sw-2", name: "Switch-L2", model: "Switch-106", ip: "192.0.2.3", mac: "02:00:00:00:01:11", uplink: "sw-1", online: true },
    ],
    virtualizationHosts: [
      {
        id: "hv-1", name: "Hypervisor-1", ip: "192.0.2.30", mac: "02:00:00:00:01:20", uplink: "sw-2", online: true,
        members: [
          { name: "Side-GW", ip: "192.0.2.102", mac: "02:00:00:00:01:99", selfGateway: true, online: true },
          ...Array.from({ length: 5 }, (_, i) => ({ name: `VM-${i + 1}`, ip: `192.0.2.${40 + i}`, mac: `02:00:00:00:02:${String(i).padStart(2, "0")}`, role: "server", online: true })),
        ],
      },
    ],
    wiredAttachments: [{ ip: "192.0.2.50", mac: "02:00:00:00:03:50", uplink: "primary-router", portLabel: "1GbE" }],
    defaultWiredUplink: "sw-2",
  };
  const merged = adapter.mergeLiveTelemetry(adapter.createLiveBaseSnapshot(), {
    mode: "live",
    timestamp: 3000,
    system: { host: "Side-GW", wanOnline: true },
    topologyLayout: {
      ...topologyLayout,
      opticalModem: { ...topologyLayout.opticalModem, online: false, probeStatus: "unreachable" },
    },
  });
  assert.equal(merged.topologyLayout?.opticalModem?.online, false, "normalizer must preserve real offline modem state");
  assert.equal(merged.topologyLayout?.opticalModem?.downlinkPortLabel, "1GbE PPPoE");

  const clients = [
    mkClient(1, { ip: "192.0.2.1", mac: "02:00:00:00:01:01", name: "Primary-Router", band: "wired", uplinkNodeId: "router" }),
    mkClient(2, { ip: "192.0.2.2", mac: "02:00:00:00:01:10", name: "Switch-L1", role: "switch", band: "wired", uplinkNodeId: "router" }),
    mkClient(3, { ip: "192.0.2.3", mac: "02:00:00:00:01:11", name: "Switch-L2", role: "switch", band: "wired", uplinkNodeId: "router" }),
    mkClient(30, { ip: "192.0.2.30", mac: "02:00:00:00:01:20", name: "Hypervisor-1", role: "hypervisor", band: "wired", uplinkNodeId: "router" }),
    ...Array.from({ length: 5 }, (_, i) => mkClient(40 + i, { ip: `192.0.2.${40 + i}`, mac: `02:00:00:00:02:${String(i).padStart(2, "0")}`, name: `VM-${i + 1}`, role: "server", band: "wired", uplinkNodeId: "router" })),
    mkClient(50, { ip: "192.0.2.50", mac: "02:00:00:00:03:50", name: "Direct-Box", band: "wired", uplinkNodeId: "router" }),
    mkClient(60, { ip: "192.0.2.60", mac: "02:00:00:00:03:60", name: "Workstation-A", band: "wired", uplinkNodeId: "router" }),
    ...Array.from({ length: 6 }, (_, i) => mkClient(80 + i, { name: `Sensor-${i}`, kind: "smart-plug", band: "2.4g", uplinkNodeId: "ap-main", signalDbm: -50 })),
  ];
  const apNodes = [{
    id: "ap-main", name: "Primary-Router", model: "Router-AX", location: "", ip: "192.0.2.1", mac: "02:00:00:00:01:01",
    backhaul: "ETH", channel5g: "CH 44 / 80 MHz", channel24g: "CH 8 / 20 MHz", clients5g: 0, clients24g: 6, clientsIot: 0, clientsWired: 0, online: true,
  }];
  const filtered = types.filterTopologyClients(clients, {
    showOnline: true, showOffline: false, onlyActiveRate: false, uplinkFilter: "all", bandFilter: "all", query: "", apNodes, topologyLayout,
  });
  const snap = {
    router: { host: "Side-GW", gatewayIp: "192.0.2.102", model: "Virtual Gateway", virtualized: true, wan1DownMbps: 20, wan1UpMbps: 5 },
    mihomo: { online: true, mode: "rule" },
    apNodes, topologyLayout, clients, wanOnline: true,
  };
  const { livingGroups, wiredDirect, bedroomClients } = types.groupTopologyClients(filtered, "link");
  const hGraph = builders.buildHorizontalGraph({
    snap, groupBy: "link", livingGroups, wiredDirect, bedroomClients, onlineCount: filtered.length,
    collapsed: types.DESKTOP_COLLAPSED_DEFAULT, narrow: false, orientation: "horizontal",
  });
  const modem = hGraph.nodes.find((n) => n.id === "optical-modem");
  assert.ok(modem && modem.kind === "modem" && modem.model === "ONT-Bridge" && modem.subtitle === "198.51.100.1" && modem.online === true);
  assert.equal(hGraph.nodes.find((n) => n.id === "sw-1")?.model, "Switch-2008");
  assert.equal(hGraph.nodes.find((n) => n.id === "sw-2")?.model, "Switch-106");
  assert.ok(hGraph.edges.some((e) => e.from === "isp" && e.to === "optical-modem"));
  assert.ok(hGraph.edges.some((e) => e.from === "optical-modem" && e.to === "primary-router" && e.label === "1GbE PPPoE"));
  assert.ok(hGraph.canvasW <= 1620, `expected compact horizontal canvasW <= 1620 with opticalModem, got ${hGraph.canvasW}`);

  const backbone = hGraph.nodes.filter((n) => ["isp", "optical-modem", "primary-router", "sw-1", "sw-2"].includes(n.id));
  for (let i = 0; i < backbone.length; i++) {
    for (let j = i + 1; j < backbone.length; j++) {
      const a = backbone[i], b = backbone[j];
      const overlap =
        a.x - a.cardW / 2 < b.x + b.cardW / 2 &&
        a.x + a.cardW / 2 > b.x - b.cardW / 2 &&
        a.y - a.cardH / 2 < b.y + b.cardH / 2 &&
        a.y + a.cardH / 2 > b.y - b.cardH / 2;
      assert.equal(overlap, false, `backbone nodes ${a.id} and ${b.id} overlap`);
    }
  }

  const vGraph = builders.buildVerticalGraph({
    snap, groupBy: "link", livingGroups, wiredDirect, bedroomClients, onlineCount: filtered.length,
    collapsed: types.DESKTOP_COLLAPSED_DEFAULT, narrow: false, orientation: "vertical",
  });
  const vModem = vGraph.nodes.find((n) => n.id === "optical-modem");
  assert.ok(vModem && vModem.y > vGraph.nodes.find((n) => n.id === "isp").y && vModem.y < vGraph.nodes.find((n) => n.id === "primary-router").y);
});

test("topology side router roleBadge renders as compact icon badge with accessible title and aria-label", () => {
  for (const rel of ["src/features/topology/TopologyNodeOverlay.tsx", "src/components/observe/MobileCascadeTopology.tsx"]) {
    const code = read(rel);
    assert.match(code, /data-role-badge="side-router"/);
    assert.match(code, /title=\{(?:node|m)\.roleBadge\}/);
    assert.match(code, /aria-label=\{(?:node|m)\.roleBadge\}/);
    assert.doesNotMatch(code, />\s*\{(?:node|m)\.roleBadge\}\s*<\//);
  }
});
