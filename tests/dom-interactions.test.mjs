import test from "node:test";
import assert from "node:assert/strict";
import { Window } from "happy-dom";
import React, { Profiler, act, createElement, useState } from "react";
import { createRoot } from "react-dom/client";
import { createServer } from "vite";

globalThis.IS_REACT_ACT_ENVIRONMENT = true;

let vite;
let win;

function installDom() {
  win = new Window({ url: "http://192.0.2.1/" });
  globalThis.window = win;
  globalThis.document = win.document;
  globalThis.HTMLElement = win.HTMLElement;
  globalThis.Node = win.Node;
  globalThis.Event = win.Event;
  globalThis.KeyboardEvent = win.KeyboardEvent;
  globalThis.MouseEvent = win.MouseEvent;
  globalThis.CustomEvent = win.CustomEvent;
  globalThis.PopStateEvent = win.PopStateEvent;
  globalThis.ResizeObserver =
    win.ResizeObserver ??
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
  globalThis.requestAnimationFrame = (cb) => setTimeout(() => cb(Date.now()), 0);
  globalThis.cancelAnimationFrame = (id) => clearTimeout(id);
}

test.before(async () => {
  installDom();
  vite = await createServer({
    configFile: false,
    appType: "custom",
    optimizeDeps: { noDiscovery: true },
    esbuild: { jsx: "automatic" },
    server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  });
});

test.after(async () => {
  await vite.close();
  await win.happyDOM.close();
});

test("DOM01: Seg and UniFiSelect handle real clicks, ARIA selected state, and option selection", async () => {
  const { Seg, UniFiSelect } = await vite.ssrLoadModule("/src/components/v5/UniFiPrimitives.tsx");
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  function Harness() {
    const [tab, setTab] = useState("a");
    const [sel, setSel] = useState("one");
    return createElement(
      "div",
      null,
      createElement(Seg, {
        ariaLabel: "视图切换",
        value: tab,
        onChange: setTab,
        options: [
          { id: "a", label: "选项甲" },
          { id: "b", label: "选项乙" },
        ],
      }),
      createElement("span", { "data-testid": "tab-val" }, tab),
      createElement(UniFiSelect, {
        ariaLabel: "下拉菜单",
        value: sel,
        onChange: setSel,
        options: [
          { value: "one", label: "第一项" },
          { value: "two", label: "第二项" },
        ],
      }),
      createElement("span", { "data-testid": "sel-val" }, sel),
    );
  }

  await act(async () => {
    root.render(createElement(Harness));
  });

  const tabs = container.querySelectorAll('[role="tab"]');
  assert.equal(tabs.length, 2);
  assert.equal(tabs[0].getAttribute("aria-selected"), "true");
  assert.equal(tabs[1].getAttribute("aria-selected"), "false");

  await act(async () => {
    tabs[1].click();
  });
  assert.equal(container.querySelector('[data-testid="tab-val"]').textContent, "b");
  assert.equal(tabs[1].getAttribute("aria-selected"), "true");

  const trigger = container.querySelector('button[aria-haspopup="listbox"]');
  assert.ok(trigger);
  await act(async () => {
    trigger.click();
  });
  const options = document.body.querySelectorAll('[role="option"]');
  assert.equal(options.length, 2);
  await act(async () => {
    options[1].click();
  });
  assert.equal(container.querySelector('[data-testid="sel-val"]').textContent, "two");

  await act(async () => root.unmount());
  container.remove();
});

test("DOM02: CenteredModal opens, moves focus into dialog, and restores trigger focus on Escape close", async () => {
  const { CenteredModal } = await vite.ssrLoadModule("/src/components/v5/UniFiPrimitives.tsx");
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  function ModalHarness() {
    const [open, setOpen] = useState(false);
    return createElement(
      "div",
      null,
      createElement(
        "button",
        { type: "button", "data-testid": "open-btn", onClick: () => setOpen(true) },
        "打开弹窗",
      ),
      createElement(
        CenteredModal,
        { open, onClose: () => setOpen(false), ariaLabel: "确认弹窗" },
        createElement("div", { "data-testid": "modal-body" }, "弹窗正文"),
        createElement("button", { type: "button", "data-testid": "modal-inside-btn" }, "弹窗内按钮"),
      ),
      createElement("span", { "data-testid": "open-state" }, String(open)),
    );
  }

  await act(async () => {
    root.render(createElement(ModalHarness));
  });

  const triggerBtn = container.querySelector('[data-testid="open-btn"]');
  assert.ok(triggerBtn);
  triggerBtn.focus();
  assert.equal(document.activeElement, triggerBtn, "Trigger button should hold focus before modal opens");

  await act(async () => {
    triggerBtn.click();
  });
  const dialog = document.body.querySelector('[role="dialog"]');
  assert.ok(dialog);
  assert.ok(document.body.querySelector('[data-testid="modal-body"]'));
  assert.equal(dialog.contains(document.activeElement), true, "Focus must move into CenteredModal on open");

  await act(async () => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
  });
  assert.equal(container.querySelector('[data-testid="open-state"]').textContent, "false");
  assert.equal(document.body.querySelector('[data-testid="modal-body"]'), null);
  assert.equal(document.activeElement, triggerBtn, "Focus must restore to previously focused trigger on Escape close");

  await act(async () => root.unmount());
  container.remove();
});

test("DOM03: useTelemetrySlice isolates re-renders so unrelated telemetry ticks never re-render untouched slices", async (t) => {
  const { telemetryStore, useTelemetrySlice } = await vite.ssrLoadModule("/src/store/telemetryStore.ts");
  telemetryStore.resetForTests();

  let tempRenders = 0;
  let dockerRenders = 0;

  function TempMeter() {
    tempRenders += 1;
    const temp = useTelemetrySlice((s) => s.snap.router.tempC);
    return createElement("span", { "data-testid": "temp" }, temp ?? "—");
  }

  function DockerCount() {
    dockerRenders += 1;
    const count = useTelemetrySlice((s) => s.snap.docker.length);
    return createElement("span", { "data-testid": "docker" }, String(count));
  }

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  await act(async () => {
    root.render(createElement("div", null, createElement(TempMeter), createElement(DockerCount)));
  });
  assert.equal(tempRenders, 1);
  assert.equal(dockerRenders, 1);

  t.mock.method(globalThis, "fetch", async () =>
    Response.json({ timestamp: 2000, system: { wanOnline: true, tempC: 42 }, docker: [] }),
  );
  await act(async () => {
    await telemetryStore.refreshNow(false);
  });
  assert.equal(container.querySelector('[data-testid="temp"]').textContent, "42");
  assert.equal(tempRenders, 2);
  assert.equal(dockerRenders, 1);

  t.mock.method(globalThis, "fetch", async () =>
    Response.json({
      timestamp: 2002,
      system: { wanOnline: true, tempC: 42 },
      docker: [{ id: "c1", name: "caddy", image: "caddy:2", status: "running" }],
    }),
  );
  await act(async () => {
    await telemetryStore.refreshNow(false);
  });
  assert.equal(container.querySelector('[data-testid="docker"]').textContent, "1");
  assert.equal(tempRenders, 2);
  assert.equal(dockerRenders, 2);

  await act(async () => root.unmount());
  container.remove();
});

