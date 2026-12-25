import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";

const root = process.cwd();
const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

test("WAN topology uses China Telecom logo, washer/dryer are white, and Lenovo laptops are recognized", () => {
  const glyph = read("src/components/HardwareGlyph.tsx");
  const normalize = read("src/engine/telemetryNormalize.ts");

  assert.match(glyph, /aria-label=\{tr\("中国电信"\)\}/);
  assert.match(glyph, /fill="#ffffff" stroke="#cbd5e1"/);
  assert.doesNotMatch(glyph, /fill=\{dryer \? "#28323e" : "#c6d0dc"\}/);
  assert.match(normalize, /lenovo\|联想/);
});

test("gateway panels are wired and free of middle-dot characters", () => {
  const files = [
    "src/components/control/PortForwardPanel.tsx",
    "src/components/control/CpuFreqRow.tsx",
    "src/components/tools/CrontabPanel.tsx",
    "src/components/tools/StorageDeepPanel.tsx",
    "src/components/v5/SettingsV5.tsx",
    "src/components/v5/HardwareRadioV5.tsx",
    "agent/routes_gateway_ops.go",
  ];
  for (const f of files) {
    const src = read(f);
    assert.equal(src.includes("\u00b7"), false, `unexpected middle dot in ${f}`);
  }
  const settings = read("src/components/v5/SettingsV5.tsx");
  assert.match(settings, /<PortForwardPanel/);
  assert.match(settings, /<CrontabPanel/);
  const storage = read("src/components/tools/StorageDeepPanel.tsx");
  assert.doesNotMatch(storage, /\/api\/v1\/system\/hd-idle/);
  assert.doesNotMatch(storage, /\/api\/v1\/system\/samba-shares/);
  assert.doesNotMatch(storage, /"samba"|"wake"/);
});

test("topology canvas supports default hand-pan and trackpad pinch zoom, and logs wire ConnectionLogList", () => {
  const topo = read("src/components/UniFiFlowTopology.tsx");
  assert.match(topo, /cursor-grabbing/);
  assert.match(topo, /cursor-grab/);
  assert.match(topo, /addEventListener\("wheel",\s*onWheel/);
  assert.match(topo, /addEventListener\("pointerdown",\s*onPointerDown/);
  assert.match(read("src/components/v5/ClientDetailLogsPanel.tsx"), /<ConnectionLogList/);
});
