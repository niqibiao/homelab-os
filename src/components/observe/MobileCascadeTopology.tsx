import { tr } from "../../i18n/index.ts";
import { useMemo, useState } from "react";
import {
  IconCable as Cable,
  IconChevronRight as ChevronRight,
  IconHome as Home,
  IconLaptop as Laptop,
  IconRoute as RouteIcon,
  IconTv as Tv,
  IconWifi as Wifi,
} from "../v5/KubaiIcons";
import type { ClientDevice, NetworkSnapshot } from "../../types/network";
import { formatClientRate } from "../../engine/formatters";
import { wifiSignalTextClass } from "../../lib/signalTone";
import { IspCarrierLogo } from "../IspCarrierLogo";
import { HardwareGlyph } from "../HardwareGlyph";
import { TopologyCanvasView } from "../../features/topology/TopologyCanvasView";
import {
  filterTopologyClients,
  formatClientLinkTag,
  rateLabel,
  type LivingBucketModel,
  type TopologyGroupBy,
} from "../../features/topology/topologyTypes";
import {
  partitionCascadeTopology,
  type CascadeMemberModel,
  type CascadeOpticalModemModel,
} from "../../features/topology/topologyCascadeBuilder";

interface MobileCascadeTopologyProps {
  snap: NetworkSnapshot;
  groupBy: TopologyGroupBy;
  bandFilter: "all" | "wired" | "5g" | "2.4g" | "iot";
  query: string;
  onSelectClient: (clientId: string) => void;
  showOnline?: boolean;
  showOffline?: boolean;
  onlyActiveRate?: boolean;
  uplinkFilter?: "all" | "bedroom";
}

function BucketGlyph({ icon }: { icon?: LivingBucketModel["icon"] }) {
  if (icon === "personal") return <Laptop size={12} strokeWidth={2.2} />;
  if (icon === "media") return <Tv size={12} strokeWidth={2.2} />;
  if (icon === "iot") return <Home size={12} strokeWidth={2.2} />;
  if (icon === "wired") return <Cable size={12} strokeWidth={2.2} />;
  return <Wifi size={12} strokeWidth={2.2} />;
}

const LINK_W = 40;
const LINK_H = 30;

function FlowLink({ txMbps, rxMbps, label }: { txMbps?: number; rxMbps?: number; label?: string }) {
  const edges = useMemo(
    () => [{ id: "wan", from: "isp", to: "primary", x1: LINK_W / 2, y1: -10, x2: LINK_W / 2, y2: LINK_H + 10, rxMbps, txMbps }],
    [rxMbps, txMbps],
  );
  return (
    <div className="relative mx-auto flex w-full shrink-0 items-center justify-center" style={{ height: LINK_H }} aria-hidden={label ? undefined : "true"}>
      <div className="relative shrink-0" style={{ width: LINK_W, height: LINK_H }}>
        <TopologyCanvasView edges={edges} canvasW={LINK_W} canvasH={LINK_H} animating orientation="vertical" spotEdges={null} />
      </div>
      {label && (
        <span className="u5-mono absolute left-1/2 ml-5 -translate-y-0 rounded-[var(--u5-r-xs)] border border-[color-mix(in_srgb,var(--u5-blue)_30%,var(--u5-border))] bg-[var(--u5-surface)] px-1.5 py-0.5 text-[length:var(--u5-fs-xs)] font-semibold leading-none whitespace-nowrap text-[var(--u5-blue)]">
          {label}
        </span>
      )}
    </div>
  );
}

function MobileOpticalModemCard({ modem }: { modem: CascadeOpticalModemModel }) {
  return (
    <div className="u5-m-card flex min-h-[60px] items-center gap-3 px-3.5 py-2.5">
      <div className="shrink-0">
        <HardwareGlyph kind="modem" size="md" />
      </div>
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5">
          <span className="truncate text-[length:var(--u5-fs-md)] font-semibold text-[var(--u5-ink)]">
            {modem.name}
          </span>
          <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${modem.online ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-offline)]"}`} />
        </div>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
          {modem.model && <span className="truncate text-[var(--u5-ink-2)]">{modem.model}</span>}
          {modem.ip && <span className="u5-mono shrink-0">{modem.ip}</span>}
        </div>
      </div>
      <div className="u5-mono flex shrink-0 flex-col items-end gap-0.5 text-[length:var(--u5-fs-xs)]">
        <span className={modem.online ? "font-medium text-[var(--u5-ok)]" : "font-medium text-[var(--u5-offline)]"}>
          {modem.online ? tr("在线") : tr("离线")}
        </span>
        {typeof modem.latencyMs === "number" && Number.isFinite(modem.latencyMs) && (
          <span className="text-[var(--u5-ink-3)]">{Math.round(modem.latencyMs)} ms</span>
        )}
      </div>
    </div>
  );
}

