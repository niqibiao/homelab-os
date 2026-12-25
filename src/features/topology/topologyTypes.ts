import { tr } from "../../i18n/index.ts";
import type { ApRadioNode, ClientDevice, DeviceKind, NetworkSnapshot, TopologyLayout } from "../../types/network";
import { formatClientRate } from "../../engine/formatters";

export type TopologyGroupBy = "type" | "link";
export type DeviceCategoryKey = "cat-personal" | "cat-media" | "cat-iot";
export type SsidBucketKey = "wired" | "band-5g" | "band-24g" | "iot-5g" | "iot-24g" | "vpn" | "wireless";

export const COLLAPSED_DEFAULT: Record<string, boolean> = {
  gateway: false,
  "router-infra": true,
  "router-wired": true,
  wired: true,
  "band-5g": true,
  "band-24g": true,
  "iot-5g": true,
  "iot-24g": true,
  vpn: true,
  wireless: true,
  "cat-personal": true,
  "cat-media": true,
  "cat-iot": true,
};

export const DESKTOP_COLLAPSED_DEFAULT: Record<string, boolean> = {
  gateway: false,
  "router-infra": false,
  "router-wired": false,
  wired: false,
  "band-5g": false,
  "band-24g": false,
  "iot-5g": false,
  "iot-24g": false,
  vpn: false,
  wireless: false,
  "cat-personal": false,
  "cat-media": false,
  "cat-iot": false,
};

/** Access points and their groups have keys of their own, so every saved boolean counts, not just the defaults. */
export function restoreCollapsed(
  stored: string | null,
  defaults: Record<string, boolean> = COLLAPSED_DEFAULT,
): Record<string, boolean> {
  try {
    const saved: unknown = JSON.parse(stored || "{}");
    return { ...defaults, ...Object.fromEntries(Object.entries(saved ?? {}).filter(([, v]) => typeof v === "boolean")) };
  } catch (err) {
    void err;
    return defaults;
  }
}

export interface TopoNode {
  id: string;
  x: number;
  y: number;
  title: string;
  model?: string;
  subtitle?: string;
  ip?: string;
  linkTag?: string;
  band?: string;
  signalDbm?: number;
  podId?: string;
  cardW?: number;
  cardH?: number;
  badge?: string;
  badgeColor?: string;
  badgeIcon?: "personal" | "media" | "iot" | "wired" | "wifi" | "server";
  roleBadge?: string;
  featured?: boolean;
  portLabel?: string;
  kind: "isp" | "modem" | "gateway" | "ap" | "mesh" | "switch" | "hypervisor" | "ssid" | DeviceKind;
  carrierId?: string;
  rxMbps?: number;
  txMbps?: number;
  online: boolean;
  clientId?: string;
  collapsibleKey?: string;
  collapsedCount?: number;
}

export interface TopoClusterPod {
  id: string;
  collapsibleKey: string;
  title: string;
  subtitle?: string;
  count: number;
  color: string;
  icon?: TopoNode["badgeIcon"];
  glyphKind?: "hypervisor" | "switch";
  hostClientId?: string;
  accent?: "hypervisor";
  x: number;
  y: number;
  w: number;
  h: number;
  cols: number;
  collapsed: boolean;
  rxMbps?: number;
  txMbps?: number;
  online: boolean;
  clientNodeIds: string[];
}

export interface TopoEdge {
  id: string;
  from: string;
  to: string;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
  rxMbps?: number;
  txMbps?: number;
  isWirelessMesh?: boolean;
  label?: string;
}

export interface LivingBucketModel {
  key: string;
  label: string;
  badge: string;
  color: string;
  icon?: TopoNode["badgeIcon"];
  clients: ClientDevice[];
  rxMbps?: number;
  txMbps?: number;
}

export interface BuildGraphInput {
  snap: NetworkSnapshot;
  groupBy: TopologyGroupBy;
  livingGroups: LivingBucketModel[];
  wiredDirect: ClientDevice[];
  bedroomClients: ClientDevice[];
  onlineCount: number;
  collapsed: Record<string, boolean>;
  narrow: boolean;
  orientation: "horizontal" | "vertical";
  filterQuery?: string;
  bandFilter?: "all" | "wired" | "5g" | "2.4g" | "iot";
  showOnline?: boolean;
  onlyActiveRate?: boolean;
}

