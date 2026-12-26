import test from "node:test";
import assert from "node:assert/strict";
import { createServer } from "vite";
import { deviceControlState, modeLabel, statusChips } from "../src/components/control/controlModel.ts";

let vite;
const idle = { available: true, armed: true, devices: [], newDevices: [], roles: {}, operator: {} };

test.before(async () => {
  vite = await createServer({
    configFile: false, appType: "custom", optimizeDeps: { noDiscovery: true }, esbuild: { jsx: "automatic" },
    server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  });
});
test.after(() => vite.close());

test("pause and the older LAN-only rule read as one paused state", () => {
  const status = {
    ...idle,
    devices: [
      { mac: "AA:00:00:00:00:01", name: "a", mode: "pause" },
      { mac: "AA:00:00:00:00:02", name: "b", mode: "lan" },
      { mac: "AA:00:00:00:00:03", name: "c", mode: "lan", emergencySec: 600 },
    ],
    newDevices: [{ mac: "AA:00:00:00:00:04", name: "d", randomMac: false }],
  };
  assert.equal(modeLabel("lan"), modeLabel("pause"));
  assert.equal(deviceControlState(status, "aa:00:00:00:00:01"), "paused");
  assert.equal(deviceControlState(status, "AA:00:00:00:00:02"), "paused");
  assert.equal(deviceControlState(status, "AA:00:00:00:00:03"), "lifted");
  assert.equal(deviceControlState(status, "AA:00:00:00:00:04"), "new");
  assert.equal(deviceControlState(status, "AA:00:00:00:00:05"), undefined);
  assert.deepEqual(statusChips(status).map(c => c.text).filter(t => /内网/.test(t)), []);
});

test("bluetooth rows prefer the manual alias, then the registry name with its room once, then the DID", async () => {
  const { bluetoothLabel } = await vite.ssrLoadModule("/src/components/gateway/BluetoothPanel.tsx");
  assert.equal(bluetoothLabel({ did: "blt.3.1", alias: "门口", name: "门窗传感器", room: "玄关" }), "门口");
  assert.equal(bluetoothLabel({ did: "blt.3.1", name: "门窗传感器", room: "玄关" }), "玄关 门窗传感器");
  assert.equal(bluetoothLabel({ did: "blt.3.1", name: "玄关门窗传感器", room: "玄关" }), "玄关门窗传感器");
  assert.equal(bluetoothLabel({ did: "blt.3.1", room: "玄关" }), "blt.3.1");
});

