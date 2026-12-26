import { tr } from "../../i18n/index.ts";
import React from "react";
import {
  IconCable as Cable,
  IconHome as Home,
  IconLaptop as Laptop,
  IconMinus as Minus,
  IconPlus as Plus,
  IconRoute as RouteIcon,
  IconServer as Server,
  IconTv as Tv,
  IconWifi as Wifi,
} from "../../components/v5/KubaiIcons";
import type { NetworkSnapshot } from "../../types/network";
import { IspCarrierLogo } from "../../components/IspCarrierLogo";
import { HardwareGlyph as UnifiedHardwareGlyph } from "../../components/HardwareGlyph";
import { rateLabel, type TopoClusterPod, type TopoEdge, type TopoNode } from "./topologyGraph";

function BadgeIcon({ icon, badge }: { icon?: TopoNode["badgeIcon"]; badge?: string }) {
  if (icon === "server") return <Server size={12} strokeWidth={2.2} />;
  if (icon === "personal") return <Laptop size={12} strokeWidth={2.3} />;
  if (icon === "media") return <Tv size={12} strokeWidth={2.3} />;
  if (icon === "iot") return <Home size={12} strokeWidth={2.3} />;
  if (icon === "wired" || (badge && badge.includes(tr("有线")))) return <Cable size={12} strokeWidth={2.3} />;
  return <Wifi size={12} strokeWidth={2.4} />;
}

function TopologyNodeGlyph({
  kind,
  carrierId,
  ports,
  badge,
  badgeColor,
  badgeIcon,
  count,
}: {
  kind: TopoNode["kind"];
  carrierId?: string;
  ports?: NetworkSnapshot["ports"];
  badge?: string;
  badgeColor?: string;
  badgeIcon?: TopoNode["badgeIcon"];
  count?: number;
}) {
  if (kind === "ssid") {
    const col = badgeColor || "var(--u5-blue)";
    return (
      <div
        className="flex h-10 w-[108px] md:w-[168px] items-center justify-between gap-1 md:gap-2 rounded-[var(--u5-r-panel)] border bg-[var(--u5-surface)] px-1.5 md:px-2.5 shadow-xs transition-colors"
        style={{ borderColor: `color-mix(in srgb, ${col} 27%, transparent)` }}
      >
        <div className="flex min-w-0 items-center gap-1 md:gap-1.5">
          <span
            className="flex h-5 w-5 md:h-6 md:w-6 shrink-0 items-center justify-center rounded-full text-white"
            style={{ backgroundColor: col }}
          >
            <BadgeIcon icon={badgeIcon} badge={badge} />
          </span>
          <span className="truncate whitespace-nowrap text-[length:var(--u5-fs-xs)] font-semibold text-[var(--u5-ink)]">{badge}</span>
        </div>
        {typeof count === "number" && (
          <span className="shrink-0 rounded-full bg-[var(--u5-subtle)] px-1 md:px-1.5 py-0.5 u5-mono text-[length:var(--u5-fs-xs)] font-semibold text-[var(--u5-ink-2)]">
            {count}
          </span>
        )}
      </div>
    );
  }
  if (kind === "isp" && carrierId !== "telecom") return <IspCarrierLogo carrierId={carrierId} size={40} />;
  return <UnifiedHardwareGlyph kind={kind} ports={ports} size="md" />;
}

function CollapseToggleButton({
  left,
  top,
  zoom,
  isCollapsed,
  title,
  count,
  onClick,
}: {
  left: number;
  top: number;
  zoom: number;
  isCollapsed: boolean;
  title: string;
  count?: number;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      title={isCollapsed ? tr("展开 {0} ({1} 台)", title, count ?? 0) : tr("折叠 {0}", title)}
      style={{
        left,
        top,
        transform: `translate(-50%, -50%) scale(${Math.min(1.18, 1 / zoom)})`,
      }}
      className="absolute z-10 grid size-9 place-items-center rounded-full text-white hover:brightness-105"
    >
      <span className="grid size-[18px] place-items-center rounded-full bg-[var(--u5-blue)] text-white shadow-[0_2px_8px_color-mix(in_srgb,var(--u5-blue)_42%,transparent)]">
        {isCollapsed ? <Plus size={11} strokeWidth={2.6} /> : <Minus size={11} strokeWidth={2.6} />}
      </span>
    </button>
  );
}

