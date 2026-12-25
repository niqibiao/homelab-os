import { tr } from "../../i18n/index.ts";
import type {
  ApRadioNode,
  ClientDevice,
  DeviceKind,
  NetworkSnapshot,
  TopologyLayout,
  TopologySwitch,
  TopologyVirtualizationHost,
  TopologyWiredAttachment,
} from "../../types/network";
import { inferDeviceKind } from "../../engine/normalize/clientsAndPorts";
import {
  buildBuckets,
  formatClientCompactLink,
  hasConfiguredTopologyCascade,
  measuredRates,
  podColumns,
  resolveGatewayTitle,
  type BuildGraphInput,
  type LivingBucketModel,
  type TopoClusterPod,
  type TopoEdge,
  type TopoNode,
  type TopologyGroupBy,
} from "./topologyTypes";

export interface CascadeGraphResult {
  nodes: TopoNode[];
  edges: TopoEdge[];
  pods: TopoClusterPod[];
  spotEdges: TopoEdge[];
  right: number;
  canvasW: number;
  canvasH: number;
}

export interface CascadeOpticalModemModel {
  id: string;
  name: string;
  model?: string;
  ip?: string;
  mac?: string;
  uplinkLabel?: string;
  downlinkPortLabel?: string;
  online: boolean;
  probeStatus?: string;
  latencyMs?: number;
}

export interface CascadeMemberModel {
  id: string;
  title: string;
  ip?: string;
  linkTag?: string;
  kind: "isp" | "modem" | "gateway" | "ap" | "mesh" | "switch" | "hypervisor" | DeviceKind;
  roleBadge?: string;
  featured?: boolean;
  rxMbps?: number;
  txMbps?: number;
  online: boolean;
  clientId?: string;
  client?: ClientDevice;
}

export interface CascadeVHostModel {
  id: string;
  name: string;
  ip?: string;
  uplink: string;
  uplinkPortLabel?: string;
  online: boolean;
  hostClientId?: string;
  members: CascadeMemberModel[];
  rxMbps?: number;
  txMbps?: number;
}

export interface CascadeSwitchModel {
  id: string;
  name: string;
  model?: string;
  ip?: string;
  mac?: string;
  uplink: string;
  uplinkPortLabel?: string;
  online: boolean;
  clientId?: string;
  rxMbps?: number;
  txMbps?: number;
  wiredClients: ClientDevice[];
  vhosts: CascadeVHostModel[];
}

export interface CascadePartition {
  opticalModem?: CascadeOpticalModemModel;
  primaryRouterId: string;
  primaryRouterTitle: string;
  primaryRouterModel?: string;
  primaryRouterSubtitle?: string;
  primaryRouterIp?: string;
  primaryRouterOnline: boolean;
  primaryRouterClientId?: string;
  primaryRouterAp?: ApRadioNode;
  primaryDirectWired: ClientDevice[];
  primaryDirectPortLabel?: string;
  switches: CascadeSwitchModel[];
  unattachedVHosts: CascadeVHostModel[];
  wirelessBuckets: LivingBucketModel[];
  secondaryApBranches: Array<{ ap: ApRadioNode; clients: ClientDevice[]; buckets: LivingBucketModel[]; rxMbps?: number; txMbps?: number; isMesh: boolean }>;
  totalOnlineInView: number;
}

const POD_CARD_W = 222;
const POD_CARD_H = 66;
const POD_COL_GAP = 6;
const POD_ROW_GAP = 8;
const POD_PAD_X = 8;
const POD_HEADER_H = 38;
const POD_HV_HEADER_H = 44;
const POD_PAD_BOTTOM = 10;
const POD_COLLAPSED_W = 244;
const POD_COLLAPSED_H = 44;

const WAN_W = 122;
const WAN_H = 110;
const MODEM_W = 144;
const MODEM_H = 122;
const ROUTER_W = 150;
const ROUTER_H = 122;
const SWITCH_W = 144;
const SWITCH_H = 122;

function normMac(v?: string): string {
  return (v || "").trim().toUpperCase();
}

function normIp(v?: string): string {
  return (v || "").trim();
}

function matchesClient(c: ClientDevice, mac?: string, ip?: string): boolean {
  const m = normMac(mac);
  const targetIp = normIp(ip);
  if (m && normMac(c.mac) === m) return true;
  if (targetIp && normIp(c.ip) === targetIp) {
    if (m && normMac(c.mac) && normMac(c.mac) !== m) return false;
    return true;
  }
  return false;
}

function findAttachment(c: ClientDevice, attachments?: TopologyWiredAttachment[]): TopologyWiredAttachment | undefined {
  if (!attachments || attachments.length === 0) return undefined;
  return attachments.find((wa) => matchesClient(c, wa.mac, wa.ip));
}

function makeRouterSubtitle(ip?: string, ap?: ApRadioNode, ch5g?: string, ch24g?: string): string | undefined {
  const parts: string[] = [];
  if (ip) parts.push(ip);
  const bands: string[] = [];
  if (ch5g || ap?.channel5g) bands.push("5G");
  if (ch24g || ap?.channel24g) bands.push("2.4G");
  if (bands.length > 0) parts.push(bands.join("/"));
  return parts.length > 0 ? parts.join("  ") : undefined;
}

function sumRates(items: Array<{ rxMbps?: number; txMbps?: number }>): { rxMbps?: number; txMbps?: number } {
  let rxMbps: number | undefined;
  let txMbps: number | undefined;
  for (const item of items) {
    if (item.rxMbps != null && Number.isFinite(item.rxMbps)) rxMbps = (rxMbps ?? 0) + item.rxMbps;
    if (item.txMbps != null && Number.isFinite(item.txMbps)) txMbps = (txMbps ?? 0) + item.txMbps;
  }
  return { rxMbps, txMbps };
}

function matchesSearchFilter(text: string, query?: string): boolean {
  const q = (query || "").trim().toLowerCase();
  if (!q) return true;
  return text.toLowerCase().includes(q);
}

function inferRoleKind(name: string, role?: string): DeviceKind {
  const r = (role || "").trim().toLowerCase();
  if (r === "switch") return "network-switch";
  if (r === "router") return "pc-tower";
  return inferDeviceKind(name, "", "", "");
}