const PERSONAL_KINDS = new Set<DeviceKind>([
  "mac-mini",
  "macbook",
  "ipad",
  "watch",
  "iphone",
  "pc-tower",
  "laptop",
  "ethernet-adapter",
  "phone",
  "phone-xiaomi",
  "phone-huawei",
  "phone-samsung",
  "phone-oppo",
  "phone-vivo",
  "phone-pixel",
]);

const MEDIA_KINDS = new Set<DeviceKind>([
  "apple-tv",
  "tv",
  "homepod",
  "projector",
  "speaker",
  "speaker-screen",
  "console",
]);

export function rateLabel(rate: number | undefined, narrow: boolean): string {
  const text = formatClientRate(rate);
  return narrow ? text.replace(/ ([KMG])bps$/, "$1").replace(" bps", "b") : " " + text;
}

export function readStored(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch (err) {
    void err;
    return null;
  }
}

export function classifyDeviceCategory(c: Pick<ClientDevice, "kind" | "alias" | "name">): {
  key: DeviceCategoryKey;
  label: string;
  color: string;
  icon: "personal" | "media" | "iot";
} {
  if (PERSONAL_KINDS.has(c.kind)) {
    return { key: "cat-personal", label: tr("个人终端"), color: "var(--u5-blue)", icon: "personal" };
  }
  if (MEDIA_KINDS.has(c.kind)) {
    return { key: "cat-media", label: tr("影音与音箱"), color: "var(--u5-blue)", icon: "media" };
  }
  const label = `${c.alias || ""} ${c.name || ""}`.toLowerCase();
  if (/(iphone|ipad|macbook|mac\b|redmi|pixel|watch|手机|电脑|笔记本|小米\s*1[0-9])/.test(label)) {
    return { key: "cat-personal", label: tr("个人终端"), color: "var(--u5-blue)", icon: "personal" };
  }
  if (/(apple tv|homepod|电视|投影|小爱|音箱|xbox|ps5|switch)/.test(label)) {
    return { key: "cat-media", label: tr("影音与音箱"), color: "var(--u5-blue)", icon: "media" };
  }
  return { key: "cat-iot", label: tr("智能家居 IoT"), color: "var(--u5-warn)", icon: "iot" };
}

export function formatClientLinkTag(c: ClientDevice): string {
  if (c.band === "wired" || c.uplinkNodeId === "router") return tr("有线 ETH");
  if (c.ssid) {
    const bandSuffix = c.band === "5g" ? "5G" : c.band === "2.4g" ? "2.4G" : c.band === "iot" ? "IoT" : "";
    return bandSuffix && !c.ssid.toLowerCase().includes(bandSuffix.toLowerCase())
      ? `${c.ssid} ${bandSuffix}`
      : c.ssid;
  }
  if (c.band === "iot") return tr("IoT 专网");
  if (c.band === "2.4g") return "2.4G Wi-Fi";
  if (c.band === "5g") return "5G Wi-Fi";
  if (c.band === "vpn") return "VPN";
  return c.uplinkLabel || tr("无线接入");
}

export function classifyLivingSsid(c: ClientDevice): { key: SsidBucketKey; label: string; badge: string; color: string } {
  const ssid = (c.ssid || "").trim();
  const lower = ssid.toLowerCase();
  if (c.band === "wired" || c.uplinkNodeId === "router") {
    return { key: "wired", label: tr("有线直连 (ETH)"), badge: "ETH", color: "var(--u5-blue)" };
  }
  if (lower.includes("iot5g")) {
    return { key: "iot-5g", label: ssid || "IoT 5G", badge: "IoT5G", color: "var(--u5-warn)" };
  }
  if (c.band === "iot" || lower.includes("iot")) {
    return { key: "iot-24g", label: ssid ? `${ssid} (IoT)` : "IoT (2.4G)", badge: "IoT", color: "var(--u5-warn)" };
  }
  if (c.band === "2.4g" || lower.includes("2.4")) {
    return { key: "band-24g", label: ssid ? `${ssid} (2.4G)` : "2.4 GHz Wi-Fi", badge: "2.4G", color: "var(--u5-ok)" };
  }
  if (c.band === "5g") {
    return { key: "band-5g", label: ssid ? `${ssid} (5G)` : "5 GHz Wi-Fi", badge: "5G", color: "var(--u5-blue)" };
  }
  if (c.band === "vpn") {
    return { key: "vpn", label: tr("VPN 隧道"), badge: "VPN", color: "var(--u5-ink-2)" };
  }
  return { key: "wireless", label: ssid || tr("无线接入"), badge: "Wi-Fi", color: "var(--u5-blue)" };
}