test("DOM04: Seg keyboard navigation (ArrowRight/ArrowLeft/Home/End) updates roving tabIndex and TabPanel linkage", async () => {
  const { Seg, TabPanel } = await vite.ssrLoadModule("/src/components/v5/UniFiPrimitives.tsx");
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  function TabsHarness() {
    const [tab, setTab] = useState("first");
    return createElement(
      "div",
      null,
      createElement(Seg, {
        ariaLabel: "三段切换",
        idPrefix: "demo-seg",
        value: tab,
        onChange: setTab,
        options: [
          { id: "first", label: "第一" },
          { id: "second", label: "第二" },
          { id: "third", label: "第三" },
        ],
      }),
      createElement(
        TabPanel,
        { idPrefix: "demo-seg", tabId: tab },
        createElement("span", { "data-testid": "panel-body" }, `panel:${tab}`),
      ),
    );
  }

  await act(async () => {
    root.render(createElement(TabsHarness));
  });

  const tabs = container.querySelectorAll('[role="tab"]');
  assert.equal(tabs[0].getAttribute("tabindex"), "0");
  assert.equal(tabs[1].getAttribute("tabindex"), "-1");
  assert.equal(tabs[0].getAttribute("aria-controls"), "demo-seg-panel-first");
  const panel = container.querySelector('[role="tabpanel"]');
  assert.equal(panel?.getAttribute("id"), "demo-seg-panel-first");
  assert.equal(panel?.getAttribute("aria-labelledby"), "demo-seg-tab-first");

  await act(async () => {
    tabs[0].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
  });
  assert.equal(container.querySelector('[data-testid="panel-body"]').textContent, "panel:second");
  assert.equal(tabs[1].getAttribute("tabindex"), "0");
  assert.equal(tabs[0].getAttribute("tabindex"), "-1");

  await act(async () => {
    tabs[1].dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
  });
  assert.equal(container.querySelector('[data-testid="panel-body"]').textContent, "panel:third");

  await act(async () => {
    tabs[2].dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true }));
  });
  assert.equal(container.querySelector('[data-testid="panel-body"]').textContent, "panel:first");

  await act(async () => root.unmount());
  container.remove();
});

test("DOM05: React.Profiler proves DockerV5 and storage slices have 0 extra commits across 20 unrelated/identical telemetry ticks", async (t) => {
  const { telemetryStore, useTelemetrySlice } = await vite.ssrLoadModule("/src/store/telemetryStore.ts");
  const { DockerV5 } = await vite.ssrLoadModule("/src/components/v5/DockerDriveV5.tsx");
  telemetryStore.resetForTests();

  let dockerCommits = 0;
  let storageSubscriberRenders = 0;
  function StorageProbe() {
    storageSubscriberRenders += 1;
    const drives = useTelemetrySlice((s) => s.snap.storage);
    return createElement("span", { "data-testid": "drive-count" }, String(drives.length));
  }

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  const makePayload = (ts, rxMbps) => ({
    timestamp: ts,
    system: { wanOnline: true, tempC: 40 },
    clients: [{ id: "c1", name: "Phone", ip: "192.0.2.10", mac: "AA:BB:CC:DD:EE:01", online: true, rxMbps }],
    docker: [{ id: "dk1", name: "caddy", image: "caddy:2", status: "running", cpuPct: 1.2, memMb: 48 }],
    disks: [{ id: "nvme0", name: "NVMe", mountPoint: "/mnt/nvme", totalGb: 250, usedGb: 80 }],
  });

  let tickTs = 3000;
  let tickRx = 1.0;
  t.mock.method(globalThis, "fetch", async (url) => {
    const u = String(url);
    if (u.includes("/api/v1/telemetry")) return Response.json(makePayload(tickTs, tickRx));
    return Response.json({ ok: true, items: [], points: [] });
  });

  await act(async () => {
    await telemetryStore.refreshNow(true);
    root.render(
      createElement(
        "div",
        null,
        createElement(
          Profiler,
          {
            id: "docker-v5",
            onRender: () => {
              dockerCommits += 1;
            },
          },
          createElement(DockerV5, {}),
        ),
        createElement(StorageProbe),
      ),
    );
  });
  assert.ok(container.textContent.includes("caddy"));
  const baseDockerCommits = dockerCommits;
  const baseStorageRenders = storageSubscriberRenders;

  // 20 unrelated client-rate ticks with identical docker & disks arrays
  for (let i = 1; i <= 20; i++) {
    tickTs = 3000 + i * 2;
    tickRx = 1.0 + i * 0.5;
    await act(async () => {
      await telemetryStore.refreshNow(true);
    });
  }
  assert.equal(dockerCommits, baseDockerCommits, "DockerV5 must not re-commit on unrelated client ticks");
  assert.equal(storageSubscriberRenders, baseStorageRenders, "Storage slice must not re-render on identical disks");

  await act(async () => root.unmount());
  container.remove();
});

test("DOM06: ClientDetailView surfaces stale flowsFreshness banner instead of pretending frozen flows are live", async (t) => {
  t.mock.method(globalThis, "fetch", async () => Response.json({ ok: true, devices: [], groups: [], zones: [] }));
  const { ClientDetailView } = await vite.ssrLoadModule("/src/features/clients/ClientDetailView.tsx");
  const { createLiveBaseSnapshot } = await vite.ssrLoadModule("/src/engine/telemetryNormalize.ts");

  const snap = createLiveBaseSnapshot();
  const client = {
    id: "dev-1",
    name: "Test Laptop",
    ip: "192.0.2.20",
    mac: "AA:BB:CC:DD:EE:02",
    vendor: "Acme",
    kind: "laptop",
    online: true,
    band: "5g",
    wired: false,
    signalDbm: -52,
    txRateMbps: 866,
    rxMbps: 1.2,
    txMbps: 0.4,
    totalRxGb: 1.5,
    totalTxGb: 0.3,
    policy: "PROXY",
    fixedIp: false,
    blocked: false,
    activeConnections: 1,
    uptimeSec: 3600,
    historyRx: [1.0, 1.2],
    historyTx: [0.3, 0.4],
  };
  snap.clients = [client];
  snap.flowsFreshness = "stale";

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  const renderWithFreshness = async (flowsFreshness) => {
    const nextSnap = { ...snap, flowsFreshness };
    await act(async () => {
      root.render(
        createElement(ClientDetailView, {
          client,
          snap: nextSnap,
          compact: false,
          editingAlias: false,
          aliasFormSlot: null,
          detailPolicySlot: null,
          modalTab: "flows",
          tpWindow: "1h",
          activeSeries: null,
          tp24hPts: [],
          recentLogs: [],
          recentDomains: [],
          scrubTs: null,
          onStartEditAlias: () => {},
          onCloseClient: () => {},
          onToggleFixedIp: () => {},
          onModalTabChange: () => {},
          onWindowChange: () => {},
          onScrubTsChange: () => {},
        }),
      );
    });
  };

  await renderWithFreshness("stale");
  assert.ok(container.textContent.includes("连接流快照已过期"), "Expected stale flows warning banner");

  await renderWithFreshness("live");
  assert.equal(container.textContent.includes("连接流快照已过期"), false, "Did not expect stale banner when live");

  await act(async () => root.unmount());
  container.remove();
});