function TopologyPodLayer({
  pods,
  spot,
  onToggleCollapse,
}: {
  pods: TopoClusterPod[];
  spot: { nodes: Set<string>; edges: Set<string>; chain: string[] } | null;
  onToggleCollapse: (key: string) => void;
}) {
  return (
    <>
      {pods.map((pod) => {
        const isIdle = (pod.rxMbps ?? 0) + (pod.txMbps ?? 0) <= 0.00005;
        const dimmed = spot && !spot.nodes.has(pod.id);
        const isHv = pod.accent === "hypervisor";
        return (
          <div
            key={pod.id}
            style={{ left: pod.x, top: pod.y, width: pod.w, height: pod.h }}
            data-spot={spot ? (spot.nodes.has(pod.id) ? "on" : "off") : undefined}
            className={`observe-spot-node absolute rounded-[var(--u5-r-panel)] border transition-opacity ${
              isHv
                ? "bg-[color-mix(in_srgb,var(--u5-blue-soft)_28%,var(--u5-subtle))]"
                : "bg-[color-mix(in_srgb,var(--u5-subtle)_74%,var(--u5-surface))]"
            } ${
              dimmed ? "border-[var(--u5-hairline)]" : isHv ? "border-[color-mix(in_srgb,var(--u5-blue)_28%,var(--u5-border))]" : "border-[var(--u5-border)]"
            }`}
          >
            <button
              type="button"
              onClick={() => onToggleCollapse(pod.collapsibleKey)}
              title={pod.collapsed ? tr("展开 {0} ({1} 台)", pod.title, pod.count) : tr("折叠 {0}", pod.title)}
              className={`flex w-full items-center justify-between gap-2 px-3 text-left transition-colors hover:bg-[var(--u5-hover)] ${
                pod.collapsed ? "h-full rounded-[var(--u5-r-panel)]" : isHv ? "h-[42px] rounded-t-[var(--u5-r-panel)]" : "h-[36px] rounded-t-[var(--u5-r-panel)]"
              }`}
            >
              <span className="flex min-w-0 items-center gap-2">
                {pod.glyphKind ? (
                  <span className="shrink-0">
                    <UnifiedHardwareGlyph kind={pod.glyphKind} size="xs" />
                  </span>
                ) : (
                  <span
                    className="flex h-5 w-5 shrink-0 items-center justify-center rounded-full text-white"
                    style={{ backgroundColor: pod.color }}
                  >
                    <BadgeIcon icon={pod.icon} badge={pod.title} />
                  </span>
                )}
                <span className="truncate text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)]">
                  {pod.title}
                </span>
                {isHv && (
                  <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${pod.online ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-offline)]"}`} />
                )}
                {pod.subtitle && (
                  <span className="u5-mono shrink-0 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
                    {pod.subtitle}
                  </span>
                )}
                <span className="u5-mono shrink-0 rounded-full bg-[var(--u5-surface)] px-1.5 py-0.5 text-[length:var(--u5-fs-xs)] font-semibold text-[var(--u5-ink-2)]">
                  {pod.count}
                </span>
              </span>
              <span className="flex shrink-0 items-center gap-2">
                {!pod.collapsed && (
                  <span className="u5-mono flex items-center gap-1.5 whitespace-nowrap text-[length:var(--u5-fs-xs)]">
                    <span className={isIdle ? "text-[var(--u5-ink-3)]/65" : "text-[var(--rate-up)]"}>
                      ↑{rateLabel(pod.txMbps, true)}
                    </span>
                    <span className={isIdle ? "text-[var(--u5-ink-3)]/65" : "text-[var(--rate-down)]"}>
                      ↓{rateLabel(pod.rxMbps, true)}
                    </span>
                  </span>
                )}
                <span className="grid size-[18px] shrink-0 place-items-center rounded-full bg-[var(--u5-surface)] text-[var(--u5-blue)] border border-[var(--u5-border)]">
                  {pod.collapsed ? <Plus size={10} strokeWidth={2.5} /> : <Minus size={10} strokeWidth={2.5} />}
                </span>
              </span>
            </button>
          </div>
        );
      })}
    </>
  );
}