function MemberRows({ members, onSelectClient }: { members: CascadeMemberModel[]; onSelectClient: (id: string) => void }) {
  return (
    <div className="divide-y divide-[var(--u5-hairline)] border-t border-[var(--u5-hairline)]">
      {members.map((m) => {
        const hasRate = (m.rxMbps ?? 0) + (m.txMbps ?? 0) > 0.0005;
        const clickable = Boolean(m.clientId);
        return (
          <button
            key={m.id}
            type="button"
            disabled={!clickable}
            onClick={() => m.clientId && onSelectClient(m.clientId)}
            className={`flex min-h-[48px] w-full items-center gap-2.5 px-3.5 py-2 text-left transition-colors ${
              m.featured ? "bg-[color-mix(in_srgb,var(--u5-blue-soft)_35%,transparent)]" : ""
            } ${clickable ? "active:bg-[var(--u5-hover)]" : "cursor-default"}`}
          >
            <div className="flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--u5-r-xs)] bg-[var(--u5-subtle)]">
              <HardwareGlyph kind={m.kind} size="xs" />
            </div>
            <div className="min-w-0 flex-1">
              <div className="flex min-w-0 items-center gap-1.5">
                <span className="truncate text-[length:var(--u5-fs-sm)] font-medium text-[var(--u5-ink)]">{m.title}</span>
                {m.roleBadge && (
                  <span
                    role="img"
                    data-role-badge="side-router"
                    title={m.roleBadge}
                    aria-label={m.roleBadge}
                    className="inline-flex h-[18px] w-[18px] shrink-0 items-center justify-center rounded-[var(--u5-r-xs)] border border-[color-mix(in_srgb,var(--u5-blue)_28%,transparent)] bg-[var(--u5-blue-soft)] text-[var(--u5-blue)]"
                  >
                    <RouteIcon size={11} strokeWidth={2.2} />
                  </span>
                )}
                <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${m.online ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-offline)]"}`} />
              </div>
              <div className="u5-mono flex items-center gap-1.5 truncate text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
                {m.ip && <span className="shrink-0">{m.ip}</span>}
                {m.linkTag && <span className="truncate text-[var(--u5-ink-2)]">{m.linkTag}</span>}
              </div>
            </div>
            <div className="u5-mono shrink-0 text-right text-[length:var(--u5-fs-xs)]">
              {hasRate ? (
                <div className="flex flex-col items-end leading-tight">
                  <span className="text-[var(--rate-up)]">↑{rateLabel(m.txMbps, true)}</span>
                  <span className="text-[var(--rate-down)]">↓{rateLabel(m.rxMbps, true)}</span>
                </div>
              ) : (
                <span className="text-[var(--u5-ink-3)]">—</span>
              )}
            </div>
            {clickable && <ChevronRight size={14} className="shrink-0 text-[var(--u5-ink-3)]" />}
          </button>
        );
      })}
    </div>
  );
}