test("DOM07: HomeFloorplan renders clean unconfigured state when no layout JSON exists and loads runtime layout cleanly", async (t) => {
  const { HomeFloorplan } = await vite.ssrLoadModule("/src/components/HomeFloorplan.tsx");
  const { createLiveBaseSnapshot } = await vite.ssrLoadModule("/src/engine/telemetryNormalize.ts");

  const snap = createLiveBaseSnapshot();
  snap.apNodes = [
    {
      id: "ap-a",
      name: "Alpha AP",
      model: "AP-1",
      location: "Zone A",
      ip: "192.0.2.2",
      mac: "AA:BB:CC:DD:EE:11",
      backhaul: "2.5G 有线",
      channel5g: "CH 44",
      channel24g: "CH 6",
      clients5g: 2,
      clients24g: 1,
      clientsIot: 0,
      clientsWired: 0,
      online: true,
    },
  ];

  // Case 1: 404 on /floorplan-layout.json -> must show unconfigured empty state, never fabricated rooms
  t.mock.method(globalThis, "fetch", async (url) => {
    const u = String(url);
    if (u.includes("floorplan-layout.json")) return new Response("not found", { status: 404 });
    return Response.json({ ok: true, pins: {}, surveys: [], sensors: [] });
  });

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  await act(async () => {
    root.render(createElement(HomeFloorplan, { snap, onSelectClient: () => {} }));
    await new Promise((r) => setTimeout(r, 20));
  });
  assert.ok(container.textContent.includes("未配置户型图"), "Expected unconfigured floorplan prompt");
  assert.ok(container.textContent.includes("导入户型配置"), "Expected import button");

  await act(async () => root.unmount());

  // Case 2: Runtime layout JSON returned -> renders configured room and dynamic AP name
  t.mock.method(globalThis, "fetch", async (url) => {
    const u = String(url);
    if (u.includes("floorplan-layout.json")) {
      return Response.json({
        version: 1,
        widthMm: 6000,
        heightMm: 4000,
        outline: [
          [0, 0],
          [6000, 0],
          [6000, 4000],
          [0, 4000],
        ],
        rooms: [
          {
            id: "zone-a",
            name: "Studio A",
            area: "24 m2",
            poly: [
              [0, 0],
              [6000, 0],
              [6000, 4000],
              [0, 4000],
            ],
            labelPos: [3000, 2000],
            probePos: [3000, 2000],
            tint: "living",
          },
        ],
        walls: [{ x1: 0, y1: 0, x2: 6000, y2: 0, kind: "exterior" }],
        defaultApPins: { "ap-a": { x: 2000, y: 2000 } },
      });
    }
    return Response.json({ ok: true, pins: {}, surveys: [], sensors: [] });
  });

  const root2 = createRoot(container);
  await act(async () => {
    root2.render(createElement(HomeFloorplan, { snap, onSelectClient: () => {} }));
    await new Promise((r) => setTimeout(r, 20));
  });
  assert.ok(container.textContent.includes("Studio A"), "Expected runtime-loaded room name");
  assert.ok(container.textContent.includes("Alpha AP"), "Expected dynamic AP name");

  await act(async () => root2.unmount());
  container.remove();
});

test("DOM08: Drive pending delete freezes {root, path} and cancels on popstate navigation (P0-01)", async (t) => {
  const { useDriveBrowser } = await vite.ssrLoadModule("/src/features/drive/useDriveBrowser.ts");
  t.mock.method(globalThis, "fetch", async (url) => {
    const u = String(url);
    if (u.includes("/api/v1/files/roots")) {
      return Response.json({
        ok: true,
        roots: [{ key: "nvme", label: "NVMe", path: "/mnt/nvme", available: true, writable: true }],
      });
    }
    if (u.includes("/api/v1/files/list")) {
      const parsed = new URL(u, "http://192.0.2.1");
      const dir = parsed.searchParams.get("path") || "/";
      return Response.json({
        ok: true,
        root: "nvme",
        path: dir,
        writable: true,
        entries: [{ name: "same.txt", path: dir === "/" ? "/same.txt" : `${dir}/same.txt`, isDir: false, size: 12 }],
      });
    }
    return Response.json({ ok: true });
  });

  let api = null;
  function Probe() {
    api = useDriveBrowser("nvme");
    return createElement("div", null, api.ui.action ? `${api.ui.action.kind}:${api.ui.action.path}` : "no-action");
  }

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  await act(async () => {
    root.render(createElement(Probe));
    await new Promise((r) => setTimeout(r, 30));
  });
  await act(async () => {
    api.navigateTo("nvme", "/sub");
    await new Promise((r) => setTimeout(r, 30));
  });
  await act(async () => {
    api.setAction({ kind: "delete", names: ["same.txt"] });
  });
  assert.equal(api.ui.action?.path, "/sub", "Action must freeze /sub");
  assert.equal(api.ui.action?.root, "nvme", "Action must freeze nvme root");

  // Browser back to / via popstate MUST cancel the pending delete dialog
  window.history.replaceState({ hlDrive: { root: "nvme", path: "/" } }, "", "/drive?root=nvme");
  await act(async () => {
    window.dispatchEvent(new PopStateEvent("popstate", { state: { hlDrive: { root: "nvme", path: "/" } } }));
    await new Promise((r) => setTimeout(r, 20));
  });
  assert.equal(api.ui.action, null, "Pending delete must be cleared on popstate back navigation");
  assert.equal(api.nav.currentPath, "/", "Current path must remain /");

  // Delayed async completion from /sub MUST NOT pull current path back from / to /sub
  await act(async () => {
    api.finishAction("已删除", false, { root: "nvme", path: "/sub" });
    await new Promise((r) => setTimeout(r, 20));
  });
  assert.equal(api.nav.currentPath, "/", "Stale finishAction must not pull user back to /sub");

  await act(async () => root.unmount());
  container.remove();
});

test("DOM09: Malformed telemetry payload skips invalid items and pollVisible recovers without halting (P0-02)", async (t) => {
  const { telemetryStore } = await vite.ssrLoadModule("/src/store/telemetryStore.ts");
  const { pollVisible } = await vite.ssrLoadModule("/src/engine/visiblePolling.ts");
  telemetryStore.resetForTests();

  // Part A: Malformed payload like {"system":{},"clients":[{}]} must NOT crash normalization
  t.mock.method(globalThis, "fetch", async () => Response.json({ system: {}, clients: [{}] }));
  await telemetryStore.refreshNow(true);
  assert.equal(telemetryStore.getState().liveReady, true);
  assert.equal(telemetryStore.getState().snap.clients.length, 0);

  // Part B: Even if a pollVisible callback throws synchronously/asynchronously, polling keeps running
  let calls = 0;
  const stop = pollVisible(
    async () => {
      calls += 1;
      if (calls === 1) throw new Error("synthetic parse crash");
    },
    () => {},
    15,
    true,
  );
  await new Promise((r) => setTimeout(r, 80));
  stop();
  assert.ok(calls >= 2, `Expected pollVisible to continue after throw, got calls=${calls}`);
});

