import { tr } from "../../i18n/index.ts";
import type { ApRadioNode, ClientDevice, NetworkSnapshot } from "../../types/network";
import { phoneTree } from "../../components/observe/topologyLayout";
import {
  buildBuckets,
  formatClientCompactLink,
  formatClientLinkTag,
  hasConfiguredTopologyCascade,
  isInfraServerClient,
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
import { buildCascadeHorizontalGraph, buildCascadeVerticalGraph } from "./topologyCascadeBuilder";

interface ApBranchModel {
  ap: ApRadioNode;
  clientId?: string;
  clients: ClientDevice[];
  buckets: LivingBucketModel[];
  rxMbps?: number;
  txMbps?: number;
  isMesh: boolean;
}

interface BucketLayout {
  group: LivingBucketModel;
  center: number;
  leafPositions: number[];
  visibleClients: ClientDevice[];
}

interface ApLayout {
  branch: ApBranchModel;
  center: number;
  bucketLayouts: BucketLayout[];
}

interface LayoutMetrics {
  pitch: number;
  ssidGap: number;
  apGap: number;
  wiredGap: number;
  startCursor: number;
}

export interface TopologyGraphResult {
  nodes: TopoNode[];
  edges: TopoEdge[];
  pods: TopoClusterPod[];
  spotEdges: TopoEdge[];
  right: number;
  canvasW: number;
  canvasH: number;
}

const POD_CARD_W = 248;
const POD_CARD_H = 62;
const POD_COL_GAP = 10;
const POD_ROW_GAP = 8;
const POD_PAD_X = 12;
const POD_HEADER_H = 38;
const POD_PAD_BOTTOM = 10;
const POD_COLLAPSED_W = 264;
const POD_COLLAPSED_H = 44;

const WAN_W = 160;
const WAN_H = 108;
const GW_W = 192;
const GW_H = 118;
const AP_W = 192;
const AP_H = 118;

function partitionByApNodes(
  snap: NetworkSnapshot,
  wirelessClients: ClientDevice[],
  groupBy: TopologyGroupBy,
) {
  const apNodes = snap.apNodes ?? [];
  if (apNodes.length === 0) {
    return { apBranches: [] as ApBranchModel[], directBuckets: buildBuckets(wirelessClients, groupBy) };
  }

  const clientsByAp = new Map<string, ClientDevice[]>();
  const unassigned: ClientDevice[] = [];
  const apIds = new Set(apNodes.map((a) => a.id));

  for (const c of wirelessClients) {
    if (c.uplinkNodeId && apIds.has(c.uplinkNodeId)) {
      const list = clientsByAp.get(c.uplinkNodeId) ?? [];
      list.push(c);
      clientsByAp.set(c.uplinkNodeId, list);
    } else {
      unassigned.push(c);
    }
  }

  const apBranches: ApBranchModel[] = apNodes.map((ap, idx) => {
    const clients = clientsByAp.get(ap.id) ?? [];
    const buckets = buildBuckets(clients, groupBy).map((b) => ({
      ...b,
      key: idx === 0 ? b.key : `${ap.id}:${b.key}`,
    }));
    const rates = measuredRates(clients);
    const matchedClient = snap.clients.find(
      (c) => (ap.mac && c.mac.toLowerCase() === ap.mac.toLowerCase()) || c.id === ap.id,
    );
    const isMesh = /mesh|无线/i.test(`${ap.model} ${ap.backhaul}`);
    return { ap, clientId: matchedClient?.id, clients, buckets, ...rates, isMesh };
  });

  return { apBranches, directBuckets: buildBuckets(unassigned, groupBy) };
}

function splitWiredBuckets(wiredDirect: ClientDevice[]): LivingBucketModel[] {
  if (wiredDirect.length === 0) return [];
  const infra = wiredDirect.filter(isInfraServerClient);
  const plain = wiredDirect.filter((c) => !isInfraServerClient(c));
  const out: LivingBucketModel[] = [];
  if (infra.length > 0) {
    out.push({
      key: "router-infra",
      label: tr("服务器与虚拟化"),
      badge: tr("服务器与虚拟化"),
      color: "var(--u5-blue)",
      icon: "server",
      clients: infra,
      ...measuredRates(infra),
    });
  }
  if (plain.length > 0) {
    const label = infra.length > 0 ? tr("有线终端") : tr("有线直连 (ETH)");
    out.push({
      key: "router-wired",
      label,
      badge: label,
      color: "var(--u5-ok)",
      icon: "wired",
      clients: plain,
      ...measuredRates(plain),
    });
  }
  return out;
}

function measurePodBox(bucket: LivingBucketModel, isCollapsed: boolean) {
  const count = bucket.clients.length;
  if (isCollapsed || count === 0) {
    return { w: POD_COLLAPSED_W, h: POD_COLLAPSED_H, cols: 1, rows: 0 };
  }
  const cols = podColumns(count);
  const rows = Math.ceil(count / cols);
  const w = POD_PAD_X * 2 + cols * POD_CARD_W + (cols - 1) * POD_COL_GAP;
  const h = POD_HEADER_H + rows * POD_CARD_H + (rows - 1) * POD_ROW_GAP + POD_PAD_BOTTOM;
  return { w, h, cols, rows };
}

function makeApSubtitle(ap: ApRadioNode): string | undefined {
  const parts: string[] = [];
  if (ap.ip) parts.push(ap.ip);
  const chParts: string[] = [];
  if (ap.channel5g) chParts.push("5G");
  if (ap.channel24g) chParts.push("2.4G");
  if (chParts.length > 0) parts.push(chParts.join("/"));
  if (parts.length === 0 && ap.location) parts.push(ap.location);
  return parts.length > 0 ? parts.join("  ") : undefined;
}

function emitPod(
  bucket: LivingBucketModel,
  x: number,
  y: number,
  isCollapsed: boolean,
  online: boolean,
  nodes: TopoNode[],
  pods: TopoClusterPod[],
  spotEdges: TopoEdge[],
) {
  const box = measurePodBox(bucket, isCollapsed);
  const podId = `pod-${bucket.key}`;
  const clientNodeIds: string[] = [];
  if (!isCollapsed) {
    bucket.clients.forEach((c, idx) => {
      const col = idx % box.cols;
      const row = Math.floor(idx / box.cols);
      const cx = x + POD_PAD_X + col * (POD_CARD_W + POD_COL_GAP) + POD_CARD_W / 2;
      const cy = y + POD_HEADER_H + row * (POD_CARD_H + POD_ROW_GAP) + POD_CARD_H / 2;
      clientNodeIds.push(c.id);
      nodes.push({
        id: c.id,
        x: cx,
        y: cy,
        title: c.alias || c.name,
        ip: c.ip || undefined,
        linkTag: formatClientCompactLink(c),
        band: c.band,
        signalDbm: c.signalDbm,
        podId,
        cardW: POD_CARD_W,
        cardH: POD_CARD_H,
        kind: c.kind,
        rxMbps: c.rxMbps,
        txMbps: c.txMbps,
        online: c.online,
        clientId: c.id,
      });
      spotEdges.push({
        id: `spot-${podId}-${c.id}`,
        from: podId,
        to: c.id,
        x1: x + box.w / 2,
        y1: y + box.h / 2,
        x2: cx,
        y2: cy,
        rxMbps: c.rxMbps,
        txMbps: c.txMbps,
      });
    });
  }
  const pod: TopoClusterPod = {
    id: podId,
    collapsibleKey: bucket.key,
    title: bucket.label,
    count: bucket.clients.length,
    color: bucket.color,
    icon: bucket.icon,
    x,
    y,
    w: box.w,
    h: box.h,
    cols: box.cols,
    collapsed: isCollapsed,
    rxMbps: bucket.rxMbps,
    txMbps: bucket.txMbps,
    online,
    clientNodeIds,
  };
  pods.push(pod);
  nodes.push({
    id: podId,
    x: x + box.w / 2,
    y: y + box.h / 2,
    title: bucket.label,
    kind: "ssid",
    podId,
    rxMbps: bucket.rxMbps,
    txMbps: bucket.txMbps,
    online,
    collapsibleKey: bucket.key,
    collapsedCount: bucket.clients.length,
  });
  return pod;
}

function buildDesktopHorizontalPodGraph(input: BuildGraphInput): TopologyGraphResult {
  if (hasConfiguredTopologyCascade(input.snap.topologyLayout)) {
    return buildCascadeHorizontalGraph(input);
  }
  const { snap, groupBy, livingGroups, wiredDirect, bedroomClients, onlineCount, collapsed } = input;
  const nodes: TopoNode[] = [];
  const edges: TopoEdge[] = [];
  const pods: TopoClusterPod[] = [];
  const spotEdges: TopoEdge[] = [];
  const totalDown = snap.router.wan1DownMbps;
  const totalUp = snap.router.wan1UpMbps;

  const allWireless = [...livingGroups.flatMap((g) => g.clients), ...bedroomClients];
  const { apBranches, directBuckets } = partitionByApNodes(snap, allWireless, groupBy);
  const gwDirectBuckets = [...splitWiredBuckets(wiredDirect), ...directBuckets];
  const hasAp = apBranches.length > 0;

  const padY = 28;
  const padX = 32;
  const podGapY = 16;
  const sectionGapY = 28;
  const apGapY = 24;

  const wanX = padX + WAN_W / 2;
  const gwX = wanX + WAN_W / 2 + 56 + GW_W / 2;
  const apX = gwX + GW_W / 2 + 56 + AP_W / 2;
  const podLeftX = hasAp ? apX + AP_W / 2 + 58 : gwX + GW_W / 2 + 64;

  let curY = padY;
  let directBottom = padY;
  const directPods: TopoClusterPod[] = [];

  if (!collapsed.gateway && gwDirectBuckets.length > 0) {
    gwDirectBuckets.forEach((bucket, idx) => {
      if (idx > 0) curY += podGapY;
      const isCol = Boolean(collapsed[bucket.key]);
      const pod = emitPod(bucket, podLeftX, curY, isCol, true, nodes, pods, spotEdges);
      directPods.push(pod);
      curY += pod.h;
    });
    directBottom = curY;
  }

  const apEntries: Array<{ branch: ApBranchModel; apY: number; pods: TopoClusterPod[] }> = [];
  if (!collapsed.gateway && apBranches.length > 0) {
    if (directPods.length > 0) curY += sectionGapY;
    const apSectionStart = curY;
    apBranches.forEach((branch, idx) => {
      if (idx > 0) curY += apGapY;
      const bStart = curY;
      const bPods: TopoClusterPod[] = [];
      if (!collapsed[branch.ap.id] && branch.buckets.length > 0) {
        branch.buckets.forEach((bucket, bIdx) => {
          if (bIdx > 0) curY += podGapY;
          const isCol = Boolean(collapsed[bucket.key]);
          const pod = emitPod(bucket, podLeftX, curY, isCol, branch.ap.online, nodes, pods, spotEdges);
          bPods.push(pod);
          curY += pod.h;
        });
      }
      const bSpan = curY - bStart;
      const apY = bSpan >= AP_H ? bStart + bSpan / 2 : bStart + AP_H / 2;
      if (bSpan < AP_H) curY = bStart + AP_H;
      apEntries.push({ branch, apY, pods: bPods });
    });
    void apSectionStart;
  }

  const contentBottom = Math.max(curY, padY + GW_H);
  let gwY = (padY + contentBottom) / 2;
  // Place gateway near the horizontal corridor between wired direct pods and AP branches so curves never cross AP cards.
  if (!collapsed.gateway && directPods.length > 0 && apEntries.length > 0) {
    gwY = directBottom + sectionGapY / 2;
  } else if (collapsed.gateway) {
    gwY = 180;
  }

  const wanNode: TopoNode = {
    id: "isp",
    x: wanX,
    y: gwY,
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
  const gwNode: TopoNode = {
    id: "gateway",
    x: gwX,
    y: gwY,
    cardW: GW_W,
    cardH: GW_H,
    title: resolveGatewayTitle(snap.router),
    subtitle: snap.router.gatewayIp || undefined,
    kind: "gateway",
    rxMbps: totalDown,
    txMbps: totalUp,
    online: true,
    collapsibleKey: "gateway",
    collapsedCount: onlineCount,
  };
  nodes.unshift(wanNode, gwNode);

  const eIspGw: TopoEdge = {
    id: "e-isp-gw",
    from: "isp",
    to: "gateway",
    x1: wanX + WAN_W / 2,
    y1: gwY,
    x2: gwX - GW_W / 2,
    y2: gwY,
    rxMbps: totalDown,
    txMbps: totalUp,
  };
  edges.push(eIspGw);
  spotEdges.push(eIspGw);

  if (!collapsed.gateway) {
    for (const pod of directPods) {
      const e: TopoEdge = {
        id: `e-gw-${pod.collapsibleKey}`,
        from: "gateway",
        to: pod.id,
        x1: gwX + GW_W / 2,
        y1: gwY,
        x2: pod.x,
        y2: pod.y + pod.h / 2,
        rxMbps: pod.rxMbps,
        txMbps: pod.txMbps,
      };
      edges.push(e);
      spotEdges.push(e);
    }
    for (const entry of apEntries) {
      const { branch, apY, pods: bPods } = entry;
      const apNode: TopoNode = {
        id: branch.ap.id,
        x: apX,
        y: apY,
        cardW: AP_W,
        cardH: AP_H,
        title: branch.ap.name || branch.ap.id,
        subtitle: makeApSubtitle(branch.ap),
        kind: branch.isMesh ? "mesh" : "ap",
        rxMbps: branch.rxMbps,
        txMbps: branch.txMbps,
        online: branch.ap.online,
        clientId: branch.clientId,
        collapsibleKey: branch.ap.id,
        collapsedCount: branch.clients.length,
      };
      nodes.push(apNode);
      const eGwAp: TopoEdge = {
        id: `e-gw-${branch.ap.id}`,
        from: "gateway",
        to: apNode.id,
        x1: gwX + GW_W / 2,
        y1: gwY,
        x2: apX - AP_W / 2,
        y2: apY,
        rxMbps: branch.rxMbps,
        txMbps: branch.txMbps,
        isWirelessMesh: branch.isMesh,
      };
      edges.push(eGwAp);
      spotEdges.push(eGwAp);
      for (const pod of bPods) {
        const eApPod: TopoEdge = {
          id: `e-ap-${branch.ap.id}-${pod.collapsibleKey}`,
          from: apNode.id,
          to: pod.id,
          x1: apX + AP_W / 2,
          y1: apY,
          x2: pod.x,
          y2: pod.y + pod.h / 2,
          rxMbps: pod.rxMbps,
          txMbps: pod.txMbps,
        };
        edges.push(eApPod);
        spotEdges.push(eApPod);
      }
    }
  }

  const maxRight = pods.reduce((m, p) => Math.max(m, p.x + p.w), gwX + GW_W / 2);
  const canvasW = Math.round(maxRight + padX);
  const canvasH = collapsed.gateway ? 360 : Math.round(Math.max(contentBottom + padY, 420));
  return { nodes, edges, pods, spotEdges, right: maxRight, canvasW, canvasH };
}

function buildDesktopVerticalPodGraph(input: BuildGraphInput): TopologyGraphResult {
  if (hasConfiguredTopologyCascade(input.snap.topologyLayout)) {
    return buildCascadeVerticalGraph(input);
  }
  const { snap, groupBy, livingGroups, wiredDirect, bedroomClients, onlineCount, collapsed } = input;
  const nodes: TopoNode[] = [];
  const edges: TopoEdge[] = [];
  const pods: TopoClusterPod[] = [];
  const spotEdges: TopoEdge[] = [];
  const totalDown = snap.router.wan1DownMbps;
  const totalUp = snap.router.wan1UpMbps;

  const allWireless = [...livingGroups.flatMap((g) => g.clients), ...bedroomClients];
  const { apBranches, directBuckets } = partitionByApNodes(snap, allWireless, groupBy);
  const gwDirectBuckets = [...splitWiredBuckets(wiredDirect), ...directBuckets];

  const padX = 36;
  const podGapX = 20;
  const wanY = 66;
  const gwY = 204;
  const rowDirectY = 342;
  const apY = 342;
  const apPodsY = 492;

  let curX = padX;
  const directPods: TopoClusterPod[] = [];
  if (!collapsed.gateway) {
    for (const bucket of gwDirectBuckets) {
      const pod = emitPod(bucket, curX, rowDirectY, Boolean(collapsed[bucket.key]), true, nodes, pods, spotEdges);
      directPods.push(pod);
      curX += pod.w + podGapX;
    }
  }

  const apEntries: Array<{ branch: ApBranchModel; apX: number; pods: TopoClusterPod[] }> = [];
  if (!collapsed.gateway) {
    for (const branch of apBranches) {
      const startX = curX;
      const bPods: TopoClusterPod[] = [];
      if (!collapsed[branch.ap.id] && branch.buckets.length > 0) {
        branch.buckets.forEach((bucket, idx) => {
          if (idx > 0) curX += podGapX;
          const pod = emitPod(bucket, curX, apPodsY, Boolean(collapsed[bucket.key]), branch.ap.online, nodes, pods, spotEdges);
          bPods.push(pod);
          curX += pod.w;
        });
      }
      const span = Math.max(AP_W, curX - startX);
      const centerX = startX + span / 2;
      curX = startX + span + podGapX;
      apEntries.push({ branch, apX: centerX, pods: bPods });
    }
  }

  const maxRight = Math.max(curX - podGapX + padX, 720);
  const center = collapsed.gateway ? maxRight / 2 : maxRight / 2;

  nodes.unshift(
    {
      id: "isp",
      x: center,
      y: wanY,
      cardW: WAN_W,
      cardH: WAN_H,
      title: "Internet (WAN)",
      subtitle: snap.router.wanPublicIp || snap.router.wanIp || undefined,
      kind: "isp",
      carrierId: snap.router.ispCarrierId,
      rxMbps: totalDown,
      txMbps: totalUp,
      online: snap.wanOnline,
    },
    {
      id: "gateway",
      x: center,
      y: gwY,
      cardW: GW_W,
      cardH: GW_H,
      title: resolveGatewayTitle(snap.router),
      subtitle: snap.router.gatewayIp || undefined,
      kind: "gateway",
      rxMbps: totalDown,
      txMbps: totalUp,
      online: true,
      collapsibleKey: "gateway",
      collapsedCount: onlineCount,
    },
  );

  const eIspGw: TopoEdge = {
    id: "e-isp-gw",
    from: "isp",
    to: "gateway",
    x1: center,
    y1: wanY + WAN_H / 2,
    x2: center,
    y2: gwY - GW_H / 2,
    rxMbps: totalDown,
    txMbps: totalUp,
  };
  edges.push(eIspGw);
  spotEdges.push(eIspGw);

  for (const pod of directPods) {
    const e: TopoEdge = {
      id: `e-gw-${pod.collapsibleKey}`,
      from: "gateway",
      to: pod.id,
      x1: center,
      y1: gwY + GW_H / 2,
      x2: pod.x + pod.w / 2,
      y2: pod.y,
      rxMbps: pod.rxMbps,
      txMbps: pod.txMbps,
    };
    edges.push(e);
    spotEdges.push(e);
  }
  for (const { branch, apX, pods: bPods } of apEntries) {
    nodes.push({
      id: branch.ap.id,
      x: apX,
      y: apY,
      cardW: AP_W,
      cardH: AP_H,
      title: branch.ap.name || branch.ap.id,
      subtitle: makeApSubtitle(branch.ap),
      kind: branch.isMesh ? "mesh" : "ap",
      rxMbps: branch.rxMbps,
      txMbps: branch.txMbps,
      online: branch.ap.online,
      clientId: branch.clientId,
      collapsibleKey: branch.ap.id,
      collapsedCount: branch.clients.length,
    });
    const eGwAp: TopoEdge = {
      id: `e-gw-${branch.ap.id}`,
      from: "gateway",
      to: branch.ap.id,
      x1: center,
      y1: gwY + GW_H / 2,
      x2: apX,
      y2: apY - AP_H / 2,
      rxMbps: branch.rxMbps,
      txMbps: branch.txMbps,
      isWirelessMesh: branch.isMesh,
    };
    edges.push(eGwAp);
    spotEdges.push(eGwAp);
    for (const pod of bPods) {
      const eApPod: TopoEdge = {
        id: `e-ap-${branch.ap.id}-${pod.collapsibleKey}`,
        from: branch.ap.id,
        to: pod.id,
        x1: apX,
        y1: apY + AP_H / 2,
        x2: pod.x + pod.w / 2,
        y2: pod.y,
        rxMbps: pod.rxMbps,
        txMbps: pod.txMbps,
      };
      edges.push(eApPod);
      spotEdges.push(eApPod);
    }
  }

  const maxBottom = pods.reduce((m, p) => Math.max(m, p.y + p.h), gwY + GW_H / 2);
  return {
    nodes,
    edges,
    pods,
    spotEdges,
    right: maxRight,
    canvasW: Math.round(maxRight),
    canvasH: collapsed.gateway ? 320 : Math.round(maxBottom + 36),
  };
}

function computeMobileTreeLayout(
  wiredDirect: ClientDevice[],
  directBuckets: LivingBucketModel[],
  apBranches: ApBranchModel[],
  collapsed: Record<string, boolean>,
  metrics: LayoutMetrics,
) {
  let cursor = metrics.startCursor;
  const anchorPositions: number[] = [];

  const hasWired = wiredDirect.length > 0 && !collapsed.gateway;
  const wiredVisible = hasWired && !collapsed["router-wired"] ? wiredDirect : [];
  let wiredCenter = cursor;
  const wiredLeafPositions: number[] = [];
  if (hasWired) {
    const blockSpan = (Math.max(1, wiredVisible.length) - 1) * metrics.pitch;
    wiredCenter = cursor + blockSpan / 2;
    anchorPositions.push(wiredCenter);
    for (let i = 0; i < wiredVisible.length; i++) wiredLeafPositions.push(cursor + i * metrics.pitch);
    cursor += blockSpan + metrics.pitch + metrics.wiredGap;
  }

  const directLayouts: BucketLayout[] = [];
  if (!collapsed.gateway && directBuckets.length > 0) {
    for (const g of directBuckets) {
      const vis = collapsed[g.key] ? [] : g.clients;
      const blockSpan = (Math.max(1, vis.length) - 1) * metrics.pitch;
      const center = cursor + blockSpan / 2;
      directLayouts.push({ group: g, center, leafPositions: vis.map((_, i) => cursor + i * metrics.pitch), visibleClients: vis });
      anchorPositions.push(center);
      cursor += blockSpan + metrics.pitch + metrics.ssidGap;
    }
  }

  const apLayouts: ApLayout[] = [];
  if (!collapsed.gateway && apBranches.length > 0) {
    for (const branch of apBranches) {
      const start = cursor;
      const bucketLayouts: BucketLayout[] = [];
      if (!collapsed[branch.ap.id] && branch.buckets.length > 0) {
        for (const g of branch.buckets) {
          const vis = collapsed[g.key] ? [] : g.clients;
          const blockSpan = (Math.max(1, vis.length) - 1) * metrics.pitch;
          bucketLayouts.push({ group: g, center: cursor + blockSpan / 2, leafPositions: vis.map((_, i) => cursor + i * metrics.pitch), visibleClients: vis });
          cursor += blockSpan + metrics.pitch + metrics.ssidGap;
        }
      } else {
        cursor += metrics.pitch + metrics.ssidGap;
      }
      const center = (start + Math.max(start, cursor - metrics.pitch - metrics.ssidGap)) / 2;
      apLayouts.push({ branch, center, bucketLayouts });
      anchorPositions.push(center);
      cursor += metrics.apGap - metrics.ssidGap;
    }
  }

  return { hasWired, wiredVisible, wiredCenter, wiredLeafPositions, directLayouts, apLayouts, anchorPositions, cursor };
}

function buildMobileOrientedGraph(input: BuildGraphInput, isVertical: boolean): TopologyGraphResult {
  const { snap, groupBy, livingGroups, wiredDirect, bedroomClients, onlineCount, collapsed } = input;
  const outNodes: TopoNode[] = [];
  const outEdges: TopoEdge[] = [];
  const totalDown = snap.router.wan1DownMbps;
  const totalUp = snap.router.wan1UpMbps;
  const { rxMbps: wiredDown, txMbps: wiredUp } = measuredRates(wiredDirect);
  const allWireless = [...livingGroups.flatMap((g) => g.clients), ...bedroomClients];
  const { apBranches, directBuckets } = partitionByApNodes(snap, allWireless, groupBy);
  const hasAp = apBranches.length > 0;
  const layout = computeMobileTreeLayout(
    wiredDirect,
    directBuckets,
    apBranches,
    collapsed,
    isVertical
      ? { pitch: 148, ssidGap: 48, apGap: 64, wiredGap: 64, startCursor: 96 }
      : { pitch: groupBy === "type" ? 106 : 94, ssidGap: 0, apGap: 8, wiredGap: 0, startCursor: 50 },
  );

  const rootPos = collapsed.gateway || layout.anchorPositions.length === 0
    ? 340
    : Math.round((Math.min(...layout.anchorPositions) + Math.max(...layout.anchorPositions)) / 2);
  const pt = (depth: number, spread: number) => (isVertical ? { x: spread, y: depth } : { x: depth, y: spread });
  const pushEdge = (id: string, from: TopoNode, to: TopoNode, fromOff: number, toOff: number, rxMbps?: number, txMbps?: number, isWirelessMesh?: boolean) => {
    outEdges.push({
      id, from: from.id, to: to.id,
      x1: isVertical ? from.x : from.x + fromOff,
      y1: isVertical ? from.y + fromOff : from.y - 14,
      x2: isVertical ? to.x : to.x - toOff,
      y2: isVertical ? to.y - toOff : to.y - 14,
      rxMbps, txMbps,
      ...(isWirelessMesh !== undefined ? { isWirelessMesh } : {}),
    });
  };

  const isp: TopoNode = { id: "isp", ...pt(isVertical ? 58 : 92, rootPos), title: "Internet (WAN)", kind: "isp", carrierId: snap.router.ispCarrierId, rxMbps: totalDown, txMbps: totalUp, online: snap.wanOnline };
  const gw: TopoNode = { id: "gateway", ...pt(isVertical ? 204 : 310, rootPos), title: resolveGatewayTitle(snap.router), kind: "gateway", rxMbps: totalDown, txMbps: totalUp, online: true, collapsibleKey: "gateway", collapsedCount: onlineCount };
  outNodes.push(isp, gw);
  pushEdge("e-isp-gw", isp, gw, isVertical ? 34 : 30, isVertical ? 34 : 46, totalDown, totalUp);

  const apDepth = isVertical ? 374 : 555;
  const directSsidDepth = isVertical ? 374 : hasAp ? 795 : 590;
  const apSsidDepth = isVertical ? 540 : 795;
  const directLeafDepth = isVertical ? 560 : hasAp ? 1075 : 880;
  const apLeafDepth = isVertical ? 716 : 1075;
  const appendLeaves = (parent: TopoNode, clients: ClientDevice[], positions: number[], depth: number, prefix: string, withSub: boolean) => {
    clients.forEach((c, idx) => {
      const leaf: TopoNode = { id: c.id, ...pt(depth, positions[idx]), title: c.alias || c.name, ...(withSub ? { subtitle: formatClientLinkTag(c) } : {}), kind: c.kind, rxMbps: c.rxMbps, txMbps: c.txMbps, online: c.online, clientId: c.id };
      outNodes.push(leaf);
      pushEdge(`${prefix}${c.id}`, parent, leaf, isVertical ? 38 : 84, 34, c.rxMbps, c.txMbps);
    });
  };

  if (!collapsed.gateway) {
    if (layout.hasWired) {
      const wn: TopoNode = { id: "ssid-router-wired", ...pt(directSsidDepth, layout.wiredCenter), title: tr("有线直连 (ETH)"), badge: tr("有线直连 (ETH)"), badgeColor: "var(--u5-blue)", badgeIcon: "wired", kind: "ssid", rxMbps: wiredDown, txMbps: wiredUp, online: true, collapsibleKey: "router-wired", collapsedCount: wiredDirect.length };
      outNodes.push(wn);
      pushEdge(isVertical ? "e-gw-wired-v" : "e-gw-wired", gw, wn, isVertical ? 52 : 56, isVertical ? 26 : 84, wiredDown, wiredUp);
      appendLeaves(wn, layout.wiredVisible, layout.wiredLeafPositions, directLeafDepth, isVertical ? "e-wv-" : "e-w-", false);
    }
    for (const dl of layout.directLayouts) {
      const sn: TopoNode = { id: `ssid-${dl.group.key}`, ...pt(directSsidDepth, dl.center), title: dl.group.label, badge: dl.group.label, badgeColor: dl.group.color, badgeIcon: dl.group.icon, kind: "ssid", rxMbps: dl.group.rxMbps, txMbps: dl.group.txMbps, online: true, collapsibleKey: dl.group.key, collapsedCount: dl.group.clients.length };
      outNodes.push(sn);
      pushEdge(`e-gw-${dl.group.key}`, gw, sn, isVertical ? 52 : 56, isVertical ? 26 : 84, dl.group.rxMbps, dl.group.txMbps);
      appendLeaves(sn, dl.visibleClients, dl.leafPositions, directLeafDepth, isVertical ? "e-dv-" : "e-d-", groupBy === "type");
    }
    for (const { branch, center, bucketLayouts } of layout.apLayouts) {
      const an: TopoNode = { id: branch.ap.id, ...pt(apDepth, center), title: branch.ap.name || branch.ap.id, subtitle: branch.ap.location || undefined, kind: branch.isMesh ? "mesh" : "ap", rxMbps: branch.rxMbps, txMbps: branch.txMbps, online: branch.ap.online, clientId: branch.clientId, collapsibleKey: branch.ap.id, collapsedCount: branch.clients.length };
      outNodes.push(an);
      pushEdge(`e-gw-${branch.ap.id}`, gw, an, isVertical ? 52 : 56, isVertical ? 38 : 30, branch.rxMbps, branch.txMbps, branch.isMesh);
      for (const sl of bucketLayouts) {
        const sn: TopoNode = { id: `ssid-${sl.group.key}`, ...pt(apSsidDepth, sl.center), title: sl.group.label, badge: sl.group.label, badgeColor: sl.group.color, badgeIcon: sl.group.icon, kind: "ssid", rxMbps: sl.group.rxMbps, txMbps: sl.group.txMbps, online: branch.ap.online, collapsibleKey: sl.group.key, collapsedCount: sl.group.clients.length };
        outNodes.push(sn);
        pushEdge(`e-ap-${branch.ap.id}-${sl.group.key}`, an, sn, isVertical ? 54 : 36, isVertical ? 28 : 84, sl.group.rxMbps, sl.group.txMbps);
        appendLeaves(sn, sl.visibleClients, sl.leafPositions, apLeafDepth, "e-s-", groupBy === "type");
      }
    }
  }
  const right = outNodes.reduce((m, n) => Math.max(m, n.x), gw.x);
  const sized = phoneTree(outNodes, outEdges, isVertical);
  return { nodes: outNodes, edges: outEdges, pods: [], spotEdges: outEdges, right, ...sized };
}

export function buildHorizontalGraph(input: BuildGraphInput): TopologyGraphResult {
  return input.narrow ? buildMobileOrientedGraph(input, false) : buildDesktopHorizontalPodGraph(input);
}

export function buildVerticalGraph(input: BuildGraphInput): TopologyGraphResult {
  return input.narrow ? buildMobileOrientedGraph(input, true) : buildDesktopVerticalPodGraph(input);
}

export function buildTopologyGraph(input: BuildGraphInput): TopologyGraphResult {
  return input.orientation === "horizontal" ? buildHorizontalGraph(input) : buildVerticalGraph(input);
}