function TopologyEdgeLabels({
  edges,
  spot,
}: {
  edges?: TopoEdge[];
  spot: { nodes: Set<string>; edges: Set<string>; chain: string[] } | null;
}) {
  if (!edges || edges.length === 0) return null;
  const labeled = edges.filter((e) => Boolean(e.label));
  if (labeled.length === 0) return null;
  return (
    <>
      {labeled.map((e) => {
        const mx = Math.round((e.x1 + e.x2) / 2);
        const my = Math.round((e.y1 + e.y2) / 2);
        const dimmed = Boolean(spot && !spot.edges.has(e.id));
        return (
          <div
            key={`lbl-${e.id}`}
            style={{ left: mx, top: my }}
            className={`pointer-events-none absolute z-10 -translate-x-1/2 -translate-y-1/2 rounded-[var(--u5-r-xs)] border border-[color-mix(in_srgb,var(--u5-blue)_32%,var(--u5-border))] bg-[var(--u5-surface)] px-1.5 py-0.5 u5-mono whitespace-nowrap text-[length:var(--u5-fs-xs)] font-semibold leading-none text-[var(--u5-blue)] shadow-xs transition-opacity ${
              dimmed ? "opacity-30" : "opacity-100"
            }`}
          >
            {e.label}
          </div>
        );
      })}
    </>
  );
}