test("DOM10: HomeFloorplan presence polling resumes state updates after hidden->visible cycle (P0-03)", async (t) => {
  const { HomeFloorplan } = await vite.ssrLoadModule("/src/components/HomeFloorplan.tsx");
  const { createLiveBaseSnapshot } = await vite.ssrLoadModule("/src/engine/telemetryNormalize.ts");

  let presenceSeq = 0;
  t.mock.method(globalThis, "fetch", async (url) => {
    const u = String(url);
    if (u.includes("floorplan-layout.json")) {
      return Response.json({
        version: 1,
        widthMm: 6000,
        heightMm: 4000,
        outline: [[0, 0], [6000, 0], [6000, 4000], [0, 4000]],
        rooms: [{ id: "zone-a", name: "Zone A", area: "24 m2", poly: [[0, 0], [6000, 0], [6000, 4000], [0, 4000]], labelPos: [3000, 2000], probePos: [3000, 2000], tint: "living" }],
        walls: [],
      });
    }
    if (u.includes("/api/v1/floorplan/presence")) {
      presenceSeq += 1;
      return Response.json({
        ok: true,
        updatedAt: 1700000000 + presenceSeq,
        sensors: [
          null,
          {
            id: "sensor.a",
            entityId: "sensor.a",
            name: presenceSeq >= 2 ? "RecoveredSensor" : "InitialSensor",
            roomId: "zone-a",
            occupied: true,
            changedAt: 1700000000,
          },
        ],
      });
    }
    return Response.json({ ok: true, pins: {}, surveys: [] });
  });

  const snap = createLiveBaseSnapshot();
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  await act(async () => {
    root.render(createElement(HomeFloorplan, { snap, onSelectClient: () => {} }));
    await new Promise((r) => setTimeout(r, 30));
  });
  assert.ok(container.textContent.includes("InitialSensor"), "Expected initial presence render");

  // Simulate background -> foreground visibility transition
  Object.defineProperty(document, "hidden", { configurable: true, get: () => true });
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange"));
    await new Promise((r) => setTimeout(r, 15));
  });
  Object.defineProperty(document, "hidden", { configurable: true, get: () => false });
  await act(async () => {
    document.dispatchEvent(new Event("visibilitychange"));
    await new Promise((r) => setTimeout(r, 35));
  });

  assert.ok(container.textContent.includes("RecoveredSensor"), "Presence updates MUST resume after foreground recovery");

  await act(async () => root.unmount());
  container.remove();
});

test("DOM11: OverviewV5 wrapped in ErrorBoundary survives malformed activeApps: [null] without fallback", async (t) => {
  t.mock.method(globalThis, "fetch", async () => Response.json({ ok: true, items: [], pings: [] }));
  const { OverviewV5 } = await vite.ssrLoadModule("/src/components/v5/OverviewV5.tsx");
  const { ErrorBoundary } = await vite.ssrLoadModule("/src/components/ErrorBoundary.tsx");
  const { createLiveBaseSnapshot } = await vite.ssrLoadModule("/src/engine/telemetryNormalize.ts");

  const snap = createLiveBaseSnapshot();
  snap.sampledAt = 1770000000000;
  snap.activeApps = { ts: 1770000000000, apps: [null] };

  const noop = () => {};
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  await act(async () => {
    root.render(
      createElement(
        ErrorBoundary,
        null,
        createElement(OverviewV5, {
          snap,
          onOpenClients: noop,
          onOpenClientDetail: noop,
          onOpenTopology: noop,
          onOpenFloorplan: noop,
          onOpenHardware: noop,
          onOpenRadio: noop,
          onOpenProxy: noop,
          onOpenSpeed: noop,
          onOpenDocker: noop,
          onOpenEvents: noop,
        }),
      ),
    );
    await new Promise((r) => setTimeout(r, 20));
  });

  assert.equal(container.textContent.includes("页面渲染异常"), false, "OverviewV5 must NOT trip ErrorBoundary on activeApps:[null]");

  await act(async () => root.unmount());
  container.remove();
});

test("DOM12: useDriveBrowser rejects stale loadDir(/a) after navigateTo(/b) and protects new mkdir action from old finishAction", async (t) => {
  const { useDriveBrowser } = await vite.ssrLoadModule("/src/features/drive/useDriveBrowser.ts");

  let resolveDirA;
  t.mock.method(globalThis, "fetch", async (url) => {
    const u = String(url);
    if (u.includes("/api/v1/files/roots")) {
      return Response.json({
        ok: true,
        roots: [{ id: "nvme", label: "NVMe", mountPoint: "/mnt/nvme", exists: true, readOnly: false }],
      });
    }
    if (u.includes("/api/v1/files/list")) {
      const parsed = new URL(u, "http://192.0.2.1");
      const dir = parsed.searchParams.get("path") || "/";
      if (dir === "/a") {
        return await new Promise((resolve) => {
          resolveDirA = () =>
            resolve(
              Response.json({
                ok: true,
                root: "nvme",
                path: "/a",
                readOnly: false,
                entries: [{ name: "stale-from-a.txt", path: "/a/stale-from-a.txt", isDir: false, size: 10 }],
              }),
            );
        });
      }
      return Response.json({
        ok: true,
        root: "nvme",
        path: dir,
        readOnly: false,
        entries: [{ name: dir === "/b" ? "fresh-from-b.txt" : "root.txt", path: `${dir === "/" ? "" : dir}/fresh.txt`, isDir: false, size: 20 }],
      });
    }
    return Response.json({ ok: true });
  });

  let api = null;
  function Probe() {
    api = useDriveBrowser("nvme");
    return createElement(
      "div",
      null,
      `${api.nav.currentPath}|${api.nav.entries.map((e) => e.name).join(",")}|${api.ui.action?.kind ?? "none"}`,
    );
  }

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  await act(async () => {
    root.render(createElement(Probe));
    await new Promise((r) => setTimeout(r, 20));
  });

  // Start slow loadDir("/a"), then immediately navigateTo("nvme", "/b") before /a resolves
  let slowLoadPromise;
  await act(async () => {
    api.navigateTo("nvme", "/a");
    await new Promise((r) => setTimeout(r, 15));
  });
  assert.equal(typeof resolveDirA, "function", "Expected /a request to be in-flight");

  await act(async () => {
    api.navigateTo("nvme", "/b");
    await new Promise((r) => setTimeout(r, 25));
  });
  assert.equal(api.nav.currentPath, "/b");
  assert.deepEqual(api.nav.entries.map((e) => e.name), ["fresh-from-b.txt"]);

  // Resolve stale /a response now — MUST NOT overwrite /b or its entries
  slowLoadPromise = resolveDirA();
  await act(async () => {
    await slowLoadPromise;
    await new Promise((r) => setTimeout(r, 25));
  });
  assert.equal(api.nav.currentPath, "/b", "Stale /a loadDir must not overwrite currentPath /b");
  assert.deepEqual(api.nav.entries.map((e) => e.name), ["fresh-from-b.txt"], "Stale /a entries must not overwrite /b entries");

  // Open delete action (old actionId), then replace with mkdir action (new actionId)
  let oldDeleteId;
  await act(async () => {
    oldDeleteId = api.setAction({ kind: "delete", names: ["fresh-from-b.txt"] });
  });
  await act(async () => {
    api.setAction({ kind: "mkdir", names: [] });
  });
  assert.equal(api.ui.action?.kind, "mkdir");

  // Delayed finishAction from old delete actionId MUST NOT close newly opened mkdir dialog
  await act(async () => {
    api.finishAction("旧删除已完成", false, { root: "nvme", path: "/b" }, oldDeleteId);
    await new Promise((r) => setTimeout(r, 20));
  });
  assert.equal(api.ui.action?.kind, "mkdir", "Delayed finishAction from old actionId must not close newly opened mkdir modal");

  await act(async () => root.unmount());
  container.remove();
});