function buildVHostModel(
  vh: TopologyVirtualizationHost,
  snap: NetworkSnapshot,
  visibleClients: ClientDevice[],
  defaultUplink: string,
  filters: Pick<BuildGraphInput, "filterQuery" | "bandFilter" | "showOnline" | "onlyActiveRate">,
): CascadeVHostModel {
  const allClients = snap.clients;
  const hostClient = allClients.find((c) => matchesClient(c, vh.mac, vh.ip));
  const members: CascadeMemberModel[] = [];
  const rawMembers = vh.members ?? [];
  const mihomoActive = snap.mihomo.online && (snap.mihomo.mode === "rule" || snap.mihomo.mode === "global");
  const selfDown = snap.router.wan1DownMbps;
  const selfUp = snap.router.wan1UpMbps;

  for (let i = 0; i < rawMembers.length; i++) {
    const m = rawMembers[i];
    if (m.selfGateway) {
      const showOnline = filters.showOnline !== false;
      const bandOk = !filters.bandFilter || filters.bandFilter === "all" || filters.bandFilter === "wired";
      const rateSum = (selfDown ?? 0) + (selfUp ?? 0);
      const rateOk = !filters.onlyActiveRate || rateSum >= 0.02;
          const title = m.name || resolveGatewayTitle(snap.router);
      const ip = snap.router.gatewayIp || m.ip;
      const queryOk = matchesSearchFilter(`${title} ${ip || ""} ${tr("当前旁路由")}`, filters.filterQuery);
      if (showOnline && bandOk && rateOk && queryOk) {
        members.push({
          id: `${vh.id}-self-gw`,
          title,
          ip: ip || undefined,
          linkTag: mihomoActive ? tr("代理分流") : tr("单臂网关"),
          kind: "gateway",
          roleBadge: tr("当前旁路由"),
          featured: true,
          rxMbps: selfDown,
          txMbps: selfUp,
          online: true,
        });
      }
      continue;
    }
    const visMatch = visibleClients.find((c) => matchesClient(c, m.mac, m.ip));
    if (visMatch) {
      members.push({
        id: visMatch.id,
        title: m.name && !visMatch.alias ? m.name : visMatch.alias || visMatch.name,
        ip: visMatch.ip || m.ip || undefined,
        linkTag: formatClientCompactLink(visMatch),
        kind: visMatch.kind,
        rxMbps: visMatch.rxMbps,
        txMbps: visMatch.txMbps,
        online: visMatch.online,
        clientId: visMatch.id,
        client: visMatch,
      });
    } else if (!filters.filterQuery?.trim() && (!filters.bandFilter || filters.bandFilter === "all") && !filters.onlyActiveRate) {
      const anyMatch = allClients.find((c) => matchesClient(c, m.mac, m.ip));
      if (!anyMatch && !m.online) continue;
      if (anyMatch && anyMatch.online && filters.showOnline === false) continue;
      if (anyMatch && !anyMatch.online) continue;
      const title = m.name || m.ip || "VM";
      members.push({
        id: anyMatch?.id || `${vh.id}-mem-${i}`,
        title,
        ip: m.ip || undefined,
        linkTag: "ETH",
        kind: inferRoleKind(title, m.role),
        online: m.online,
        clientId: anyMatch?.id,
        client: anyMatch,
      });
    }
  }

  // Keep the current side-gateway pinned first in the cluster grid.
  members.sort((a, b) => Number(Boolean(b.featured)) - Number(Boolean(a.featured)));

  return {
    id: vh.id,
    name: vh.name || hostClient?.alias || hostClient?.name || vh.id,
    ip: vh.ip || hostClient?.ip || undefined,
    uplink: vh.uplink || defaultUplink,
    uplinkPortLabel: vh.uplinkPortLabel,
    online: vh.online || Boolean(hostClient?.online),
    hostClientId: hostClient?.id,
    members,
    ...sumRates(members),
  };
}

function orderSwitches(switches: TopologySwitch[], rootId: string): TopologySwitch[] {
  const byId = new Map(switches.map((s) => [s.id, s]));
  const remaining = new Set(switches.map((s) => s.id));
  const ordered: TopologySwitch[] = [];
  const visit = (parentId: string) => {
    for (const sw of switches) {
      if (!remaining.has(sw.id)) continue;
      const up = sw.uplink || rootId;
      if (up === parentId) {
        remaining.delete(sw.id);
        ordered.push(sw);
        visit(sw.id);
      }
    }
  };
  visit(rootId);
  for (const sw of switches) {
    if (remaining.has(sw.id)) {
      remaining.delete(sw.id);
      ordered.push(sw);
    }
  }
  void byId;
  return ordered;
}