export function measuredRates(rows: Pick<ClientDevice, "rxMbps" | "txMbps">[]) {
  let rxMbps: number | undefined;
  let txMbps: number | undefined;
  for (const row of rows) {
    if (row.rxMbps != null && Number.isFinite(row.rxMbps)) rxMbps = (rxMbps ?? 0) + row.rxMbps;
    if (row.txMbps != null && Number.isFinite(row.txMbps)) txMbps = (txMbps ?? 0) + row.txMbps;
  }
  return { rxMbps, txMbps };
}

const INFRA_ROLES = new Set([
  "hypervisor",
  "server",
  "nas",
  "backup",
  "monitor",
  "router",
  "infra",
  "vm",
  "storage",
  "container",
]);

export function resolveGatewayTitle(router: NetworkSnapshot["router"]): string {
  const host = router.host?.trim();
  if (host && host.toLowerCase() !== "localhost") return host;
  if (router.virtualized) return tr("虚拟网关");
  const model = router.model?.trim();
  if (model) return model;
  return tr("主路由");
}

export function isApNodeClient(c: ClientDevice, apNodes?: ApRadioNode[]): boolean {
  if (c.kind === "router-ap" || c.kind === "mesh-ap") return true;
  if (!apNodes || apNodes.length === 0) return false;
  const macLow = (c.mac || "").toLowerCase();
  return apNodes.some(
    (ap) =>
      (Boolean(ap.mac) && Boolean(macLow) && ap.mac.toLowerCase() === macLow) ||
      (Boolean(ap.ip) && Boolean(c.ip) && ap.ip === c.ip),
  );
}

export function hasConfiguredTopologyCascade(layout?: TopologyLayout): boolean {
  if (!layout) return false;
  return Boolean(
    layout.opticalModem ||
      layout.primaryRouter ||
      (layout.switches && layout.switches.length > 0) ||
      (layout.virtualizationHosts && layout.virtualizationHosts.length > 0),
  );
}

function matchesTopoRef(c: ClientDevice, ref?: { mac?: string; ip?: string }): boolean {
  if (!ref) return false;
  const m = (ref.mac || "").trim().toLowerCase();
  const cMac = (c.mac || "").trim().toLowerCase();
  if (m && cMac && m === cMac) return true;
  const ip = (ref.ip || "").trim();
  const cIp = (c.ip || "").trim();
  if (ip && cIp && ip === cIp) {
    if (m && cMac && m !== cMac) return false;
    return true;
  }
  return false;
}

export function isTopologyBackboneClient(
  c: ClientDevice,
  apNodes?: ApRadioNode[],
  layout?: TopologyLayout,
): boolean {
  if (isApNodeClient(c, apNodes)) return true;
  if (!layout) return false;
  if (matchesTopoRef(c, layout.opticalModem)) return true;
  if (matchesTopoRef(c, layout.primaryRouter)) return true;
  if (layout.switches?.some((sw) => matchesTopoRef(c, sw))) return true;
  if (layout.virtualizationHosts?.some((vh) => matchesTopoRef(c, vh))) return true;
  return false;
}

export function isInfraServerClient(c: ClientDevice): boolean {
  const role = (c.role || "").trim().toLowerCase();
  if (role && INFRA_ROLES.has(role)) return true;
  const text = `${c.alias || ""} ${c.name || ""} ${c.hostname || ""}`;
  return /(?:pve|proxmox|esxi|hypervisor|docker|nas|fnos|synology|qnap|truenas|pbs|backup|monitor|server|虚拟化|宿主机|备份|监控|旁路由)/i.test(text);
}

export function podColumns(count: number): number {
  if (count <= 1) return 1;
  if (count === 2 || count === 4) return 2;
  return 3;
}