function TopologyBackboneCard({
  node,
  ports,
  isCollapsed,
  forceExpandSsids,
  orientation,
  zoom,
  spotlightId,
  spot,
  onToggleCollapse,
  onSpotlight,
  onSelectClient,
}: {
  node: TopoNode;
  ports: NetworkSnapshot["ports"];
  isCollapsed: boolean;
  forceExpandSsids: boolean;
  orientation: "horizontal" | "vertical";
  zoom: number;
  spotlightId?: string | null;
  spot: { nodes: Set<string>; edges: Set<string>; chain: string[] } | null;
  onToggleCollapse: (key: string) => void;
  onSpotlight?: (clientId: string | null) => void;
  onSelectClient: (clientId: string) => void;
}) {
  const cardW = node.cardW ?? 176;
  const cardH = node.cardH ?? 92;
  const isIdle = (node.rxMbps ?? 0) + (node.txMbps ?? 0) <= 0.00005;
  const clickable = Boolean(node.clientId);
  const dotClass = node.online ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-offline)]";

  const jLeft = orientation === "horizontal" ? node.x + cardW / 2 : node.x;
  const jTop = orientation === "horizontal" ? node.y : node.y + cardH / 2;

  return (
    <React.Fragment>
      <div
        style={{ left: node.x, top: node.y, width: cardW, height: cardH }}
        data-spot={spot ? (spot.nodes.has(node.id) ? "on" : "off") : undefined}
        className="observe-spot-node absolute -translate-x-1/2 -translate-y-1/2"
      >
        <button
          type="button"
          disabled={!clickable}
          onClick={() => {
            if (node.clientId && onSpotlight) {
              onSpotlight(spotlightId === node.clientId ? null : node.clientId);
            } else if (node.clientId) {
              onSelectClient(node.clientId);
            }
          }}
          className={`flex h-full w-full flex-col items-center justify-center overflow-hidden rounded-[var(--u5-r-panel)] border border-[var(--u5-border)] bg-[var(--u5-surface)] px-2.5 py-1.5 text-center shadow-xs transition-colors ${
            clickable ? "cursor-pointer hover:border-[var(--u5-blue)]" : "cursor-default"
          }`}
        >
          <div className="mb-1 shrink-0 flex items-center justify-center">
            {node.kind === "isp" && node.carrierId !== "telecom" ? (
              <IspCarrierLogo carrierId={node.carrierId} size={28} />
            ) : (
              <UnifiedHardwareGlyph kind={node.kind === "ssid" ? "ap" : node.kind} ports={node.kind === "gateway" ? ports : undefined} size="sm" />
            )}
          </div>
          <div className="flex max-w-full shrink-0 items-center justify-center gap-1.5 leading-tight">
            <span className="truncate text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)]">
              {node.title}
            </span>
            <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${dotClass}`} />
          </div>
          {node.model && (
            <div className="mt-0.5 max-w-full shrink-0 truncate leading-tight text-[length:var(--u5-fs-xs)] font-medium text-[var(--u5-ink-2)]">
              {node.model}
            </div>
          )}
          {(node.subtitle || node.portLabel) && (
            <div className="u5-mono mt-0.5 flex w-full min-w-0 max-w-full shrink-0 items-center justify-center gap-1 leading-tight text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
              {node.subtitle && <span className="min-w-0 truncate">{node.subtitle}</span>}
              {node.portLabel && (
                <span className="shrink-0 whitespace-nowrap rounded-[var(--u5-r-xs)] bg-[var(--u5-blue-soft)] px-1 py-0.5 font-semibold text-[var(--u5-blue)]">
                  {node.portLabel}
                </span>
              )}
            </div>
          )}
          <div className="u5-mono mt-0.5 flex shrink-0 items-center gap-1.5 whitespace-nowrap leading-tight text-[length:var(--u5-fs-xs)]">
            <span className={isIdle ? "text-[var(--u5-ink-3)]/65" : "text-[var(--rate-up)]"}>
              ↑{rateLabel(node.txMbps, true)}
            </span>
            <span className={isIdle ? "text-[var(--u5-ink-3)]/65" : "text-[var(--rate-down)]"}>
              ↓{rateLabel(node.rxMbps, true)}
            </span>
          </div>
        </button>
      </div>
      {!forceExpandSsids && node.collapsibleKey && (
        <CollapseToggleButton
          left={jLeft}
          top={jTop}
          zoom={zoom}
          isCollapsed={isCollapsed}
          title={node.title}
          count={node.collapsedCount}
          onClick={() => onToggleCollapse(node.collapsibleKey!)}
        />
      )}
    </React.Fragment>
  );
}

function TopologyClientCard({
  node,
  spotlightId,
  spot,
  onSpotlight,
  onSelectClient,
}: {
  node: TopoNode;
  spotlightId?: string | null;
  spot: { nodes: Set<string>; edges: Set<string>; chain: string[] } | null;
  onSpotlight?: (clientId: string | null) => void;
  onSelectClient: (clientId: string) => void;
}) {
  const cardW = node.cardW ?? 220;
  const cardH = node.cardH ?? 62;
  const isIdle = (node.rxMbps ?? 0) + (node.txMbps ?? 0) <= 0.00005;
  const selected = Boolean(node.clientId && spotlightId === node.clientId);
  const dotClass = node.online ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-offline)]";

  const clickable = Boolean(node.clientId);

  return (
    <div
      style={{ left: node.x, top: node.y, width: cardW, height: cardH }}
      data-spot={spot ? (spot.nodes.has(node.id) ? "on" : "off") : undefined}
      className="observe-spot-node absolute -translate-x-1/2 -translate-y-1/2"
    >
      <button
        type="button"
        disabled={!clickable}
        onClick={() => {
          if (node.clientId && onSpotlight) {
            onSpotlight(spotlightId === node.clientId ? null : node.clientId);
          } else if (node.clientId) {
            onSelectClient(node.clientId);
          }
        }}
        aria-pressed={node.clientId && onSpotlight ? selected : undefined}
        className={`flex h-full w-full items-center gap-2 overflow-hidden rounded-[var(--u5-r-sm)] border px-2 py-1.5 text-left transition-colors ${
          clickable ? "cursor-pointer" : "cursor-default"
        } ${
          selected
            ? "border-[var(--u5-blue)] bg-[var(--u5-selected)]"
            : node.featured
              ? "border-[color-mix(in_srgb,var(--u5-blue)_45%,var(--u5-border))] bg-[color-mix(in_srgb,var(--u5-blue-soft)_38%,var(--u5-surface))]"
              : "border-[var(--u5-hairline)] bg-[var(--u5-surface)] hover:border-[var(--u5-blue)]"
        }`}
      >
        <div className="shrink-0">
          <UnifiedHardwareGlyph kind={node.kind === "ssid" ? "iot" : node.kind} size="sm" />
        </div>
        <div className="flex min-w-0 flex-1 flex-col justify-center gap-0.5 leading-tight">
          <div className="flex min-w-0 items-center gap-1">
            <span className="truncate text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)]">
              {node.title}
            </span>
            <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${dotClass}`} />
          </div>
          <div className="u5-mono flex min-w-0 items-center gap-1.5 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
            {node.ip && <span className="shrink-0 whitespace-nowrap">{node.ip}</span>}
            {!node.roleBadge && node.linkTag && (
              <span className="truncate text-[var(--u5-ink-2)]">{node.linkTag}</span>
            )}
          </div>
          <div className="u5-mono flex min-w-0 items-center justify-between gap-1.5 whitespace-nowrap text-[length:var(--u5-fs-xs)]">
            <span className="flex min-w-0 items-center gap-1.5">
              <span className={isIdle ? "text-[var(--u5-ink-3)]/65" : "text-[var(--rate-up)]"}>
                ↑{rateLabel(node.txMbps, true)}
              </span>
              <span className={isIdle ? "text-[var(--u5-ink-3)]/65" : "text-[var(--rate-down)]"}>
                ↓{rateLabel(node.rxMbps, true)}
              </span>
            </span>
            {node.roleBadge && (
              <span
                role="img"
                data-role-badge="side-router"
                title={node.roleBadge}
                aria-label={node.roleBadge}
                className="inline-flex h-[18px] w-[18px] shrink-0 items-center justify-center rounded-[var(--u5-r-xs)] border border-[color-mix(in_srgb,var(--u5-blue)_28%,transparent)] bg-[var(--u5-blue-soft)] text-[var(--u5-blue)]"
              >
                <RouteIcon size={11} strokeWidth={2.2} />
              </span>
            )}
          </div>
        </div>
      </button>
    </div>
  );
}