function ClientRows({ clients, onSelectClient }: { clients: ClientDevice[]; onSelectClient: (id: string) => void }) {
  return (
    <div className="divide-y divide-[var(--u5-hairline)] border-t border-[var(--u5-hairline)]">
      {clients.map((c) => {
        const hasRate = (c.rxMbps ?? 0) + (c.txMbps ?? 0) > 0.0005;
        return (
          <button
            key={c.id}
            type="button"
            onClick={() => onSelectClient(c.id)}
            className="flex min-h-[48px] w-full items-center gap-2.5 px-3.5 py-2 text-left transition-colors active:bg-[var(--u5-hover)]"
          >
            <div className="flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--u5-r-xs)] bg-[var(--u5-subtle)]">
              <HardwareGlyph kind={c.kind} size="xs" />
            </div>
            <div className="min-w-0 flex-1">
              <div className="truncate text-[length:var(--u5-fs-sm)] font-medium text-[var(--u5-ink)]">
                {c.alias || c.name}
              </div>
              <div className="u5-mono flex items-center gap-1.5 truncate text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
                <span className="shrink-0">{c.ip}</span>
                <span className="truncate">{formatClientLinkTag(c)}</span>
                {typeof c.signalDbm === "number" && c.signalDbm < 0 && (
                  <span className={`shrink-0 font-medium ${wifiSignalTextClass(c.signalDbm)}`}>{c.signalDbm} dBm</span>
                )}
              </div>
            </div>
            <div className="u5-mono shrink-0 text-right text-[length:var(--u5-fs-xs)]">
              {hasRate ? (
                <div className="flex flex-col items-end leading-tight">
                  <span className="text-[var(--rate-up)]">↑{rateLabel(c.txMbps, true)}</span>
                  <span className="text-[var(--rate-down)]">↓{rateLabel(c.rxMbps, true)}</span>
                </div>
              ) : (
                <span className="text-[var(--u5-ink-3)]">—</span>
              )}
            </div>
            <ChevronRight size={14} className="shrink-0 text-[var(--u5-ink-3)]" />
          </button>
        );
      })}
    </div>
  );
}