test("DOM13: Drive readOnly refresh cancels open Delete dialog and DriveActionDialog(writable=false) blocks delete submission", async (t) => {
  const { useDriveBrowser } = await vite.ssrLoadModule("/src/features/drive/useDriveBrowser.ts");
  const { DriveActionDialog } = await vite.ssrLoadModule("/src/components/DriveActionDialog.tsx");

  let nextReadOnly = false;
  let deleteCalls = 0;
  t.mock.method(globalThis, "fetch", async (url) => {
    const u = String(url);
    if (u.includes("/api/v1/files/delete")) {
      deleteCalls += 1;
      return Response.json({ ok: true, deleted: 1 });
    }
    if (u.includes("/api/v1/files/roots")) {
      return Response.json({
        ok: true,
        roots: [{ id: "nvme", label: "NVMe", mountPoint: "/mnt/nvme", exists: true, readOnly: nextReadOnly }],
      });
    }
    if (u.includes("/api/v1/files/list")) {
      return Response.json({
        ok: true,
        root: "nvme",
        path: "/",
        readOnly: nextReadOnly,
        entries: [{ name: "a.txt", path: "/a.txt", isDir: false, size: 12 }],
      });
    }
    return Response.json({ ok: true });
  });

  let api = null;
  function Probe() {
    api = useDriveBrowser("nvme");
    return createElement("div", null, `${api.writable}|${api.ui.action?.kind ?? "none"}`);
  }

  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  await act(async () => {
    root.render(createElement(Probe));
    await new Promise((r) => setTimeout(r, 25));
  });
  assert.equal(api.writable, true);

  await act(async () => {
    api.setAction({ kind: "delete", names: ["a.txt"] });
  });
  assert.equal(api.ui.action?.kind, "delete");

  // Directory silently becomes readOnly on refresh -> open delete action must auto-close and isCurrentTarget must return false
  nextReadOnly = true;
  await act(async () => {
    await api.loadDir("nvme", "/", false, true);
    await new Promise((r) => setTimeout(r, 25));
  });
  assert.equal(api.writable, false);
  assert.equal(api.ui.action, null, "Open delete dialog must be cancelled when directory becomes readOnly");
  assert.equal(api.isCurrentTarget({ root: "nvme", path: "/" }), false);

  // Also verify DriveActionDialog directly disables submit button when writable=false
  let doneCalled = 0;
  await act(async () => {
    root.render(
      createElement(DriveActionDialog, {
        action: { kind: "delete", names: ["a.txt"], root: "nvme", path: "/" },
        root: "nvme",
        label: "NVMe",
        path: "/",
        hidden: false,
        writable: false,
        verifyTarget: () => false,
        onClose: () => {},
        onDone: () => { doneCalled += 1; },
      }),
    );
    await new Promise((r) => setTimeout(r, 15));
  });
  const confirmBtn = Array.from(document.querySelectorAll("button")).find((b) =>
    b.textContent?.includes("确认永久删除"),
  );
  assert.ok(confirmBtn, "Expected delete confirm button");
  assert.equal(confirmBtn.disabled, true, "Delete submit button must be disabled when writable=false");
  confirmBtn.click();
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(deleteCalls, 0, "Zero delete requests may fire when directory is readOnly");
  assert.equal(doneCalled, 0);

  await act(async () => root.unmount());
  container.remove();
});

test("DOM14: Drive 503 retry stays readOnly until fresh response AND ClientDetailLogsPanel rejects missing/empty/numeric MAC responses", async (t) => {
  const { useDriveBrowser } = await vite.ssrLoadModule("/src/features/drive/useDriveBrowser.ts");
  const { ClientDetailLogsPanel } = await vite.ssrLoadModule("/src/components/v5/ClientDetailLogsPanel.tsx");
  const { matchesClientAuditIdentity } = await vite.ssrLoadModule("/src/features/clients/useClientLogs.ts");

  let mode = "writable";
  let resolveRetry;
  t.mock.method(globalThis, "fetch", async (url) => {
    const u = String(url);
    if (u.includes("/api/v1/files/roots")) {
      return Response.json({
        ok: true,
        roots: [{ id: "nvme", label: "NVMe", mountPoint: "/mnt/nvme", exists: true, readOnly: false }],
      });
    }
    if (u.includes("/api/v1/files/list")) {
      if (mode === "writable") {
        return Response.json({
          ok: true,
          root: "nvme",
          path: "/",
          readOnly: false,
          entries: [{ name: "a.txt", path: "/a.txt", isDir: false, size: 12 }],
        });
      }
      if (mode === "503") {
        return new Response(JSON.stringify({ ok: false, error: "503" }), { status: 503 });
      }
      return await new Promise((resolve) => {
        resolveRetry = () =>
          resolve(
            Response.json({
              ok: true,
              root: "nvme",
              path: "/",
              readOnly: true,
              entries: [{ name: "a.txt", path: "/a.txt", isDir: false, size: 12 }],
            }),
          );
      });
    }
    if (u.includes("/api/v1/clients/audit")) {
      // Malformed numeric MAC with matching 7d window must not throw and must show error
      return Response.json({
        ok: true,
        window: "7d",
        mac: 12345,
        ip: "198.51.100.99",
        events: [{ ts: 1700000000, kind: "online", time: "2026-12-21 10:00:00", detail: "leaked" }],
        timeline: [],
      });
    }
    return Response.json({ ok: true });
  });

  // 1) Drive 503 -> retry in-flight -> writable MUST remain false
  let api = null;
  function Probe() {
    api = useDriveBrowser("nvme");
    return createElement("div", null, `${api.writable}|${api.nav.readOnly}`);
  }
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  await act(async () => {
    root.render(createElement(Probe));
    await new Promise((r) => setTimeout(r, 25));
  });
  assert.equal(api.writable, true);

  mode = "503";
  await act(async () => {
    await api.loadDir("nvme", "/", false, true);
    await new Promise((r) => setTimeout(r, 20));
  });
  assert.equal(api.nav.readOnly, true, "503 must reset nav.readOnly to true");
  assert.equal(api.writable, false);

  mode = "pending-ro";
  let retryPromise;
  await act(async () => {
    retryPromise = api.loadDir("nvme", "/", false, true);
    await new Promise((r) => setTimeout(r, 15));
  });
  assert.equal(typeof resolveRetry, "function");
  assert.equal(api.writable, false, "During retry after 503, writable MUST stay false");
  assert.equal(api.isCurrentTarget({ root: "nvme", path: "/" }), false);

  resolveRetry();
  await act(async () => {
    await retryPromise;
    await new Promise((r) => setTimeout(r, 15));
  });
  assert.equal(api.writable, false);

  // 2) Client audit identity matrix
  assert.equal(matchesClientAuditIdentity({ ok: true, mac: "AA:BB:CC:DD:EE:FF", ip: "198.51.100.2" }, "aa:bb:cc:dd:ee:ff", "198.51.100.2"), true);
  assert.equal(matchesClientAuditIdentity({ ok: true, mac: undefined, ip: "198.51.100.99" }, "aa:bb:cc:dd:ee:ff", "198.51.100.2"), false);
  assert.equal(matchesClientAuditIdentity({ ok: true, mac: "", ip: "198.51.100.99" }, "aa:bb:cc:dd:ee:ff", "198.51.100.2"), false);
  assert.equal(matchesClientAuditIdentity({ ok: true, mac: 12345, ip: "198.51.100.2" }, "aa:bb:cc:dd:ee:ff", "198.51.100.2"), false);
  assert.equal(matchesClientAuditIdentity({ ok: true, mac: "", ip: "198.51.100.2" }, "aa:bb:cc:dd:ee:ff", "198.51.100.2"), true);

  // 3) Render ClientDetailLogsPanel with malformed numeric MAC -> shows error, never leaks events or hangs
  await act(async () => {
    root.render(
      createElement(ClientDetailLogsPanel, {
        client: { id: "c1", name: "TestHost", mac: "aa:bb:cc:dd:ee:ff", ip: "198.51.100.2" },
        tab: "events",
        flows: [],
      }),
    );
  });
  await act(async () => {
    await new Promise((r) => setTimeout(r, 50));
  });
  assert.equal(container.textContent.includes("leaked"), false, "Must not render events from malformed numeric MAC response");
  assert.ok(container.textContent.includes("未能读取该设备的归档日志"), `Must surface error message instead of hanging, got: ${container.textContent}`);

  await act(async () => root.unmount());
  container.remove();
});