export function partitionCascadeTopology(
  snap: NetworkSnapshot,
  visibleClients: ClientDevice[],
  groupBy: TopologyGroupBy,
  filters: Pick<BuildGraphInput, "filterQuery" | "bandFilter" | "showOnline" | "onlyActiveRate"> = {},
): CascadePartition {
  const layout: TopologyLayout = snap.topologyLayout ?? {};
  const pr = layout.primaryRouter;
  const apNodes = snap.apNodes ?? [];
  const primaryAp =
    apNodes.find((ap) => pr?.apNodeId && ap.id === pr.apNodeId) ??
    apNodes.find((ap) => pr && ((pr.mac && normMac(ap.mac) === normMac(pr.mac)) || (pr.ip && normIp(ap.ip) === normIp(pr.ip)))) ??
    apNodes.find((ap) => !/mesh|无线/i.test(`${ap.model} ${ap.backhaul}`));
  const prClient = pr ? snap.clients.find((c) => matchesClient(c, pr.mac, pr.ip)) : undefined;
  const primaryRouterId = pr?.id || primaryAp?.id || "primary-router";
  const primaryRouterTitle = pr?.name || primaryAp?.name || resolveGatewayTitle(snap.router);
  const primaryRouterModel = pr?.model || primaryAp?.model || undefined;
  const primaryRouterIp = pr?.ip || primaryAp?.ip || snap.router.gatewayIp;
  const primaryRouterSubtitle = makeRouterSubtitle(primaryRouterIp, primaryAp, pr?.channel5g, pr?.channel24g);
  const primaryRouterOnline = pr ? pr.online || Boolean(primaryAp?.online) : Boolean(primaryAp?.online ?? true);
  const opticalModem: CascadeOpticalModemModel | undefined = layout.opticalModem
    ? {
        id: layout.opticalModem.id || "optical-modem",
        name: layout.opticalModem.name || tr("桥接光猫"),
        model: layout.opticalModem.model || undefined,
        ip: layout.opticalModem.ip || undefined,
        mac: layout.opticalModem.mac || undefined,
        uplinkLabel: layout.opticalModem.uplinkLabel || undefined,
        downlinkPortLabel: layout.opticalModem.downlinkPortLabel || undefined,
        online: layout.opticalModem.online === true,
        probeStatus: layout.opticalModem.probeStatus || undefined,
        latencyMs: layout.opticalModem.latencyMs,
      }
    : undefined;

  const orderedSwCfg = orderSwitches(layout.switches ?? [], primaryRouterId);
  const swIds = new Set(orderedSwCfg.map((s) => s.id));
  const defaultWiredUplink =
    (layout.defaultWiredUplink && (swIds.has(layout.defaultWiredUplink) || layout.defaultWiredUplink === primaryRouterId)
      ? layout.defaultWiredUplink
      : undefined) ??
    orderedSwCfg[orderedSwCfg.length - 1]?.id ??
    primaryRouterId;

  const vhosts = (layout.virtualizationHosts ?? []).map((vh) =>
    buildVHostModel(vh, snap, visibleClients, defaultWiredUplink, filters),
  );
  const vmMemberClientIds = new Set<string>();
  for (const vh of vhosts) {
    for (const m of vh.members) {
      if (m.clientId) vmMemberClientIds.add(m.clientId);
    }
  }
  const vmMemberRefs = (layout.virtualizationHosts ?? []).flatMap((vh) => vh.members ?? []).filter((m) => !m.selfGateway);

  const switchWiredMap = new Map<string, ClientDevice[]>();
  const primaryDirectWired: ClientDevice[] = [];
  let primaryDirectPortLabel: string | undefined;
  const primaryWirelessClients: ClientDevice[] = [];
  const secondaryApClients = new Map<string, ClientDevice[]>();
  const secondaryAps = apNodes.filter((ap) => ap.id !== primaryAp?.id);
  const secondaryApIds = new Set(secondaryAps.map((a) => a.id));

  for (const c of visibleClients) {
    if (vmMemberClientIds.has(c.id) || vmMemberRefs.some((m) => matchesClient(c, m.mac, m.ip))) {
      continue;
    }
    const isWired = c.band === "wired" || c.uplinkNodeId === "router" || !c.band;
    if (isWired) {
      const att = findAttachment(c, layout.wiredAttachments);
      const target = att?.uplink || defaultWiredUplink;
      if (target === primaryRouterId || (primaryAp && target === primaryAp.id)) {
        primaryDirectWired.push(c);
        if (att?.portLabel && !primaryDirectPortLabel) primaryDirectPortLabel = att.portLabel;
      } else if (swIds.has(target)) {
        const list = switchWiredMap.get(target) ?? [];
        list.push(c);
        switchWiredMap.set(target, list);
      } else if (swIds.has(defaultWiredUplink)) {
        const list = switchWiredMap.get(defaultWiredUplink) ?? [];
        list.push(c);
        switchWiredMap.set(defaultWiredUplink, list);
      } else {
        primaryDirectWired.push(c);
      }
      continue;
    }
    if (c.uplinkNodeId && secondaryApIds.has(c.uplinkNodeId)) {
      const list = secondaryApClients.get(c.uplinkNodeId) ?? [];
      list.push(c);
      secondaryApClients.set(c.uplinkNodeId, list);
    } else {
      primaryWirelessClients.push(c);
    }
  }

  const switches: CascadeSwitchModel[] = orderedSwCfg.map((sw) => {
    const swClient = snap.clients.find((c) => matchesClient(c, sw.mac, sw.ip));
    const wiredClients = switchWiredMap.get(sw.id) ?? [];
    const hostList = vhosts.filter((vh) => vh.uplink === sw.id);
    return {
      id: sw.id,
      name: sw.name || swClient?.alias || swClient?.name || sw.id,
      model: sw.model || swClient?.model || undefined,
      ip: sw.ip || swClient?.ip || undefined,
      mac: sw.mac || swClient?.mac || undefined,
      uplink: sw.uplink || primaryRouterId,
      uplinkPortLabel: sw.uplinkPortLabel,
      online: sw.online,
      clientId: swClient?.id,
      rxMbps: sw.rxMbps,
      txMbps: sw.txMbps,
      wiredClients,
      vhosts: hostList,
    };
  });

  // Roll up downstream traffic bottom-up so switch links reflect real live flow.
  const swById = new Map(switches.map((s) => [s.id, s]));
  for (let i = switches.length - 1; i >= 0; i--) {
    const sw = switches[i];
    const childrenRates: Array<{ rxMbps?: number; txMbps?: number }> = [
      ...sw.wiredClients,
      ...sw.vhosts,
      ...switches.filter((child) => child.uplink === sw.id),
    ];
    const agg = sumRates(childrenRates);
    if (agg.rxMbps !== undefined) sw.rxMbps = Math.max(sw.rxMbps ?? 0, agg.rxMbps);
    if (agg.txMbps !== undefined) sw.txMbps = Math.max(sw.txMbps ?? 0, agg.txMbps);
    void swById;
  }

  const unattachedVHosts = vhosts.filter((vh) => !swIds.has(vh.uplink));
  const wirelessBuckets = buildBuckets(primaryWirelessClients, groupBy).map((b) => ({
    ...b,
    key: `wl:${b.key}`,
  }));
  const secondaryApBranches = secondaryAps.map((ap) => {
    const clients = secondaryApClients.get(ap.id) ?? [];
    const buckets = buildBuckets(clients, groupBy).map((b) => ({ ...b, key: `${ap.id}:${b.key}` }));
    return {
      ap,
      clients,
      buckets,
      ...measuredRates(clients),
      isMesh: /mesh|无线/i.test(`${ap.model} ${ap.backhaul}`),
    };
  });

  return {
    opticalModem,
    primaryRouterId,
    primaryRouterTitle,
    primaryRouterModel,
    primaryRouterSubtitle,
    primaryRouterIp,
    primaryRouterOnline,
    primaryRouterClientId: prClient?.id,
    primaryRouterAp: primaryAp,
    primaryDirectWired,
    primaryDirectPortLabel,
    switches,
    unattachedVHosts,
    wirelessBuckets,
    secondaryApBranches,
    totalOnlineInView: visibleClients.length,
  };
}