export function MobileCascadeTopology({
  snap,
  groupBy,
  bandFilter,
  query,
  onSelectClient,
  showOnline = true,
  showOffline = false,
  onlyActiveRate = false,
  uplinkFilter = "all",
}: MobileCascadeTopologyProps) {
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});

  const visibleClients = useMemo(
    () =>
      filterTopologyClients(snap.clients, {
        showOnline,
        showOffline,
        onlyActiveRate,
        uplinkFilter,
        bandFilter,
        query,
        apNodes: snap.apNodes,
        topologyLayout: snap.topologyLayout,
      }),
    [snap.clients, snap.apNodes, snap.topologyLayout, showOnline, showOffline, onlyActiveRate, uplinkFilter, bandFilter, query],
  );

  const part = useMemo(
    () =>
      partitionCascadeTopology(snap, visibleClients, groupBy, {
        filterQuery: query,
        bandFilter,
        showOnline,
        onlyActiveRate,
      }),
    [snap, visibleClients, groupBy, query, bandFilter, showOnline, onlyActiveRate],
  );

  const forceExpand = Boolean(query.trim()) || bandFilter !== "all" || onlyActiveRate || (showOffline && !showOnline);
  const allKeys = useMemo(() => {
    const keys: string[] = [];
    for (const sw of part.switches) {
      if (sw.wiredClients.length > 0) keys.push(`sw-wired:${sw.id}`);
      for (const vh of sw.vhosts) if (vh.members.length > 0) keys.push(`vhost:${vh.id}`);
    }
    if (part.primaryDirectWired.length > 0) keys.push("primary-direct");
    for (const b of part.wirelessBuckets) keys.push(b.key);
    return keys;
  }, [part]);

  const isOpen = (key: string) => forceExpand || Boolean(expanded[key]);
  const toggle = (key: string) => {
    if (!forceExpand) setExpanded((prev) => ({ ...prev, [key]: !prev[key] }));
  };
  const anyOpen = allKeys.some((k) => expanded[k]);
  const toggleAll = () => {
    if (forceExpand) return;
    setExpanded(anyOpen ? {} : Object.fromEntries(allKeys.map((k) => [k, true])));
  };

  return (
    <div
      role="region"
      aria-label={tr("网络拓扑结构")}
      className="flex min-h-0 flex-1 flex-col overflow-y-auto overscroll-contain bg-[var(--u5-m-bg)] px-4 pt-1 pb-6"
    >
      {/* WAN Root */}
      <div className="u5-m-card flex min-h-[54px] items-center justify-between gap-3 px-3.5 py-2.5">
        <div className="flex min-w-0 items-center gap-2.5">
          <IspCarrierLogo carrierId={snap.router.ispCarrierId} size={26} />
          <div className="min-w-0">
            <div className="truncate text-[length:var(--u5-fs-md)] font-semibold text-[var(--u5-ink)]">
              {snap.router.ispDisplay || snap.router.ispName || "Internet (WAN)"}
            </div>
            <div className="u5-mono truncate text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
              {snap.router.wanPublicIp || snap.router.wanIp || (snap.wanOnline ? tr("WAN1 在线") : tr("WAN 未连接"))}
            </div>
          </div>
        </div>
        <div className="u5-mono flex shrink-0 items-center gap-1.5 text-[length:var(--u5-fs-sm)]">
          <span className={`h-2 w-2 rounded-full ${snap.wanOnline ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-bad)]"}`} />
          <span className={snap.wanOnline ? "font-medium text-[var(--u5-ok)]" : "font-medium text-[var(--u5-bad)]"}>
            {snap.wanOnline ? tr("在线") : tr("离线")}
          </span>
        </div>
      </div>

      {part.opticalModem ? (
        <>
          <FlowLink txMbps={snap.router.wan1UpMbps} rxMbps={snap.router.wan1DownMbps} label={part.opticalModem.uplinkLabel} />
          <MobileOpticalModemCard modem={part.opticalModem} />
          <FlowLink txMbps={snap.router.wan1UpMbps} rxMbps={snap.router.wan1DownMbps} label={part.opticalModem.downlinkPortLabel} />
        </>
      ) : (
        <FlowLink txMbps={snap.router.wan1UpMbps} rxMbps={snap.router.wan1DownMbps} />
      )}

      {/* Physical Primary Router */}
      <div className="u5-m-card flex min-h-[68px] items-center gap-3 px-3.5 py-3">
        <HardwareGlyph kind="ap" size="md" />
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5">
            <span className="truncate text-[length:var(--u5-fs-md)] font-semibold text-[var(--u5-ink)]">
              {part.primaryRouterTitle}
            </span>
            <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${part.primaryRouterOnline ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-offline)]"}`} />
          </div>
          {part.primaryRouterModel && (
            <div className="truncate text-[length:var(--u5-fs-xs)] font-medium text-[var(--u5-ink-2)]">
              {part.primaryRouterModel}
            </div>
          )}
          <div className="u5-mono truncate text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
            {part.primaryRouterSubtitle || tr("主路由")}
          </div>
        </div>
        <div className="u5-mono flex shrink-0 flex-col items-end gap-0.5 text-[length:var(--u5-fs-xs)] font-semibold leading-tight">
          <span className="text-[var(--rate-up)]">↑ {formatClientRate(snap.router.wan1UpMbps)}</span>
          <span className="text-[var(--rate-down)]">↓ {formatClientRate(snap.router.wan1DownMbps)}</span>
        </div>
      </div>

      {/* Physical Cascade Trunk */}
      <div className="relative mt-3 flex flex-col gap-3 pl-5 pb-20">
        <span aria-hidden="true" className="absolute bottom-7 left-[9px] -top-3 w-[1.5px] bg-[var(--u5-border-strong)]" />

        {part.switches.map((sw, idx) => (
          <div key={sw.id} className="relative flex flex-col gap-2.5" style={{ paddingLeft: idx > 0 ? 12 : 0 }}>
            <span aria-hidden="true" className="absolute -left-[13px] top-[24px] h-[6px] w-[6px] rounded-full bg-[var(--u5-blue)]" />
            <span aria-hidden="true" className="absolute -left-[9px] top-[26.5px] h-[1.5px] w-[9px] bg-[var(--u5-border-strong)]" />
            <div className="u5-m-card flex min-h-[58px] items-center gap-2.5 px-3.5 py-2.5">
              <HardwareGlyph kind="switch" size="sm" />
              <div className="min-w-0 flex-1">
                <div className="flex min-w-0 items-center gap-1.5">
                  <span className="truncate text-[length:var(--u5-fs-md)] font-semibold text-[var(--u5-ink)]">{sw.name}</span>
                  <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${sw.online ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-offline)]"}`} />
                </div>
                <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
                  {sw.model && <span className="truncate font-medium text-[var(--u5-ink-2)]">{sw.model}</span>}
                  {sw.ip && <span className="u5-mono">{sw.ip}</span>}
                  {sw.uplinkPortLabel && (
                    <span className="u5-mono rounded-[var(--u5-r-xs)] bg-[var(--u5-blue-soft)] px-1.5 py-0.5 font-semibold text-[var(--u5-blue)]">
                      {sw.uplinkPortLabel}
                    </span>
                  )}
                </div>
              </div>
              <span className="u5-mono shrink-0 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
                {tr("{0} 台", sw.wiredClients.length + sw.vhosts.reduce((s, h) => s + h.members.length, 0))}
              </span>
            </div>

            {sw.wiredClients.length > 0 && (
              <div className="u5-m-card ml-3">
                <button
                  type="button"
                  aria-expanded={isOpen(`sw-wired:${sw.id}`)}
                  onClick={() => toggle(`sw-wired:${sw.id}`)}
                  className="flex min-h-[48px] w-full items-center gap-2.5 px-3.5 py-2 text-left active:bg-[var(--u5-hover)]"
                >
                  <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--u5-r-xs)] bg-[var(--u5-ok-soft)] text-[var(--u5-ok)]">
                    <Cable size={14} strokeWidth={2.2} />
                  </span>
                  <span className="min-w-0 flex-1 truncate text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)]">
                    {tr("有线终端")}
                  </span>
                  <span className="u5-mono text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{sw.wiredClients.length}</span>
                  <ChevronRight size={14} className={`shrink-0 text-[var(--u5-ink-3)] transition-transform ${isOpen(`sw-wired:${sw.id}`) ? "rotate-90" : ""}`} />
                </button>
                {isOpen(`sw-wired:${sw.id}`) && <ClientRows clients={sw.wiredClients} onSelectClient={onSelectClient} />}
              </div>
            )}

            {sw.vhosts.map((vh) => (
              <div key={vh.id} className="u5-m-card ml-3">
                <button
                  type="button"
                  aria-expanded={isOpen(`vhost:${vh.id}`)}
                  onClick={() => toggle(`vhost:${vh.id}`)}
                  className="flex min-h-[54px] w-full items-center gap-2.5 px-3.5 py-2 text-left active:bg-[var(--u5-hover)]"
                >
                  <HardwareGlyph kind="hypervisor" size="xs" />
                  <div className="min-w-0 flex-1">
                    <div className="flex min-w-0 items-center gap-1.5">
                      <span className="truncate text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)]">{vh.name}</span>
                      <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${vh.online ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-offline)]"}`} />
                    </div>
                    {vh.ip && <div className="u5-mono text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{vh.ip}</div>}
                  </div>
                  <span className="u5-mono text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{tr("{0} 台", vh.members.length)}</span>
                  <ChevronRight size={14} className={`shrink-0 text-[var(--u5-ink-3)] transition-transform ${isOpen(`vhost:${vh.id}`) ? "rotate-90" : ""}`} />
                </button>
                {isOpen(`vhost:${vh.id}`) && <MemberRows members={vh.members} onSelectClient={onSelectClient} />}
              </div>
            ))}
          </div>
        ))}

        {part.primaryDirectWired.length > 0 && (
          <div className="relative">
            <span aria-hidden="true" className="absolute -left-[13px] top-[24px] h-[6px] w-[6px] rounded-full bg-[var(--u5-ok)]" />
            <span aria-hidden="true" className="absolute -left-[9px] top-[26.5px] h-[1.5px] w-[9px] bg-[var(--u5-border-strong)]" />
            <div className="u5-m-card">
              <button
                type="button"
                aria-expanded={isOpen("primary-direct")}
                onClick={() => toggle("primary-direct")}
                className="flex min-h-[52px] w-full items-center gap-2.5 px-3.5 py-2 text-left active:bg-[var(--u5-hover)]"
              >
                <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-[var(--u5-r-xs)] bg-[var(--u5-ok-soft)] text-[var(--u5-ok)]">
                  <Cable size={14} strokeWidth={2.2} />
                </span>
                <span className="min-w-0 flex-1 truncate text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)]">
                  {part.primaryDirectPortLabel ? `${tr("主路由直连")} (${part.primaryDirectPortLabel})` : tr("主路由直连")}
                </span>
                <span className="u5-mono text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{part.primaryDirectWired.length}</span>
                <ChevronRight size={14} className={`shrink-0 text-[var(--u5-ink-3)] transition-transform ${isOpen("primary-direct") ? "rotate-90" : ""}`} />
              </button>
              {isOpen("primary-direct") && <ClientRows clients={part.primaryDirectWired} onSelectClient={onSelectClient} />}
            </div>
          </div>
        )}

        {part.wirelessBuckets.length > 0 && (
          <div className="relative">
            <span aria-hidden="true" className="absolute -left-[13px] top-[24px] h-[6px] w-[6px] rounded-full bg-[var(--u5-border-strong)]" />
            <span aria-hidden="true" className="absolute -left-[9px] top-[26.5px] h-[1.5px] w-[9px] bg-[var(--u5-border-strong)]" />
            <div className="u5-m-card">
              <div className="flex min-h-[48px] items-center justify-between px-3.5 py-2">
                <span className="text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)]">{tr("无线接入")}</span>
                <span className="u5-mono text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
                  {tr("{0} 台", part.wirelessBuckets.reduce((s, b) => s + b.clients.length, 0))}
                </span>
              </div>
              <div className={`grid ${part.wirelessBuckets.length === 1 ? "grid-cols-1" : part.wirelessBuckets.length === 2 ? "grid-cols-2" : "grid-cols-3"} gap-2 px-3 pb-3`}>
                {part.wirelessBuckets.map((b) => (
                  <button
                    key={b.key}
                    type="button"
                    aria-expanded={isOpen(b.key)}
                    onClick={() => toggle(b.key)}
                    className={`flex min-h-[52px] min-w-0 flex-col justify-between gap-1 rounded-[var(--u5-r-sm)] border px-2 py-2 text-left transition-colors ${
                      isOpen(b.key) ? "border-[var(--u5-blue)] bg-[var(--u5-selected)]" : "border-[var(--u5-hairline)] bg-[var(--u5-subtle)]/80"
                    }`}
                  >
                    <div className="flex w-full items-center justify-between gap-1">
                      <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full text-white" style={{ backgroundColor: b.color }}>
                        <BucketGlyph icon={b.icon} />
                      </span>
                      <span className="u5-mono text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)]">{b.clients.length}</span>
                    </div>
                    <span className="truncate text-[length:var(--u5-fs-sm)] font-medium text-[var(--u5-ink)]">{b.badge}</span>
                  </button>
                ))}
              </div>
              {part.wirelessBuckets.filter((b) => isOpen(b.key)).map((b) => (
                <div key={`${b.key}-rows`}>
                  <div className="flex items-center justify-between border-t border-[var(--u5-hairline)] bg-[var(--u5-subtle)]/50 px-3.5 py-1.5 text-[length:var(--u5-fs-xs)]">
                    <span className="font-semibold text-[var(--u5-ink-2)]">{b.label} ({b.clients.length})</span>
                    <button type="button" onClick={() => toggle(b.key)} className="font-medium text-[var(--u5-blue)]">
                      {tr("收起")}
                    </button>
                  </div>
                  <ClientRows clients={b.clients} onSelectClient={onSelectClient} />
                </div>
              ))}
            </div>
          </div>
        )}
      </div>

      <div className="mt-3 flex min-h-[44px] items-center justify-between px-1 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
        <div className="flex items-center gap-3">
          <span className="inline-flex items-center gap-1">
            <span className="h-2 w-2 rounded-full bg-[var(--rate-up)]" />
            <span>{tr("↑ 上行")}</span>
          </span>
          <span className="inline-flex items-center gap-1">
            <span className="h-2 w-2 rounded-full bg-[var(--rate-down)]" />
            <span>{tr("↓ 下行")}</span>
          </span>
        </div>
        {!forceExpand && allKeys.length > 0 && (
          <button type="button" onClick={toggleAll} className="min-h-[44px] px-1 text-[length:var(--u5-fs-sm)] font-medium text-[var(--u5-blue)]">
            {anyOpen ? tr("收起明细") : tr("展开全部 ({0})", visibleClients.length)}
          </button>
        )}
      </div>
    </div>
  );
}