test("DOM15: switching the proxy statistics period keeps the old figures until the new ones arrive", async (t) => {
  const pending = [];
  const report = (window, bytes) => ({
    ok: true, window,
    summary: { proxyUp: 0, proxyDown: bytes, directUp: 0, directDown: 0, totalUp: 0, totalDown: bytes },
    countries: [{ code: "US", direct: 0, proxy: bytes, total: bytes, conns: 3 }],
    topDomains: [{ key: `${window}.example.com`, label: `${window}.example.com`, up: 0, down: bytes, total: bytes, conns: 3, isProxy: true }],
    topRules: [], topProxies: [], topClients: [],
  });
  t.mock.method(globalThis, "fetch", (url) => {
    const m = String(url).match(/analytics\/traffic\?window=(\w+)/);
    if (!m) return Promise.resolve(Response.json({ ok: true }));
    return new Promise((resolve) => pending.push({ window: m[1], reply: (body, status = 200) => resolve(Response.json(body, { status })) }));
  });
  const { ProxyOverviewTab } = await vite.ssrLoadModule("/src/features/proxy/ProxyOverviewTab.tsx");
  const { createLiveBaseSnapshot } = await vite.ssrLoadModule("/src/engine/telemetryNormalize.ts");
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);
  const noop = async () => {};
  const flush = (fn) => act(async () => { fn?.(); await new Promise((r) => setTimeout(r, 15)); });
  const pick = (label) => flush(() => [...container.querySelectorAll('[role="tab"]')].find((b) => b.textContent === label).click());

  await flush(() => root.render(createElement(ProxyOverviewTab, {
    snap: createLiveBaseSnapshot(), compact: false, totalRules: 0, busyAction: null,
    onSubTabChange: noop, onChangeMode: noop, onRunDelayTest: noop, onInspectFlows: noop,
  })));
  await flush(() => pending.shift().reply(report("24h", 5e9)));
  assert.match(container.textContent, /24h\.example\.com/);

  await pick("7 天");
  assert.match(container.textContent, /24h\.example\.com/, "old rows stay while loading");
  assert.doesNotMatch(container.textContent, /正在加载/);
  assert.match(container.textContent, /应用流量 \(24H\)/, "labels name the period actually shown");
  assert.ok(container.querySelector('.u5-swap[aria-busy="true"]'));

  await flush(() => pending.shift().reply(report("7d", 9e9)));
  assert.match(container.textContent, /7d\.example\.com/);
  assert.match(container.textContent, /应用流量 \(7D\)/);
  assert.equal(container.querySelector('.u5-swap[aria-busy="true"]'), null);

  await pick("24H");
  assert.match(container.textContent, /24h\.example\.com/, "a period seen before shows at once");
  assert.doesNotMatch(container.textContent, /7d\.example\.com/);

  await pick("30 天");
  await flush(() => pending.at(-1).reply({ ok: false }, 500));
  assert.match(container.textContent, /该时段统计暂不可用/);
  assert.doesNotMatch(container.textContent, /24h\.example\.com/, "a failed period never borrows old figures");
  await act(async () => root.unmount());
  container.remove();
});