function measureBox(count: number, isCollapsed: boolean, headerH = POD_HEADER_H) {
  if (isCollapsed || count === 0) {
    return { w: POD_COLLAPSED_W, h: POD_COLLAPSED_H, cols: 1, rows: 0 };
  }
  const cols = podColumns(count);
  const rows = Math.ceil(count / cols);
  const w = POD_PAD_X * 2 + cols * POD_CARD_W + (cols - 1) * POD_COL_GAP;
  const h = headerH + rows * POD_CARD_H + (rows - 1) * POD_ROW_GAP + POD_PAD_BOTTOM;
  return { w, h, cols, rows };
}

function emitMemberPod(
  opts: {
    id: string;
    collapsibleKey: string;
    title: string;
    subtitle?: string;
    color: string;
    icon?: TopoNode["badgeIcon"];
    glyphKind?: TopoClusterPod["glyphKind"];
    accent?: TopoClusterPod["accent"];
    hostClientId?: string;
    members: CascadeMemberModel[];
    online: boolean;
    x: number;
    y: number;
    isCollapsed: boolean;
    minW?: number;
  },
  nodes: TopoNode[],
  pods: TopoClusterPod[],
  spotEdges: TopoEdge[],
): TopoClusterPod {
  const headerH = opts.glyphKind === "hypervisor" ? POD_HV_HEADER_H : POD_HEADER_H;
  const rawBox = measureBox(opts.members.length, opts.isCollapsed, headerH);
  const box = opts.minW && opts.minW > rawBox.w ? { ...rawBox, w: opts.minW } : rawBox;
  const rates = sumRates(opts.members);
  const clientNodeIds: string[] = [];

  if (!opts.isCollapsed) {
    const innerContentW = box.cols * POD_CARD_W + (box.cols - 1) * POD_COL_GAP;
    const padLeft = opts.minW && opts.minW > rawBox.w ? Math.round((box.w - innerContentW) / 2) : POD_PAD_X;
    opts.members.forEach((m, idx) => {
      const col = idx % box.cols;
      const row = Math.floor(idx / box.cols);
      const cx = opts.x + padLeft + col * (POD_CARD_W + POD_COL_GAP) + POD_CARD_W / 2;
      const cy = opts.y + headerH + row * (POD_CARD_H + POD_ROW_GAP) + POD_CARD_H / 2;
      clientNodeIds.push(m.id);
      nodes.push({
        id: m.id,
        x: cx,
        y: cy,
        title: m.title,
        ip: m.ip,
        linkTag: m.linkTag,
        roleBadge: m.roleBadge,
        featured: m.featured,
        podId: opts.id,
        cardW: POD_CARD_W,
        cardH: POD_CARD_H,
        kind: m.kind,
        rxMbps: m.rxMbps,
        txMbps: m.txMbps,
        online: m.online,
        clientId: m.clientId,
      });
      spotEdges.push({
        id: `spot-${opts.id}-${m.id}`,
        from: opts.id,
        to: m.id,
        x1: opts.x + box.w / 2,
        y1: opts.y + box.h / 2,
        x2: cx,
        y2: cy,
        rxMbps: m.rxMbps,
        txMbps: m.txMbps,
      });
    });
  }

  const pod: TopoClusterPod = {
    id: opts.id,
    collapsibleKey: opts.collapsibleKey,
    title: opts.title,
    subtitle: opts.subtitle,
    count: opts.members.length,
    color: opts.color,
    icon: opts.icon,
    glyphKind: opts.glyphKind,
    accent: opts.accent,
    hostClientId: opts.hostClientId,
    x: opts.x,
    y: opts.y,
    w: box.w,
    h: box.h,
    cols: box.cols,
    collapsed: opts.isCollapsed,
    rxMbps: rates.rxMbps,
    txMbps: rates.txMbps,
    online: opts.online,
    clientNodeIds,
  };
  pods.push(pod);
  nodes.push({
    id: opts.id,
    x: opts.x + box.w / 2,
    y: opts.y + box.h / 2,
    title: opts.title,
    kind: "ssid",
    podId: opts.id,
    rxMbps: rates.rxMbps,
    txMbps: rates.txMbps,
    online: opts.online,
    collapsibleKey: opts.collapsibleKey,
    collapsedCount: opts.members.length,
  });
  return pod;
}

function clientToMember(c: ClientDevice): CascadeMemberModel {
  return {
    id: c.id,
    title: c.alias || c.name,
    ip: c.ip || undefined,
    linkTag: formatClientCompactLink(c),
    kind: c.kind,
    rxMbps: c.rxMbps,
    txMbps: c.txMbps,
    online: c.online,
    clientId: c.id,
    client: c,
  };
}

function emitDirectPod(
  part: CascadePartition,
  x: number,
  y: number,
  collapsed: Record<string, boolean>,
  nodes: TopoNode[],
  pods: TopoClusterPod[],
  spotEdges: TopoEdge[],
  overrideW?: number,
) {
  const title = part.primaryDirectPortLabel
    ? `${tr("主路由直连")} · ${part.primaryDirectPortLabel}`
    : tr("主路由直连");
  return emitMemberPod(
    {
      id: "pod-primary-direct",
      collapsibleKey: "primary-direct",
      title,
      color: "var(--u5-ok)",
      icon: "wired",
      members: part.primaryDirectWired.map(clientToMember),
      online: true,
      x,
      y,
      isCollapsed: Boolean(collapsed["primary-direct"]),
      minW: overrideW,
    },
    nodes,
    pods,
    spotEdges,
  );
}