export function formatClientCompactLink(c: ClientDevice): string {
  if (c.band === "wired" || c.uplinkNodeId === "router") return "ETH";
  if (c.band === "5g") return c.signalDbm && c.signalDbm < 0 ? `5G ${c.signalDbm} dBm` : "5G";
  if (c.band === "2.4g") return c.signalDbm && c.signalDbm < 0 ? `2.4G ${c.signalDbm} dBm` : "2.4G";
  if (c.band === "iot") return c.signalDbm && c.signalDbm < 0 ? `IoT ${c.signalDbm} dBm` : "IoT";
  if (c.band === "vpn") return "VPN";
  return c.uplinkLabel || tr("无线");
}

export function filterTopologyClients(
  clients: ClientDevice[],
  opts: {
    showOnline: boolean;
    showOffline: boolean;
    onlyActiveRate: boolean;
    uplinkFilter: string;
    bandFilter: "all" | "wired" | "5g" | "2.4g" | "iot";
    query: string;
    apNodes?: ApRadioNode[];
    topologyLayout?: TopologyLayout;
  },
) {
  const q = opts.query.trim().toLowerCase();
  return clients
    .filter((c) => (c.online ? opts.showOnline : opts.showOffline) && !isTopologyBackboneClient(c, opts.apNodes, opts.topologyLayout))
    .filter((c) => {
      if (opts.onlyActiveRate) {
        const rateSum =
          (typeof c.rxMbps === "number" ? c.rxMbps : 0) + (typeof c.txMbps === "number" ? c.txMbps : 0);
        if (rateSum < 0.02) return false;
      }
      if (opts.uplinkFilter && opts.uplinkFilter !== "all" && c.uplinkNodeId !== opts.uplinkFilter) return false;
      if (opts.bandFilter !== "all" && c.band !== opts.bandFilter) return false;
      if (q) {
        return (
          (c.alias || c.name).toLowerCase().includes(q) ||
          c.ip.includes(q) ||
          c.hostname.toLowerCase().includes(q) ||
          c.model.toLowerCase().includes(q) ||
          (c.ssid || "").toLowerCase().includes(q)
        );
      }
      return true;
    })
    .sort((a, b) => a.ip.localeCompare(b.ip, undefined, { numeric: true }));
}

export function buildBuckets(clients: ClientDevice[], groupBy: TopologyGroupBy): LivingBucketModel[] {
  const map = new Map<string, LivingBucketModel>();
  for (const c of clients) {
    if (groupBy === "type") {
      const cls = classifyDeviceCategory(c);
      let g = map.get(cls.key);
      if (!g) {
        g = { key: cls.key, label: cls.label, badge: cls.label, color: cls.color, icon: cls.icon, clients: [] };
        map.set(cls.key, g);
      }
      g.clients.push(c);
    } else {
      const cls = classifyLivingSsid(c);
      let g = map.get(cls.key);
      if (!g) {
        g = {
          key: cls.key,
          label: cls.label,
          badge: cls.badge,
          color: cls.color,
          icon: cls.key === "wired" ? "wired" : "wifi",
          clients: [],
        };
        map.set(cls.key, g);
      }
      g.clients.push(c);
    }
  }

  const order =
    groupBy === "type"
      ? ["cat-personal", "cat-media", "cat-iot"]
      : ["band-5g", "band-24g", "iot-5g", "iot-24g", "vpn", "wireless", "wired"];

  const groups = order
    .map((k) => map.get(k))
    .filter((g): g is LivingBucketModel => Boolean(g && g.clients.length > 0));
  for (const group of groups) Object.assign(group, measuredRates(group.clients));
  return groups;
}

export function groupTopologyClients(onlineClients: ClientDevice[], groupBy: TopologyGroupBy) {
  const wiredDirect: ClientDevice[] = [];
  const otherClients: ClientDevice[] = [];

  for (const c of onlineClients) {
    if (c.uplinkNodeId === "router" && c.band === "wired") {
      wiredDirect.push(c);
    } else {
      otherClients.push(c);
    }
  }

  const livingGroups = buildBuckets(otherClients, groupBy);
  return { livingGroups, wiredDirect, bedroomClients: [] as ClientDevice[] };
}
