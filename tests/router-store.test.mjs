import test from "node:test";
import assert from "node:assert/strict";
import { createServer } from "vite";

let vite;
test.before(async () => {
  vite = await createServer({
    configFile: false,
    appType: "custom",
    optimizeDeps: { noDiscovery: true },
    esbuild: { jsx: "automatic" },
    server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  });
});
test.after(() => vite.close());

test("URL router round-trips every module, sub-tab, client detail, policy MAC and legacy hashes", async () => {
  const { parseRouteFromUrl, buildRouteUrl } = await vite.ssrLoadModule("/src/hooks/useRouter.ts");

  assert.deepEqual(parseRouteFromUrl("/topology", "?tab=floorplan", ""), {
    module: "topology",
    tab: "floorplan",
    clientId: null,
    policyMac: "",
  });
  assert.equal(buildRouteUrl({ module: "topology", tab: "floorplan", clientId: null, policyMac: "" }), "/topology?tab=floorplan");

  assert.deepEqual(parseRouteFromUrl("/hardware", "?tab=radio", ""), {
    module: "hardware",
    tab: "radio",
    clientId: null,
    policyMac: "",
  });
  assert.equal(buildRouteUrl({ module: "hardware", tab: "ports", clientId: null, policyMac: "" }), "/hardware");

  assert.deepEqual(parseRouteFromUrl("/policy", "?tab=device&mac=aa:bb:cc:11:22:33", ""), {
    module: "policy",
    tab: "device",
    clientId: null,
    policyMac: "AA:BB:CC:11:22:33",
  });

  assert.deepEqual(parseRouteFromUrl("/clients", "?client=dev-1", ""), {
    module: "clients",
    tab: "list",
    clientId: "dev-1",
    policyMac: "",
  });
  assert.equal(buildRouteUrl({ module: "clients", tab: "list", clientId: "dev-1", policyMac: "" }), "/clients?client=dev-1");

  // Legacy hash shortcuts still resolve cleanly
  assert.equal(parseRouteFromUrl("/", "", "#speed")?.module, "speed");
  assert.equal(parseRouteFromUrl("/", "", "#/hardware")?.module, "hardware");
  assert.equal(parseRouteFromUrl("/", "", "#network")?.module, "overview");
  assert.equal(buildRouteUrl({ module: "overview", tab: "dashboard", clientId: null, policyMac: "" }), "/");
});

test("a reload, such as a language switch, stays on the open settings section and retired routes redirect home", async () => {
  const { parseRouteFromUrl, buildRouteUrl } = await vite.ssrLoadModule("/src/hooks/useRouter.ts");
  const { SETTINGS_NAV } = await vite.ssrLoadModule("/src/features/settings/SettingsNavConfig.ts");
  const reload = (module, tab) => {
    const url = new URL(buildRouteUrl({ module, tab, clientId: null, policyMac: "" }), "http://192.0.2.1");
    return parseRouteFromUrl(url.pathname, url.search, "").tab;
  };
  for (const { id } of SETTINGS_NAV) assert.equal(reload("settings", id), id);
  assert.equal(buildRouteUrl({ module: "settings", tab: "system", clientId: null, policyMac: "" }), "/settings?tab=system");
  assert.equal(parseRouteFromUrl("/settings", "", "").tab, "main");
  const home = { module: "overview", tab: "dashboard", clientId: null, policyMac: "" };
  for (const [p, s, h] of [
    ["/drive", "", ""],
    ["/drive/files", "?tab=samba", ""],
    ["/", "", "#drive"],
    ["/", "", "#/drive"],
    ["/containers", "", ""],
    ["/containers/test", "", ""],
    ["/docker", "", ""],
    ["/docker/abc", "", ""],
    ["/", "", "#containers"],
    ["/", "", "#/containers"],
    ["/", "", "#docker"],
    ["/", "", "#/docker"],
  ]) {
    assert.deepEqual(parseRouteFromUrl(p, s, h), home, `${p}${s}${h}`);
  }
});

test("a reload keeps the entry origin without retaining retired drive state", async () => {
  const { stateAfterReload } = await vite.ssrLoadModule("/src/hooks/useRouter.ts");
  const old = { hlFrom: "speed:wan", hlDriveTab: "files", hlDrive: { root: "sata", path: "/films", preview: "/films/a.txt" } };
  const speed = { module: "speed", tab: "wan", clientId: null, policyMac: "" };
  assert.deepEqual(stateAfterReload(old, speed), { hlRoute: speed, hlFrom: "speed:wan" });
  assert.deepEqual(stateAfterReload(null, speed), { hlRoute: speed });
});

test("telemetryStore prevents concurrent refresh races and marks paused/stale freshness accurately", async (t) => {
  const { telemetryStore } = await vite.ssrLoadModule("/src/store/telemetryStore.ts");
  telemetryStore.resetForTests();

  const requests = [];
  t.mock.method(globalThis, "fetch", (_url, init) => {
    const deferred = Promise.withResolvers();
    requests.push({ signal: init.signal, resolve: deferred.resolve });
    return deferred.promise;
  });

  // Start req 1, then trigger req 2 before req 1 finishes -> req 1 MUST be aborted and ignored
  const p1 = telemetryStore.refreshNow(false);
  const p2 = telemetryStore.refreshNow(true);
  assert.equal(requests.length, 2);
  assert.equal(requests[0].signal.aborted, true);
  assert.equal(requests[1].signal.aborted, false);

  requests[1].resolve(Response.json({ timestamp: 2000, system: { wanOnline: true, cpuPct: 12 }, ports: [], clients: [] }));
  requests[0].resolve(Response.json({ timestamp: 1000, system: { wanOnline: false, cpuPct: 99 }, ports: [], clients: [] }));
  await Promise.all([p1, p2]);

  assert.equal(telemetryStore.getState().liveReady, true);
  assert.equal(telemetryStore.getState().snap.freshness, "live");
  assert.equal(telemetryStore.getState().snap.router.cpuLoadPct, 12);

  // Pausing for speedtest immediately marks snapshot freshness as "paused"
  telemetryStore.setPausedForSpeed(true);
  assert.equal(telemetryStore.getState().snap.freshness, "paused");
  telemetryStore.setPausedForSpeed(false);

  // Two failed refreshes mark snapshot stale and liveOffline true
  t.mock.method(globalThis, "fetch", async () => new Response(null, { status: 503 }));
  await telemetryStore.refreshNow();
  await telemetryStore.refreshNow();
  assert.equal(telemetryStore.getState().liveOffline, true);
  assert.equal(telemetryStore.getState().snap.freshness, "stale");
});

test("clients and proxy modules request full telemetry while speed uses compact telemetry", async () => {
  const { readFileSync } = await import("node:fs");
  const appSrc = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
  assert.match(appSrc, /needsFullTelemetry\s*=\s*activeModule === "proxy" \|\| activeModule === "clients"/);
});