test("DOM16: ProxyNodeTreeSelect measures upward space from target bar, clamps tight viewports, and restores focus on Escape", async () => {
  const { ProxyNodeTreeSelect } = await vite.ssrLoadModule("/src/features/speed/SpeedNodeSelector.tsx");
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  const tree = [
    {
      id: "grp-us1",
      label: "🇺🇸 US1",
      value: "🇺🇸 US1",
      children: [
        { value: "🇺🇸 US1 Reality", label: "US1 Reality", isCurrent: true },
        { value: "🇺🇸 US1 AnyTLS", label: "US1 AnyTLS", isCurrent: false },
      ],
    },
    {
      id: "grp-sg",
      label: "🇸🇬 新加坡",
      value: "🇸🇬 SG",
      children: [
        { value: "🇸🇬 狮城 E0", label: "狮城 E0", isCurrent: true },
        { value: "🇸🇬 狮城 P1", label: "狮城 P1", isCurrent: false },
      ],
    },
    {
      id: "grp-plain",
      label: "CustomNode",
      value: "CustomNode",
      children: [{ value: "CustomNode-1", label: "CustomNode-1", isCurrent: true }],
    },
  ];

  const anchorRef = { current: null };
  let picked = "🇺🇸 US1";

  function Harness({ compactMode = true }) {
    const [val, setVal] = useState(picked);
    return createElement(
      "div",
      {
        ref: (el) => {
          anchorRef.current = el;
        },
        "data-testid": "target-bar",
        className: "relative",
      },
      createElement("div", { "data-testid": "source-row" }, "Mihomo 代理"),
      createElement(ProxyNodeTreeSelect, {
        tree,
        value: val,
        compact: compactMode,
        centeredPopover: true,
        popoverAnchorRef: anchorRef,
        icon: createElement("span", { "data-testid": "fallback-icon" }, "SRV"),
        onChange: (next) => {
          picked = next;
          setVal(next);
        },
      }),
    );
  }

  await act(async () => {
    root.render(createElement(Harness, { compactMode: true }));
  });

  const bar = container.querySelector('[data-testid="target-bar"]');
  const trigger = container.querySelector('button[aria-expanded]');
  assert.ok(bar && trigger);

  // Flag is inside the circle (not duplicated), fallback icon not shown for flagged US1, and no "切换节点" text.
  assert.doesNotMatch(trigger.textContent ?? "", /切换节点/);
  assert.equal(trigger.querySelector('[data-testid="fallback-icon"]'), null);
  assert.equal((trigger.textContent?.match(/🇺🇸/g) ?? []).length, 1);

  // Simulate tight mobile viewport (innerHeight=460): target bar spans top=220..bottom=330,
  // while row-2 trigger alone starts at top=282 (62px lower!).
  // panelBelow = max(0, 460 - 330 - 10 - 116) = 4; panelAbove = 220 - 10 - 64 = 146; listMax = 146 - 44 - 2 = 100.
  const origInnerHeight = window.innerHeight;
  Object.defineProperty(window, "innerHeight", { configurable: true, value: 460 });
  bar.getBoundingClientRect = () => ({ top: 220, bottom: 330, left: 16, right: 374, width: 358, height: 110, x: 16, y: 220, toJSON() {} });
  trigger.getBoundingClientRect = () => ({ top: 282, bottom: 330, left: 16, right: 374, width: 358, height: 48, x: 16, y: 282, toJSON() {} });

  try {
    await act(async () => {
      trigger.click();
    });
    const dialog = container.querySelector('[role="group"][aria-label="代理节点"]');
    assert.ok(dialog, "popover must open");
    assert.match(dialog.className, /bottom-full/, "must open upward when below < 226 and above > below");
    assert.equal(dialog.style.maxHeight, "146px", "panel maxHeight must stay strictly within space above target bar");
    const scroller = dialog.querySelector(".overflow-y-auto");
    assert.ok(scroller);
    assert.equal(
      scroller.style.maxHeight,
      "100px",
      "must deduct search bar (44px) and border (2px) from target-bar panel space (146px), not row-2 trigger or 180px floor",
    );
    // Singapore alias stripping verified in live rendered dropdown list.
    assert.match(dialog.textContent ?? "", /新加坡.*E0/);
    assert.doesNotMatch(dialog.textContent ?? "", /狮城 E0/);

    // Escape dismisses popover and returns focus to trigger.
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    assert.equal(container.querySelector('[role="group"][aria-label="代理节点"]'), null);
    assert.equal(document.activeElement, trigger, "Escape must restore focus to trigger");

    // Cramped viewport (innerHeight=400, target bar 145..255): anchored space above=71 / below=19 (< 122px).
    // Must switch to a viewport-bounded fixed sheet between header (64) and dock (116) so nodes stay clickable!
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 400 });
    bar.getBoundingClientRect = () => ({ top: 145, bottom: 255, left: 16, right: 374, width: 358, height: 110, x: 16, y: 145, toJSON() {} });
    await act(async () => {
      trigger.click();
    });
    const tightDialog = container.querySelector('[role="group"][aria-label="代理节点"]');
    assert.ok(tightDialog);
    assert.match(tightDialog.className, /\bfixed\b/, "cramped viewport must fall back to fixed viewport sheet");
    assert.equal(tightDialog.style.top, "64px");
    assert.equal(tightDialog.style.maxHeight, "220px");
    assert.equal(tightDialog.querySelector(".overflow-y-auto").style.maxHeight, "174px");

    // Dynamic resize while open (innerHeight -> 340) recomputes placement live without closing or collapsing list to 0px.
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 340 });
    bar.getBoundingClientRect = () => ({ top: 104, bottom: 214, left: 16, right: 374, width: 358, height: 110, x: 16, y: 104, toJSON() {} });
    await act(async () => {
      window.dispatchEvent(new Event("resize"));
    });
    const resizedDialog = container.querySelector('[role="group"][aria-label="代理节点"]');
    assert.ok(resizedDialog);
    assert.match(resizedDialog.className, /\bfixed\b/);
    assert.equal(resizedDialog.style.top, "64px");
    assert.equal(resizedDialog.style.maxHeight, "160px");
    assert.equal(resizedDialog.querySelector(".overflow-y-auto").style.maxHeight, "114px");

    // Scrolling target bar above the top safe zone (-70..40 in 340px viewport) must NOT anchor at 50px inside the 64px header.
    bar.getBoundingClientRect = () => ({ top: -70, bottom: 40, left: 16, right: 374, width: 358, height: 110, x: 16, y: -70, toJSON() {} });
    await act(async () => {
      window.dispatchEvent(new Event("scroll"));
    });
    const scrolledTopDialog = container.querySelector('[role="group"][aria-label="代理节点"]');
    assert.ok(scrolledTopDialog);
    assert.match(scrolledTopDialog.className, /\bfixed\b/, "must stay fixed when target scrolls above top safe zone");
    assert.equal(scrolledTopDialog.style.top, "64px");
    assert.equal(scrolledTopDialog.style.maxHeight, "160px");

    // Directly select flagless node inside the 340px fixed sheet -> updates selection, renders fallback icon, restores focus.
    const customBtn = [...scrolledTopDialog.querySelectorAll("button")].find((b) =>
      (b.textContent ?? "").includes("CustomNode"),
    );
    assert.ok(customBtn);
    await act(async () => {
      customBtn.click();
    });
    assert.equal(picked, "CustomNode");
    assert.ok(trigger.querySelector('[data-testid="fallback-icon"]'), "flagless node must fall back to passed icon");
    assert.equal(document.activeElement, trigger, "selecting a node must restore focus to trigger");

    // At fixed normal mobile height (844px): scrolling past bottom safe zone (750..860) stays fixed; scrolling back into safe zone anchors below.
    Object.defineProperty(window, "innerHeight", { configurable: true, value: 844 });
    bar.getBoundingClientRect = () => ({ top: 750, bottom: 860, left: 16, right: 374, width: 358, height: 110, x: 16, y: 750, toJSON() {} });
    await act(async () => {
      trigger.click();
    });
    const scrolledBottomDialog = container.querySelector('[role="group"][aria-label="代理节点"]');
    assert.ok(scrolledBottomDialog);
    assert.match(scrolledBottomDialog.className, /\bfixed\b/, "must stay fixed when target scrolls past bottom safe zone");
    assert.equal(scrolledBottomDialog.style.top, "64px");

    bar.getBoundingClientRect = () => ({ top: 240, bottom: 350, left: 16, right: 374, width: 358, height: 110, x: 16, y: 240, toJSON() {} });
    await act(async () => {
      window.dispatchEvent(new Event("scroll"));
    });
    const restoredDialog = container.querySelector('[role="group"][aria-label="代理节点"]');
    assert.ok(restoredDialog);
    assert.match(restoredDialog.className, /\btop-full\b/, "restores anchored below when scrolled back into safe zone at same viewport height");
    assert.equal(restoredDialog.style.maxHeight, "368px");
  } finally {
    Object.defineProperty(window, "innerHeight", { configurable: true, value: origInnerHeight });
  }

  await act(async () => root.unmount());
  container.remove();
});