test("device fingerprinting formats public protocol hostnames and preserves custom short names in ZH and EN", async () => {
  const { normalizeClients } = await vite.ssrLoadModule("/src/engine/normalize/clientsAndPorts.ts");
  const { createLiveBaseSnapshot } = await vite.ssrLoadModule("/src/engine/normalize/baseSnapshot.ts");
  const { activateLang } = await vite.ssrLoadModule("/src/i18n/index.ts");
  const { EN } = await vite.ssrLoadModule("/src/i18n/en.ts");
  const base = createLiveBaseSnapshot();
  const syn = (oui, i) => `${oui}:00:00:${String(i).padStart(2, "0")}`;
  const payload = {
    mode: "live",
    timestamp: 1000,
    clients: [
      { mac: syn("34:29:EF", 1), ip: "192.0.2.81", hostname: "uplus-haier-0501-abcd-v5-sapz", model: "Haier Drum Washing Machine", online: true, band: "2.4g" },
      { mac: syn("34:29:EF", 11), ip: "192.0.2.82", hostname: "uplus-haier-0121-abcd-v6-sapbz", model: "Haier Refrigerator", online: true, band: "2.4g" },
      { mac: syn("34:29:EF", 12), ip: "192.0.2.83", hostname: "uplus-haier-3101-abcd-v6-sapbz", model: "Haier Dryer", online: true, band: "2.4g" },
      { mac: syn("34:29:EF", 13), ip: "192.0.2.84", hostname: "uplus-haier-0d01-abcd-v6-sapz", model: "Haier Air Conditioner", online: true, band: "2.4g" },
      { mac: syn("34:29:EF", 14), ip: "192.0.2.85", hostname: "uplus-haier-9901-abcd-v5-sapz", model: "Haier Smart Appliance (9901)", online: true, band: "2.4g" },
      { mac: syn("D4:43:8A", 2), ip: "192.0.2.91", hostname: "aupu-bhf_light-se2_mibt0001", model: "AUPU Thermostatic Bath Heater SE2", online: true, band: "2.4g" },
      { mac: syn("CC:B5:D1", 3), ip: "192.0.2.92", hostname: "chuangmi-plug-212a01_mibt0002", model: "Mijia Smart Plug 2 (BLE Gateway)", online: true, band: "2.4g" },
      { mac: syn("CC:50:E3", 4), ip: "192.0.2.93", hostname: "ORVIBO-S30C", model: "ORVIBO Smart Plug S30C", online: true, band: "2.4g" },
      { mac: syn("60:18:03", 5), ip: "192.0.2.94", hostname: "DTA117D611", model: "Daikin Smart Gateway 2 (DTA117D611)", online: true, band: "2.4g" },
      { mac: syn("70:86:CE", 6), ip: "192.0.2.95", hostname: "GD Midea Air-Conditioning Equip", model: "Midea Smart Appliance", online: true, band: "2.4g" },
      { mac: syn("70:86:CE", 15), ip: "192.0.2.105", hostname: "GD Midea Air-Conditioning Equip", alias: "测试风扇", model: "Midea Smart Appliance", online: true, band: "2.4g" },
      { mac: syn("FC:CD:2F", 7), ip: "192.0.2.96", hostname: "XMitech-BatCam-4C541", model: "XMitech Battery Camera", online: true, band: "2.4g" },
      { mac: syn("1C:2F:A2", 8), ip: "192.0.2.97", hostname: "SC-AI15", model: "HiMamaBaby AI Baby Monitor (SC-AI15)", online: true, band: "5g" },
      { mac: syn("1C:2F:A2", 16), ip: "192.0.2.106", hostname: "SC-AI99", model: "CVTE Smart Terminal SC-AI99", online: true, band: "5g" },
      { mac: syn("1C:8E:2A", 9), ip: "192.0.2.98", hostname: "alex-phone", model: "Apple, Inc.", online: true, band: "5g" },
      { mac: "02:00:00:00:00:31", ip: "192.0.2.99", hostname: "iPhone", discoveredName: "Demo-iPhone", model: "Apple iPhone", online: true, band: "5g" },
      { mac: "02:00:00:00:00:01", ip: "192.0.2.100", hostname: "Primary Router", discoveredName: "WPS Access Point", model: "Router", online: true, band: "wired" },
      { mac: "02:00:00:00:00:02", ip: "192.0.2.101", hostname: "Workstation", discoveredName: "WORKSTATION-NB", model: "PC", online: true, band: "wired" },
      { mac: "02:00:00:00:00:03", ip: "192.0.2.102", hostname: "iPhone", discoveredName: "WPS Access Point", model: "Apple iPhone", online: true, band: "5g" },
    ],
  };

  activateLang("zh");
  const zh = normalizeClients(base, payload);
  const byIpZh = Object.fromEntries(zh.map((c) => [c.ip, c]));
  assert.equal(byIpZh["192.0.2.81"].name, "海尔滚筒洗衣机");
  assert.equal(byIpZh["192.0.2.81"].kind, "washer");
  assert.equal(byIpZh["192.0.2.82"].name, "海尔冰箱");
  assert.equal(byIpZh["192.0.2.82"].kind, "refrigerator");
  assert.equal(byIpZh["192.0.2.83"].name, "海尔干衣机");
  assert.equal(byIpZh["192.0.2.83"].kind, "dryer");
  assert.equal(byIpZh["192.0.2.84"].name, "海尔空调");
  assert.equal(byIpZh["192.0.2.84"].kind, "ac");
  assert.equal(byIpZh["192.0.2.85"].name, "海尔智家设备 (9901)");
  assert.equal(byIpZh["192.0.2.85"].kind, "appliance");
  assert.equal(byIpZh["192.0.2.91"].name, "奥普热浪恒温浴霸 SE2");
  assert.equal(byIpZh["192.0.2.92"].name, "米家智能插座 2 (蓝牙网关版)");
  assert.equal(byIpZh["192.0.2.93"].name, "欧瑞博 S30C 智能插座");
  assert.equal(byIpZh["192.0.2.94"].name, "大金二代智能网关 (DTA117D611)");
  assert.equal(byIpZh["192.0.2.95"].name, "美的智能家电");
  assert.equal(byIpZh["192.0.2.95"].kind, "appliance");
  assert.equal(byIpZh["192.0.2.105"].name, "测试风扇");
  assert.equal(byIpZh["192.0.2.105"].kind, "pedestal-fan");
  assert.equal(byIpZh["192.0.2.96"].name, "电池摄像机 (4C541)");
  assert.equal(byIpZh["192.0.2.97"].name, "海马爸比 AI 宝宝看护机 (SC-AI15)");
  assert.equal(byIpZh["192.0.2.97"].kind, "camera");
  assert.equal(byIpZh["192.0.2.106"].name, "视源智能终端 SC-AI99");
  assert.equal(byIpZh["192.0.2.98"].name, "alex-phone");
  assert.equal(byIpZh["192.0.2.98"].model, "Apple, Inc.");
  assert.equal(byIpZh["192.0.2.99"].name, "Demo-iPhone");
  assert.equal(byIpZh["192.0.2.100"].name, "Primary Router");
  assert.equal(byIpZh["192.0.2.101"].name, "Workstation");
  assert.equal(byIpZh["192.0.2.102"].name, "iPhone");

  activateLang("en", EN);
  try {
    const en = normalizeClients(base, payload);
    const byIpEn = Object.fromEntries(en.map((c) => [c.ip, c]));
    assert.equal(byIpEn["192.0.2.81"].name, "Haier Drum Washing Machine");
    assert.equal(byIpEn["192.0.2.82"].name, "Haier Refrigerator");
    assert.equal(byIpEn["192.0.2.83"].name, "Haier Dryer");
    assert.equal(byIpEn["192.0.2.84"].name, "Haier Air Conditioner");
    assert.equal(byIpEn["192.0.2.85"].name, "Haier Smart Appliance (9901)");
    assert.equal(byIpEn["192.0.2.91"].name, "AUPU Thermostatic Bath Heater SE2");
    assert.equal(byIpEn["192.0.2.92"].name, "Mijia Smart Plug 2 (BLE Gateway)");
    assert.equal(byIpEn["192.0.2.93"].name, "ORVIBO Smart Plug S30C");
    assert.equal(byIpEn["192.0.2.94"].name, "Daikin Smart Gateway 2 (DTA117D611)");
    assert.equal(byIpEn["192.0.2.95"].name, "Midea Smart Appliance");
    assert.equal(byIpEn["192.0.2.96"].name, "Battery Camera (4C541)");
    assert.equal(byIpEn["192.0.2.97"].name, "HiMamaBaby AI Baby Monitor (SC-AI15)");
    assert.equal(byIpEn["192.0.2.106"].name, "CVTE Smart Terminal SC-AI99");
  } finally {
    activateLang("zh");
  }
});