export function buildCascadeHorizontalGraph(input: BuildGraphInput): CascadeGraphResult {
  const { snap, groupBy, livingGroups, wiredDirect, bedroomClients, collapsed } = input;
  const visibleClients = [...wiredDirect, ...livingGroups.flatMap((g) => g.clients), ...bedroomClients];
  const part = partitionCascadeTopology(snap, visibleClients, groupBy, input);
  const nodes: TopoNode[] = [];
  const edges: TopoEdge[] = [];
  const pods: TopoClusterPod[] = [];
  const spotEdges: TopoEdge[] = [];

  const padX = 16;
  const padY = 24;
  const podGapY = 12;
  const tierGapY = 24;

  const wanX = padX + WAN_W / 2;
  const om = part.opticalModem;
  const modemX = om ? wanX + WAN_W / 2 + (om.uplinkLabel ? 56 : 16) + MODEM_W / 2 : 0;
  const routerX = om
    ? modemX + MODEM_W / 2 + (om.downlinkPortLabel ? 78 : 20) + ROUTER_W / 2
    : wanX + WAN_W / 2 + 24 + ROUTER_W / 2;
  const switchGap = 16;
  const switchStartX = routerX + ROUTER_W / 2 + 24;
  const switchStepX = SWITCH_W + switchGap;
  const switchCount = part.switches.length;
  const switchSpanW = switchCount > 0 ? switchCount * SWITCH_W + (switchCount - 1) * switchGap : 0;
  const podRightX = switchCount > 0 ? switchStartX + switchSpanW + 22 : routerX + ROUTER_W / 2 + 34;

  // Upper tier: wired clients + virtualization host pods attached to switches.
  let upperY = padY;
  const upperPodEntries: Array<{ sourceId: string; pod: TopoClusterPod }> = [];
  if (!collapsed.gateway) {
    for (const sw of part.switches) {
      if (sw.wiredClients.length > 0) {
        const key = `sw-wired:${sw.id}`;
        const pod = emitMemberPod(
          {
            id: `pod-${key}`,
            collapsibleKey: key,
            title: tr("有线终端"),
            color: "var(--u5-ok)",
            icon: "wired",
            members: sw.wiredClients.map(clientToMember),
            online: sw.online,
            x: podRightX,
            y: upperY,
            isCollapsed: Boolean(collapsed[key]),
          },
          nodes,
          pods,
          spotEdges,
        );
        upperPodEntries.push({ sourceId: sw.id, pod });
        upperY += pod.h + podGapY;
      }
      for (const vh of sw.vhosts) {
        if (vh.members.length === 0) continue;
        const key = `vhost:${vh.id}`;
        const pod = emitMemberPod(
          {
            id: `pod-${key}`,
            collapsibleKey: key,
            title: vh.name,
            subtitle: vh.ip,
            color: "var(--u5-blue)",
            glyphKind: "hypervisor",
            accent: "hypervisor",
            hostClientId: vh.hostClientId,
            members: vh.members,
            online: vh.online,
            x: podRightX,
            y: upperY,
            isCollapsed: Boolean(collapsed[key]),
          },
          nodes,
          pods,
          spotEdges,
        );
        upperPodEntries.push({ sourceId: sw.id, pod });
        upperY += pod.h + podGapY;
      }
    }
    for (const vh of part.unattachedVHosts) {
      if (vh.members.length === 0) continue;
      const key = `vhost:${vh.id}`;
      const pod = emitMemberPod(
        {
          id: `pod-${key}`,
          collapsibleKey: key,
          title: vh.name,
          subtitle: vh.ip,
          color: "var(--u5-blue)",
          glyphKind: "hypervisor",
          accent: "hypervisor",
          hostClientId: vh.hostClientId,
          members: vh.members,
          online: vh.online,
          x: podRightX,
          y: upperY,
          isCollapsed: Boolean(collapsed[key]),
        },
        nodes,
        pods,
        spotEdges,
      );
      upperPodEntries.push({ sourceId: part.primaryRouterId, pod });
      upperY += pod.h + podGapY;
    }
  }
  const hasUpperPods = upperPodEntries.length > 0;
  const upperBottom = hasUpperPods ? Math.max(upperY - podGapY, padY + SWITCH_H) : switchCount > 0 ? padY + SWITCH_H : padY;

  // Lower tier: wireless buckets (right) + primary router direct wired (lower-left tuck when compact).
  const lowerStartY = hasUpperPods || switchCount > 0 ? upperBottom + tierGapY : padY;
  let lowerY = lowerStartY;
  const wirelessPods: TopoClusterPod[] = [];
  let directPod: TopoClusterPod | null = null;

  const wirelessEstH = part.wirelessBuckets.reduce((sum, b, idx) => {
    const box = measureBox(b.clients.length, Boolean(collapsed[b.key]));
    return sum + box.h + (idx > 0 ? podGapY : 0);
  }, 0);
  const directBox = part.primaryDirectWired.length > 0 ? measureBox(part.primaryDirectWired.length, Boolean(collapsed["primary-direct"])) : null;
  const tuckDirectUnderSwitches =
    Boolean(directBox) &&
    switchCount >= 2 &&
    directBox!.w <= switchSpanW &&
    wirelessEstH >= directBox!.h + 150;

  if (!collapsed.gateway && part.primaryDirectWired.length > 0 && !tuckDirectUnderSwitches) {
    directPod = emitDirectPod(part, podRightX, lowerY, collapsed, nodes, pods, spotEdges);
    lowerY += directPod.h + podGapY;
  }
  if (!collapsed.gateway) {
    for (const bucket of part.wirelessBuckets) {
      const pod = emitMemberPod(
        {
          id: `pod-${bucket.key}`,
          collapsibleKey: bucket.key,
          title: bucket.label,
          color: bucket.color,
          icon: bucket.icon,
          members: bucket.clients.map(clientToMember),
          online: part.primaryRouterOnline,
          x: podRightX,
          y: lowerY,
          isCollapsed: Boolean(collapsed[bucket.key]),
        },
        nodes,
        pods,
        spotEdges,
      );
      wirelessPods.push(pod);
      lowerY += pod.h + podGapY;
    }
  }
  const lowerBottom = lowerY > lowerStartY ? lowerY - podGapY : lowerStartY;
  if (!collapsed.gateway && part.primaryDirectWired.length > 0 && tuckDirectUnderSwitches && directBox) {
    directPod = emitDirectPod(part, switchStartX, lowerBottom - directBox.h, collapsed, nodes, pods, spotEdges, switchSpanW);
  }

  const contentBottom = Math.max(upperBottom, lowerBottom, directPod ? directPod.y + directPod.h : 0, padY + ROUTER_H);
  const rootY = collapsed.gateway ? 180 : Math.round((padY + contentBottom) / 2);
  const upperCenterY = hasUpperPods || switchCount > 0 ? Math.round((padY + upperBottom) / 2) : rootY;

  const totalDown = snap.router.wan1DownMbps;
  const totalUp = snap.router.wan1UpMbps;
  const wanNode: TopoNode = {
    id: "isp",
    x: wanX,
    y: rootY,
    cardW: WAN_W,
    cardH: WAN_H,
    title: "Internet (WAN)",
    subtitle: snap.router.wanPublicIp || snap.router.wanIp || undefined,
    kind: "isp",
    carrierId: snap.router.ispCarrierId,
    rxMbps: totalDown,
    txMbps: totalUp,
    online: snap.wanOnline,
  };
  const modemNode: TopoNode | null = om
    ? {
        id: om.id,
        x: modemX,
        y: rootY,
        cardW: MODEM_W,
        cardH: MODEM_H,
        title: om.name,
        model: om.model,
        subtitle: om.ip,
        kind: "modem",
        rxMbps: totalDown,
        txMbps: totalUp,
        online: om.online,
      }
    : null;
  const routerNode: TopoNode = {
    id: part.primaryRouterId,
    x: routerX,
    y: rootY,
    cardW: ROUTER_W,
    cardH: ROUTER_H,
    title: part.primaryRouterTitle,
    model: part.primaryRouterModel,
    subtitle: part.primaryRouterSubtitle,
    kind: "ap",
    rxMbps: totalDown,
    txMbps: totalUp,
    online: part.primaryRouterOnline,
    clientId: part.primaryRouterClientId,
    collapsibleKey: "gateway",
    collapsedCount: part.totalOnlineInView,
  };
  nodes.unshift(...(modemNode ? [wanNode, modemNode, routerNode] : [wanNode, routerNode]));

  if (modemNode && om) {
    const eWanModem: TopoEdge = {
      id: "e-isp-modem",
      from: "isp",
      to: modemNode.id,
      x1: wanX + WAN_W / 2,
      y1: rootY,
      x2: modemX - MODEM_W / 2,
      y2: rootY,
      rxMbps: totalDown,
      txMbps: totalUp,
      label: om.uplinkLabel,
    };
    const eModemRouter: TopoEdge = {
      id: "e-modem-primary",
      from: modemNode.id,
      to: part.primaryRouterId,
      x1: modemX + MODEM_W / 2,
      y1: rootY,
      x2: routerX - ROUTER_W / 2,
      y2: rootY,
      rxMbps: totalDown,
      txMbps: totalUp,
      label: om.downlinkPortLabel,
    };
    edges.push(eWanModem, eModemRouter);
    spotEdges.push(eWanModem, eModemRouter);
  } else {
    const eWanRouter: TopoEdge = {
      id: "e-isp-primary",
      from: "isp",
      to: part.primaryRouterId,
      x1: wanX + WAN_W / 2,
      y1: rootY,
      x2: routerX - ROUTER_W / 2,
      y2: rootY,
      rxMbps: totalDown,
      txMbps: totalUp,
    };
    edges.push(eWanRouter);
    spotEdges.push(eWanRouter);
  }

  if (!collapsed.gateway) {
    const swNodeById = new Map<string, TopoNode>();
    part.switches.forEach((sw, idx) => {
      const cx = switchStartX + idx * switchStepX + SWITCH_W / 2;
      const node: TopoNode = {
        id: sw.id,
        x: cx,
        y: upperCenterY,
        cardW: SWITCH_W,
        cardH: SWITCH_H,
        title: sw.name,
        model: sw.model,
        subtitle: sw.ip,
        portLabel: sw.uplinkPortLabel,
        kind: "switch",
        rxMbps: sw.rxMbps,
        txMbps: sw.txMbps,
        online: sw.online,
        clientId: sw.clientId,
      };
      swNodeById.set(sw.id, node);
      nodes.push(node);
    });

    for (const sw of part.switches) {
      const toNode = swNodeById.get(sw.id)!;
      const fromNode = swNodeById.get(sw.uplink) ?? routerNode;
      const fromW = fromNode.cardW ?? ROUTER_W;
      const e: TopoEdge = {
        id: `e-${fromNode.id}-${sw.id}`,
        from: fromNode.id,
        to: sw.id,
        x1: fromNode.x + fromW / 2,
        y1: fromNode.y,
        x2: toNode.x - SWITCH_W / 2,
        y2: toNode.y,
        rxMbps: sw.rxMbps,
        txMbps: sw.txMbps,
      };
      edges.push(e);
      spotEdges.push(e);
    }

    for (const { sourceId, pod } of upperPodEntries) {
      const fromNode = swNodeById.get(sourceId) ?? routerNode;
      const fromW = fromNode.cardW ?? ROUTER_W;
      const e: TopoEdge = {
        id: `e-${fromNode.id}-${pod.id}`,
        from: fromNode.id,
        to: pod.id,
        x1: fromNode.x + fromW / 2,
        y1: fromNode.y,
        x2: pod.x,
        y2: pod.y + pod.h / 2,
        rxMbps: pod.rxMbps,
        txMbps: pod.txMbps,
      };
      edges.push(e);
      spotEdges.push(e);
    }

    if (directPod) {
      const e: TopoEdge = {
        id: `e-primary-${directPod.id}`,
        from: part.primaryRouterId,
        to: directPod.id,
        x1: routerX + ROUTER_W / 2,
        y1: rootY,
        x2: directPod.x,
        y2: directPod.y + directPod.h / 2,
        rxMbps: directPod.rxMbps,
        txMbps: directPod.txMbps,
      };
      edges.push(e);
      spotEdges.push(e);
    }

    for (const pod of wirelessPods) {
      const e: TopoEdge = {
        id: `e-primary-${pod.id}`,
        from: part.primaryRouterId,
        to: pod.id,
        x1: routerX + ROUTER_W / 2,
        y1: rootY,
        x2: pod.x,
        y2: pod.y + pod.h / 2,
        rxMbps: pod.rxMbps,
        txMbps: pod.txMbps,
      };
      edges.push(e);
      spotEdges.push(e);
    }
  }

  const maxRight = Math.max(
    pods.reduce((m, p) => Math.max(m, p.x + p.w), routerX + ROUTER_W / 2),
    switchCount > 0 ? switchStartX + switchSpanW : 0,
  );
  return {
    nodes,
    edges,
    pods,
    spotEdges,
    right: maxRight,
    canvasW: Math.round(maxRight + padX),
    canvasH: collapsed.gateway ? 340 : Math.round(Math.max(contentBottom + padY, 440)),
  };
}