export function TopologyNodeOverlay({
  nodes,
  edges,
  pods = [],
  ports,
  collapsed,
  forceExpandSsids,
  narrow,
  orientation,
  zoom,
  spotlightId,
  spot,
  onToggleCollapse,
  onSpotlight,
  onSelectClient,
}: {
  nodes: TopoNode[];
  edges?: TopoEdge[];
  pods?: TopoClusterPod[];
  ports: NetworkSnapshot["ports"];
  collapsed: Record<string, boolean>;
  forceExpandSsids: boolean;
  narrow: boolean;
  orientation: "horizontal" | "vertical";
  zoom: number;
  spotlightId?: string | null;
  spot: { nodes: Set<string>; edges: Set<string>; chain: string[] } | null;
  onToggleCollapse: (key: string) => void;
  onSpotlight?: (clientId: string | null) => void;
  onSelectClient: (clientId: string) => void;
}) {
  if (!narrow && pods.length >= 0 && nodes.some((n) => n.cardW)) {
    return (
      <>
        <TopologyPodLayer pods={pods} spot={spot} onToggleCollapse={onToggleCollapse} />
        <TopologyEdgeLabels edges={edges} spot={spot} />
        {nodes.map((node) => {
          if (node.kind === "ssid") return null;
          if (
            node.kind === "isp" ||
            node.kind === "modem" ||
            node.kind === "ap" ||
            node.kind === "mesh" ||
            node.kind === "switch" ||
            node.kind === "hypervisor" ||
            (node.kind === "gateway" && !node.featured)
          ) {
            return (
              <TopologyBackboneCard
                key={node.id}
                node={node}
                ports={ports}
                isCollapsed={node.collapsibleKey ? Boolean(collapsed[node.collapsibleKey]) : false}
                forceExpandSsids={forceExpandSsids}
                orientation={orientation}
                zoom={zoom}
                spotlightId={spotlightId}
                spot={spot}
                onToggleCollapse={onToggleCollapse}
                onSpotlight={onSpotlight}
                onSelectClient={onSelectClient}
              />
            );
          }
          return (
            <TopologyClientCard
              key={node.id}
              node={node}
              spotlightId={spotlightId}
              spot={spot}
              onSpotlight={onSpotlight}
              onSelectClient={onSelectClient}
            />
          );
        })}
      </>
    );
  }

  return (
    <>
      {nodes.map((node) => {
        const isSsidNode = node.kind === "ssid";
        const clickable = Boolean(node.clientId) || (isSsidNode && !forceExpandSsids);
        const isIdle = (node.rxMbps ?? 0) + (node.txMbps ?? 0) <= 0.00005;
        const isCollapsed = node.collapsibleKey ? Boolean(collapsed[node.collapsibleKey]) : false;

        const junctionOffsetX = node.kind === "gateway" ? 56 : isSsidNode ? (narrow ? 60 : 84) : 36;
        const jLeft = orientation === "horizontal" ? node.x + junctionOffsetX : node.x;
        const jTop = orientation === "horizontal" ? node.y - 14 : isSsidNode ? node.y + 44 : node.y + 68;

        return (
          <React.Fragment key={node.id}>
            <div
              style={{ left: node.x, top: node.y }}
              data-spot={spot ? (spot.nodes.has(node.id) ? "on" : "off") : undefined}
              className="observe-spot-node absolute -translate-x-1/2 -translate-y-1/2"
            >
              <button
                type="button"
                disabled={!clickable}
                onClick={() => {
                  if (isSsidNode && node.collapsibleKey) {
                    onToggleCollapse(node.collapsibleKey);
                  } else if (node.clientId && onSpotlight) {
                    onSpotlight(spotlightId === node.clientId ? null : node.clientId);
                  } else if (node.clientId) {
                    onSelectClient(node.clientId);
                  }
                }}
                aria-pressed={node.clientId && onSpotlight ? spotlightId === node.clientId : undefined}
                className={`group flex flex-col items-center text-center transition-transform ${
                  clickable ? "cursor-pointer hover:scale-105" : "cursor-default"
                }`}
              >
                <TopologyNodeGlyph
                  kind={node.kind}
                  carrierId={node.carrierId}
                  ports={node.kind === "gateway" ? ports : undefined}
                  badge={
                    narrow
                      ? node.badge?.replace(/ (?:\(.*\)|IoT)$/, "").replace(tr("影音与音箱"), tr("影音音箱"))
                      : node.badge
                  }
                  badgeColor={node.badgeColor}
                  badgeIcon={node.badgeIcon}
                  count={node.collapsedCount}
                />
                {!isSsidNode && (
                  <span className="mt-1 max-w-[108px] md:max-w-[144px] truncate whitespace-nowrap text-[length:var(--u5-fs-sm)] font-semibold text-[var(--u5-ink)] group-hover:text-[var(--u5-blue)]">
                    {narrow ? node.title.replace("Internet (WAN)", "WAN") : node.title}
                  </span>
                )}
                {!isSsidNode && node.subtitle && (
                  <span className="max-w-[112px] md:max-w-[132px] truncate whitespace-nowrap text-[length:var(--u5-fs-xs)] font-medium text-[var(--u5-ink-3)]">
                    {node.subtitle}
                  </span>
                )}
                {node.kind !== "isp" && (
                  <div className="mt-0.5 flex items-center gap-1 md:gap-1.5 whitespace-nowrap u5-mono text-[length:var(--u5-fs-xs)]">
                    <span className={isIdle ? "text-[var(--u5-ink-3)]/60" : "text-[var(--rate-up)]"}>
                      ↑{rateLabel(node.txMbps, narrow)}
                    </span>
                    <span className={isIdle ? "text-[var(--u5-ink-3)]/60" : "text-[var(--rate-down)]"}>
                      ↓{rateLabel(node.rxMbps, narrow)}
                    </span>
                  </div>
                )}
              </button>
            </div>

            {!forceExpandSsids && node.collapsibleKey && (
              <CollapseToggleButton
                left={jLeft}
                top={jTop}
                zoom={zoom}
                isCollapsed={isCollapsed}
                title={node.title}
                count={node.collapsedCount}
                onClick={() => onToggleCollapse(node.collapsibleKey!)}
              />
            )}
          </React.Fragment>
        );
      })}
    </>
  );
}