test("client list sort supports all 7 columns and pins missing values to the bottom in both asc and desc", async () => {
  const { DEFAULT_CLIENT_SORT, sortClients, toggleClientSort } = await vite.ssrLoadModule("/src/features/clients/clientSort.ts");
  assert.deepEqual(DEFAULT_CLIENT_SORT, { key: "traffic", dir: "desc" });
  assert.deepEqual(toggleClientSort({ key: "traffic", dir: "desc" }, "traffic"), { key: "traffic", dir: "asc" });
  assert.deepEqual(toggleClientSort({ key: "traffic", dir: "asc" }, "name"), { key: "name", dir: "asc" });
  assert.deepEqual(toggleClientSort({ key: "name", dir: "asc" }, "signal"), { key: "signal", dir: "desc" });

  const mk = (id, extra) => ({
    id, name: id, hostname: id, model: "", mac: `02:00:00:00:01:0${id.length}`,
    ip: "192.0.2.1", fixedIp: false, localDns: "--", zone: "internal", kind: "pc-tower",
    online: true, historyRx: [], policy: "rule", topApps: [], blockedAdsToday: 0, ...extra,
  });
  const list = [
    mk("Bravo", { ip: "192.0.2.10", band: "5g", uplinkNodeId: "ap-a", signalDbm: -70, policy: "rule", rxMbps: 2, txMbps: 1, totalRxGb: 5, totalTxGb: 1 }),
    mk("Alpha", { ip: "192.0.2.2", band: "wired", uplinkNodeId: "router", policy: "direct", rxMbps: 10, txMbps: 5, totalRxGb: undefined, totalTxGb: undefined }),
    mk("Charlie", { ip: "192.0.2.30", band: "2.4g", uplinkNodeId: "ap-b", signalDbm: -45, policy: "hk", rxMbps: undefined, txMbps: undefined, totalRxGb: 1, totalTxGb: 0.5 }),
  ];

  // Traffic desc & asc both keep Alpha (missing traffic) at bottom.
  assert.deepEqual(sortClients(list, { key: "traffic", dir: "desc" }, []).map((c) => c.id), ["Bravo", "Charlie", "Alpha"]);
  assert.deepEqual(sortClients(list, { key: "traffic", dir: "asc" }, []).map((c) => c.id), ["Charlie", "Bravo", "Alpha"]);
  // Rate desc & asc both keep Charlie (missing rate) at bottom.
  assert.deepEqual(sortClients(list, { key: "rate", dir: "desc" }, []).map((c) => c.id), ["Alpha", "Bravo", "Charlie"]);
  assert.deepEqual(sortClients(list, { key: "rate", dir: "asc" }, []).map((c) => c.id), ["Bravo", "Alpha", "Charlie"]);
  // Numeric IPv4 order (2 < 10 < 30).
  assert.deepEqual(sortClients(list, { key: "ip", dir: "asc" }, []).map((c) => c.id), ["Alpha", "Bravo", "Charlie"]);
  assert.deepEqual(sortClients(list, { key: "ip", dir: "desc" }, []).map((c) => c.id), ["Charlie", "Bravo", "Alpha"]);
  // Signal desc puts wired (0) > -45 > -70.
  assert.deepEqual(sortClients(list, { key: "signal", dir: "desc" }, []).map((c) => c.id), ["Alpha", "Charlie", "Bravo"]);
  // Name, uplink, policy.
  assert.deepEqual(sortClients(list, { key: "name", dir: "asc" }, []).map((c) => c.id), ["Alpha", "Bravo", "Charlie"]);
  assert.deepEqual(sortClients(list, { key: "uplink", dir: "asc" }, []).map((c) => c.id), ["Bravo", "Charlie", "Alpha"]);
  assert.deepEqual(sortClients(list, { key: "policy", dir: "asc" }, []).map((c) => c.id), ["Alpha", "Charlie", "Bravo"]);
});