export function buildCascadeVerticalGraph(input: BuildGraphInput): CascadeGraphResult {
  const { snap, groupBy, livingGroups, wiredDirect, bedroomClients, collapsed } = input;
  const visibleClients = [...wiredDirect, ...livingGroups.flatMap((g) => g.clients), ...bedroomClients];
  const part = partitionCascadeTopology(snap, visibleClients, groupBy, input);
  const nodes: TopoNode[] = [];
  const edges: TopoEdge[] = [];
  const pods: TopoClusterPod[] = [];
  const spotEdges: TopoEdge[] = [];

  const padX = 28;
  const padY = 28;
  const colGap = 28;
  const gapY = 16;

  // Measure left column (wired switch cascade + hosts) and right column (direct + wireless).
  const om = part.opticalModem;
  const modemY = om ? padY + WAN_H + 34 + MODEM_H / 2 : 0;
  const routerY = om ? padY + WAN_H + 34 + MODEM_H + 38 + ROUTER_H / 2 : padY + WAN_H + 34 + ROUTER_H / 2;
  const leftPods: Array<{ sourceId: string; pod: TopoClusterPod }> = [];
  const rightPods: TopoClusterPod[] = [];

  let leftY = routerY + ROUTER_H / 2 + 46;
  const swStartY = leftY;
  const swNodes: TopoNode[] = [];
  let leftColW = SWITCH_W;
  let rightColW = POD_COLLAPSED_W;

  if (!collapsed.gateway) {
    part.switches.forEach((sw, idx) => {
      const cy = swStartY + idx * (SWITCH_H + 30) + SWITCH_H / 2;
      swNodes.push({
        id: sw.id,
        x: 0,
        y: cy,
        cardW: SWITCH_W,
        cardH: SWITCH_H,
        title: sw.name,
        model: sw.model,
        subtitle: sw.ip,
        portLabel: sw.uplinkPortLabel,
        kind: "switch",
        rxMbps: sw.rxMbps,
        txMbps: sw.txMbps,
        online: sw.online,
        clientId: sw.clientId,
      });
    });
    if (part.switches.length > 0) {
      leftY = swStartY + part.switches.length * (SWITCH_H + 30) + 12;
    }
    for (const sw of part.switches) {
      if (sw.wiredClients.length > 0) {
        const key = `sw-wired:${sw.id}`;
        const box = measureBox(sw.wiredClients.length, Boolean(collapsed[key]));
        leftColW = Math.max(leftColW, box.w);
      }
      for (const vh of sw.vhosts) {
        const box = measureBox(vh.members.length, Boolean(collapsed[`vhost:${vh.id}`]), POD_HV_HEADER_H);
        leftColW = Math.max(leftColW, box.w);
      }
    }
    for (const b of part.wirelessBuckets) {
      rightColW = Math.max(rightColW, measureBox(b.clients.length, Boolean(collapsed[b.key])).w);
    }
    if (part.primaryDirectWired.length > 0) {
      rightColW = Math.max(rightColW, measureBox(part.primaryDirectWired.length, Boolean(collapsed["primary-direct"])).w);
    }
  }

  const leftColX = padX;
  const rightColX = leftColX + leftColW + colGap;
  const totalW = Math.max(rightColX + rightColW + padX, 760);
  const center = Math.round(totalW / 2);

  const wanNode: TopoNode = {
    id: "isp",
    x: center,
    y: padY + WAN_H / 2,
    cardW: WAN_W,
    cardH: WAN_H,
    title: "Internet (WAN)",
    subtitle: snap.router.wanPublicIp || snap.router.wanIp || undefined,
    kind: "isp",
    carrierId: snap.router.ispCarrierId,
    rxMbps: snap.router.wan1DownMbps,
    txMbps: snap.router.wan1UpMbps,
    online: snap.wanOnline,
  };
  const modemNode: TopoNode | null = om
    ? {
        id: om.id,
        x: center,
        y: modemY,
        cardW: MODEM_W,
        cardH: MODEM_H,
        title: om.name,
        model: om.model,
        subtitle: om.ip,
        kind: "modem",
        rxMbps: snap.router.wan1DownMbps,
        txMbps: snap.router.wan1UpMbps,
        online: om.online,
      }
    : null;
  const routerNode: TopoNode = {
    id: part.primaryRouterId,
    x: center,
    y: routerY,
    cardW: ROUTER_W,
    cardH: ROUTER_H,
    title: part.primaryRouterTitle,
    model: part.primaryRouterModel,
    subtitle: part.primaryRouterSubtitle,
    kind: "ap",
    rxMbps: snap.router.wan1DownMbps,
    txMbps: snap.router.wan1UpMbps,
    online: part.primaryRouterOnline,
    clientId: part.primaryRouterClientId,
    collapsibleKey: "gateway",
    collapsedCount: part.totalOnlineInView,
  };
  nodes.push(...(modemNode ? [wanNode, modemNode, routerNode] : [wanNode, routerNode]));
  if (modemNode && om) {
    const eWanModem: TopoEdge = {
      id: "e-isp-modem",
      from: "isp",
      to: modemNode.id,
      x1: center,
      y1: wanNode.y + WAN_H / 2,
      x2: center,
      y2: modemY - MODEM_H / 2,
      rxMbps: snap.router.wan1DownMbps,
      txMbps: snap.router.wan1UpMbps,
      label: om.uplinkLabel,
    };
    const eModemRouter: TopoEdge = {
      id: "e-modem-primary",
      from: modemNode.id,
      to: part.primaryRouterId,
      x1: center,
      y1: modemY + MODEM_H / 2,
      x2: center,
      y2: routerY - ROUTER_H / 2,
      rxMbps: snap.router.wan1DownMbps,
      txMbps: snap.router.wan1UpMbps,
      label: om.downlinkPortLabel,
    };
    edges.push(eWanModem, eModemRouter);
    spotEdges.push(eWanModem, eModemRouter);
  } else {
    const eWan: TopoEdge = {
      id: "e-isp-primary",
      from: "isp",
      to: part.primaryRouterId,
      x1: center,
      y1: wanNode.y + WAN_H / 2,
      x2: center,
      y2: routerY - ROUTER_H / 2,
      rxMbps: snap.router.wan1DownMbps,
      txMbps: snap.router.wan1UpMbps,
    };
    edges.push(eWan);
    spotEdges.push(eWan);
  }

  if (!collapsed.gateway) {
    const swCenterX = leftColX + leftColW / 2;
    const swNodeMap = new Map<string, TopoNode>();
    for (const sn of swNodes) {
      sn.x = swCenterX;
      swNodeMap.set(sn.id, sn);
      nodes.push(sn);
    }
    for (const sw of part.switches) {
      const toNode = swNodeMap.get(sw.id)!;
      const fromNode = swNodeMap.get(sw.uplink) ?? routerNode;
      const fromH = fromNode.cardH ?? ROUTER_H;
      const e: TopoEdge = {
        id: `e-${fromNode.id}-${sw.id}`,
        from: fromNode.id,
        to: sw.id,
        x1: fromNode.x,
        y1: fromNode.y + fromH / 2,
        x2: toNode.x,
        y2: toNode.y - SWITCH_H / 2,
        rxMbps: sw.rxMbps,
        txMbps: sw.txMbps,
      };
      edges.push(e);
      spotEdges.push(e);
    }
    for (const sw of part.switches) {
      if (sw.wiredClients.length > 0) {
        const key = `sw-wired:${sw.id}`;
        const pod = emitMemberPod(
          {
            id: `pod-${key}`,
            collapsibleKey: key,
            title: tr("有线终端"),
            color: "var(--u5-ok)",
            icon: "wired",
            members: sw.wiredClients.map(clientToMember),
            online: sw.online,
            x: leftColX,
            y: leftY,
            isCollapsed: Boolean(collapsed[key]),
          },
          nodes,
          pods,
          spotEdges,
        );
        leftPods.push({ sourceId: sw.id, pod });
        leftY += pod.h + gapY;
      }
      for (const vh of sw.vhosts) {
        if (vh.members.length === 0) continue;
        const key = `vhost:${vh.id}`;
        const pod = emitMemberPod(
          {
            id: `pod-${key}`,
            collapsibleKey: key,
            title: vh.name,
            subtitle: vh.ip,
            color: "var(--u5-blue)",
            glyphKind: "hypervisor",
            accent: "hypervisor",
            hostClientId: vh.hostClientId,
            members: vh.members,
            online: vh.online,
            x: leftColX,
            y: leftY,
            isCollapsed: Boolean(collapsed[key]),
          },
          nodes,
          pods,
          spotEdges,
        );
        leftPods.push({ sourceId: sw.id, pod });
        leftY += pod.h + gapY;
      }
    }
    for (const { sourceId, pod } of leftPods) {
      const fromNode = swNodeMap.get(sourceId) ?? routerNode;
      const fromH = fromNode.cardH ?? ROUTER_H;
      const e: TopoEdge = {
        id: `e-${fromNode.id}-${pod.id}`,
        from: fromNode.id,
        to: pod.id,
        x1: fromNode.x,
        y1: fromNode.y + fromH / 2,
        x2: pod.x + pod.w / 2,
        y2: pod.y,
        rxMbps: pod.rxMbps,
        txMbps: pod.txMbps,
      };
      edges.push(e);
      spotEdges.push(e);
    }

    let rightY = swStartY;
    if (part.primaryDirectWired.length > 0) {
      const dp = emitDirectPod(part, rightColX, rightY, collapsed, nodes, pods, spotEdges);
      rightPods.push(dp);
      rightY += dp.h + gapY;
    }
    for (const bucket of part.wirelessBuckets) {
      const pod = emitMemberPod(
        {
          id: `pod-${bucket.key}`,
          collapsibleKey: bucket.key,
          title: bucket.label,
          color: bucket.color,
          icon: bucket.icon,
          members: bucket.clients.map(clientToMember),
          online: part.primaryRouterOnline,
          x: rightColX,
          y: rightY,
          isCollapsed: Boolean(collapsed[bucket.key]),
        },
        nodes,
        pods,
        spotEdges,
      );
      rightPods.push(pod);
      rightY += pod.h + gapY;
    }
    for (const pod of rightPods) {
      const e: TopoEdge = {
        id: `e-primary-${pod.id}`,
        from: part.primaryRouterId,
        to: pod.id,
        x1: center,
        y1: routerY + ROUTER_H / 2,
        x2: pod.x + pod.w / 2,
        y2: pod.y,
        rxMbps: pod.rxMbps,
        txMbps: pod.txMbps,
      };
      edges.push(e);
      spotEdges.push(e);
    }
  }

  const maxBottom = pods.reduce((m, p) => Math.max(m, p.y + p.h), routerY + ROUTER_H / 2);
  return {
    nodes,
    edges,
    pods,
    spotEdges,
    right: totalW,
    canvasW: Math.round(totalW),
    canvasH: collapsed.gateway ? 320 : Math.round(maxBottom + 28),
  };
}

export { hasConfiguredTopologyCascade };