export function TopologySpotlightBar({
  spotlightId,
  spot,
  onSelectClient,
  onDismiss,
}: {
  spotlightId: string;
  spot: { chain: string[] } | null;
  onSelectClient: (id: string) => void;
  onDismiss?: () => void;
}) {
  return (
    <div className="observe-spot-bar fixed inset-x-3 bottom-[90px] z-20 flex items-center gap-2 rounded-[var(--u5-r-modal)] border border-[var(--u5-hairline)] bg-[var(--u5-surface)]/95 py-1.5 pl-3.5 pr-1.5 shadow-[0_0_3px_rgba(15,23,42,0.06)] backdrop-blur-sm md:inset-x-auto md:bottom-[68px] md:left-1/2 md:max-w-[560px] md:-translate-x-1/2 lg:bottom-5">
      <span className="min-w-0 flex-1 truncate text-[length:var(--u5-fs-sm)] text-[var(--u5-ink)]">
        {spot ? spot.chain.join(" / ") : tr("该设备不在当前拓扑视图")}
      </span>
      {spot && (
        <button
          type="button"
          onClick={() => onSelectClient(spotlightId)}
          className="u5-btn u5-btn-ghost shrink-0 text-[var(--u5-blue)]"
        >
          {tr("详情")}
        </button>
      )}
      <button
        type="button"
        onClick={onDismiss}
        className="u5-btn u5-btn-ghost shrink-0"
      >
        {tr("取消")}
      </button>
    </div>
  );
}