test("DOM17: SpeedHeroSection smoothly interpolates 2-decimal gauge and top readouts across frames, resets on phase change, and honors reduced motion", async () => {
  const { SpeedHeroSection } = await vite.ssrLoadModule("/src/features/speed/SpeedHeroSection.tsx");
  const container = document.createElement("div");
  document.body.appendChild(container);
  const root = createRoot(container);

  const origRaf = globalThis.requestAnimationFrame;
  const origCancel = globalThis.cancelAnimationFrame;
  const origPerfNow = performance.now.bind(performance);
  const origMatchMedia = window.matchMedia;
  let nextId = 1;
  let clock = 1000;
  const queue = new Map();
  performance.now = () => clock;
  globalThis.requestAnimationFrame = (cb) => {
    const id = nextId++;
    queue.set(id, cb);
    return id;
  };
  globalThis.cancelAnimationFrame = (id) => {
    queue.delete(id);
  };
  let reduced = false;
  const mqListeners = new Set();
  window.matchMedia = (q) => ({
    matches: reduced && q.includes("prefers-reduced-motion"),
    media: q,
    addEventListener(type, fn) {
      if (type === "change" && q.includes("prefers-reduced-motion")) mqListeners.add(fn);
    },
    removeEventListener(type, fn) {
      if (type === "change") mqListeners.delete(fn);
    },
  });

  const stepFrame = async (dtMs = 16) => {
    clock += dtMs;
    const batch = [...queue.entries()];
    queue.clear();
    await act(async () => {
      for (const [, cb] of batch) cb(clock);
    });
  };
  const readBig = () => container.querySelector('svg text[font-weight="300"]')?.textContent ?? "";
  const readTopPair = () => [...container.querySelectorAll("span.u5-mono.font-light")].map((el) => el.textContent ?? "");
  const heroProps = (overrides) => ({
    mode: "wan",
    stage: "ping",
    running: true,
    compact: false,
    valueMbps: null,
    liveDown: null,
    liveUp: null,
    livePing: 7.4,
    liveJitter: null,
    downSamples: [],
    upSamples: [],
    phaseText: "探测延迟中…",
    errorMsg: null,
    sourceMeta: { icon: null, label: "运营商", title: "中国电信", subtitle: "203.0.113.1" },
    targetMeta: { title: "上海电信", subtitle: "公网多流测速" },
    proxyNodeTree: [],
    selectedProxyNode: "",
    onSelectProxyNode() {},
    onStart() {},
    onStop() {},
    ...overrides,
  });

  try {
    // Start in ping (0.00), enter download before first sample arrives (null), then receive 100.61 -> must still glide from 0.00.
    await act(async () => {
      root.render(createElement(SpeedHeroSection, heroProps({ stage: "ping", valueMbps: null, liveDown: null })));
    });
    assert.equal(readBig(), "0.00");
    assert.deepEqual(readTopPair(), ["--", "--"]);

    await act(async () => {
      root.render(createElement(SpeedHeroSection, heroProps({ stage: "down", valueMbps: null, liveDown: null, phaseText: "下载测速中…" })));
    });
    assert.equal(readBig(), "0.00", "entering download with null sample stays at 0.00 without scheduling rAF");
    assert.deepEqual(readTopPair(), ["--", "--"]);
    assert.equal(queue.size, 0);

    await act(async () => {
      root.render(createElement(SpeedHeroSection, heroProps({ stage: "down", valueMbps: 100.61, liveDown: 100.61, phaseText: "下载测速中…" })));
    });
    assert.equal(readBig(), "0.00", "first download sample after null tick starts from 0.00 before first animation frame");
    assert.equal(readTopPair()[1], readBig(), "top download readout and gauge share exact 0.00 start");
    assert.equal(queue.size, 1, "top readout and gauge share a single rAF loop");

    // 120 Hz first frame (exact 8.33 ms on unified mock clock): advances ~5.78% (~5.81 Mbps), identical on top & gauge.
    await stepFrame(8.33);
    const mid1Str = readBig();
    const mid1 = Number(mid1Str);
    assert.ok(mid1 > 5.5 && mid1 < 6.1, `120Hz first frame (8.33ms) uses exact elapsed dt (~5.81), got ${mid1}`);
    assert.match(mid1Str, /^\d+\.\d{2}$/, "live readout always keeps 2 decimal places");
    assert.equal(readTopPair()[1], mid1Str, "top download readout and gauge stay bit-for-bit identical on frame 1");

    // Mid-glide target update keeps the single running rAF loop intact (no cancel/restart jitter on 120Hz displays).
    const activeIdsBeforeUpdate = [...queue.keys()];
    await act(async () => {
      root.render(createElement(SpeedHeroSection, heroProps({ stage: "down", valueMbps: 148.25, liveDown: 148.25, phaseText: "下载测速中…" })));
    });
    assert.deepEqual([...queue.keys()], activeIdsBeforeUpdate, "updating target mid-glide reuses single active rAF loop");

    await stepFrame(8.33);
    assert.equal(readTopPair()[1], readBig(), "top download readout and gauge stay identical after mid-glide target update");

    // Advance enough frames to converge cleanly to exact 148.25 and stop scheduling rAF.
    for (let i = 0; i < 60 && queue.size > 0; i++) {
      await stepFrame(32);
      assert.equal(readTopPair()[1], readBig(), "top download readout and gauge match on every animation frame");
    }
    assert.equal(readBig(), "148.25", "converges accurately to exact real sample");
    assert.equal(readTopPair()[1], "148.25");
    assert.equal(queue.size, 0, "stops scheduling rAF once converged");

    // Phase switch (down -> up with 48.82): restarts cleanly from 0.00 with a single shared rAF; top download stays 148.25.
    await act(async () => {
      root.render(createElement(SpeedHeroSection, heroProps({ stage: "up", valueMbps: 48.82, liveDown: 148.25, liveUp: 48.82, phaseText: "上传测速中…" })));
    });
    assert.equal(readBig(), "0.00", "phase switch starts upload glide cleanly from 0.00");
    assert.deepEqual(readTopPair(), ["0.00", "148.25"], "upload starts at 0.00 in lockstep with gauge while download holds 148.25");
    assert.equal(queue.size, 1, "upload uses a single shared rAF loop");

    await stepFrame(16);
    const upMidStr = readBig();
    const upMid = Number(upMidStr);
    assert.ok(upMid > 4.5 && upMid < 6.0, `upload glides upward cleanly on 16ms frame, got ${upMid}`);
    assert.deepEqual(readTopPair(), [upMidStr, "148.25"], "top upload readout and gauge stay identical on upload frame");
    assert.equal(queue.size, 1, "upload animation is still active before reduced-motion toggle");

    // Reduced motion change event (without prop update): immediately cancels active rAF and snaps both readouts.
    reduced = true;
    await act(async () => {
      for (const fn of mqListeners) fn({ matches: true });
    });
    assert.equal(readBig(), "48.82", "prefers-reduced-motion change event snaps gauge directly to real sample");
    assert.deepEqual(readTopPair(), ["48.82", "148.25"], "prefers-reduced-motion snaps top upload readout simultaneously");
    assert.equal(queue.size, 0, "prefers-reduced-motion cancels active rAF and schedules no new frame");

    // StrictMode unmount while animation is mid-flight must cancel all pending rAF callbacks cleanly.
    reduced = false;
    await act(async () => root.unmount());
    const strictContainer = document.createElement("div");
    document.body.appendChild(strictContainer);
    const strictRoot = createRoot(strictContainer);
    await act(async () => {
      strictRoot.render(
        createElement(
          React.StrictMode,
          null,
          createElement(SpeedHeroSection, heroProps({ stage: "ping", valueMbps: null, liveDown: null })),
        ),
      );
    });
    await act(async () => {
      strictRoot.render(
        createElement(
          React.StrictMode,
          null,
          createElement(SpeedHeroSection, heroProps({ stage: "down", valueMbps: 320.5, liveDown: 320.5, phaseText: "下载测速中…" })),
        ),
      );
    });
    assert.equal(queue.size, 1, "StrictMode keeps exactly one active rAF after double-invoke");
    await act(async () => strictRoot.unmount());
    assert.equal(queue.size, 0, "unmounting mid-flight under StrictMode cancels all pending rAF frames");
    strictContainer.remove();
  } finally {
    performance.now = origPerfNow;
    globalThis.requestAnimationFrame = origRaf;
    globalThis.cancelAnimationFrame = origCancel;
    window.matchMedia = origMatchMedia;
  }

  container.remove();
});

test("DOM: going back to the other drive moves the drive selector with the file list", async (t) => {
  const { useDriveBrowser } = await vite.ssrLoadModule("/src/features/drive/useDriveBrowser.ts");
  t.mock.method(globalThis, "fetch", async (url) =>
    String(url).includes("/files/roots")
      ? Response.json({ ok: true, roots: [] })
      : Response.json({ ok: true, path: new URL(String(url), "http://192.0.2.1").searchParams.get("path"), readOnly: false, entries: [] }));
  let api, selected, select;
  function Probe() {
    [selected, select] = useState("nvme");
    api = useDriveBrowser(selected, select);
    return null;
  }
  const container = document.createElement("div");
  const root = createRoot(container);
  const settle = (fn) => act(async () => { fn(); await new Promise((r) => setTimeout(r, 20)); });
  await settle(() => root.render(createElement(Probe)));
  await settle(() => api.navigateTo("nvme", "/films"));
  await settle(() => select("sata"));
  assert.deepEqual([selected, api.nav.activeRoot, api.nav.currentPath], ["sata", "sata", "/"]);
  await settle(() => window.dispatchEvent(new window.PopStateEvent("popstate", { state: { hlDrive: { root: "nvme", path: "/films" } } })));
  assert.deepEqual([selected, api.nav.activeRoot, api.nav.currentPath], ["nvme", "nvme", "/films"]);
  await act(async () => root.unmount());
});
