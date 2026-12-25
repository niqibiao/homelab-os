import { tr } from "../i18n/index.ts";
import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useCompactLayout } from "../hooks/useCompactLayout";
import { fitTree } from "./observe/topologyLayout";
import { spotlightPath } from "./observe/spotlight";
import type { NetworkSnapshot } from "../types/network";
import {
  DESKTOP_COLLAPSED_DEFAULT,
  restoreCollapsed,
  bindTouchAndSafariPinch,
  buildTopologyGraph,
  classifyDeviceCategory,
  filterTopologyClients,
  groupTopologyClients,
  isCanvasPinch,
  measuredRates,
  pinchScale,
  readStored,
  type DeviceCategoryKey,
  type TopologyGroupBy,
} from "../features/topology/topologyGraph";
import { TopologyCanvasView } from "../features/topology/TopologyCanvasView";
import { TopologyNodeOverlay, TopologySpotlightBar } from "../features/topology/TopologyNodeOverlay";
import { TopologyControls } from "../features/topology/TopologyControls";
import { MobileTopologyTree } from "./observe/MobileTopologyTree";

export {
  classifyDeviceCategory,
  isCanvasPinch,
  measuredRates,
  pinchScale,
  type DeviceCategoryKey,
  type TopologyGroupBy,
};

export function UniFiFlowTopology(props: React.ComponentProps<typeof FlowTree>) {
  const narrow = useCompactLayout();
  if (narrow) return <MobileTopologyTree {...props} />;
  return <FlowTree key="wide" {...props} />;
}

export function FlowTree({
  snap,
  groupBy = "type",
  bandFilter,
  query,
  onSelectClient,
  spotlightId,
  onSpotlight,
  showOnline = true,
  showOffline = false,
  onlyActiveRate = false,
  uplinkFilter = "all",
}: {
  snap: NetworkSnapshot;
  groupBy?: TopologyGroupBy;
  bandFilter: "all" | "wired" | "5g" | "2.4g" | "iot";
  query: string;
  onSelectClient: (clientId: string) => void;
  spotlightId?: string | null;
  onSpotlight?: (clientId: string | null) => void;
  showOnline?: boolean;
  showOffline?: boolean;
  onlyActiveRate?: boolean;
  uplinkFilter?: "all" | "bedroom";
}) {
  const containerRef = useRef<HTMLDivElement>(null);
  const stageRef = useRef<HTMLDivElement>(null);
  const [zoom, setZoom] = useState(1);
  const [panning, setPanning] = useState(false);
  const userPositioned = useRef(false);
  const zoomRef = useRef(1);
  const focus = useRef<{ u: number; v: number; x: number; y: number } | null>(null);
  const suppressClickRef = useRef(false);
  const anchor = useRef<string | null>(null);

  const narrow = useCompactLayout();
  const collapseKey = narrow ? "hl-topo-collapsed-m2" : "hl-topo-collapsed-3";
  const orientKey = narrow ? "hl-topo-orient-m" : "hl-topo-orient";
  const [orientation, setOrientation] = useState<"horizontal" | "vertical">(() => {
    const saved = readStored(orientKey);
    return saved === "horizontal" || saved === "vertical" ? saved : narrow ? "vertical" : "horizontal";
  });
  const [savedGroups, setCollapsed] = useState<Record<string, boolean>>(() =>
    restoreCollapsed(readStored(collapseKey), narrow ? undefined : DESKTOP_COLLAPSED_DEFAULT),
  );

  useEffect(() => {
    try {
      localStorage.setItem(orientKey, orientation);
      localStorage.setItem(collapseKey, JSON.stringify(savedGroups));
    } catch (err) {
      void err;
    }
  }, [orientation, orientKey, savedGroups, collapseKey]);

  const positionPinch = useCallback(() => {
    const el = containerRef.current;
    const rect = stageRef.current?.getBoundingClientRect();
    const p = focus.current;
    if (!p || !el || !rect) return;
    el.scrollLeft += rect.left + p.u * zoomRef.current - p.x;
    el.scrollTop += rect.top + p.v * zoomRef.current - p.y;
    focus.current = null;
  }, []);

  useLayoutEffect(() => {
    zoomRef.current = zoom;
    positionPinch();
  }, [zoom, positionPinch]);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const applyPinchZoom = (next: number, nextFocus: { u: number; v: number; x: number; y: number }) => {
      focus.current = nextFocus;
      if (next === zoomRef.current) positionPinch();
      userPositioned.current = true;
      setZoom(next);
    };
    const unbindPinch = bindTouchAndSafariPinch(el, () => stageRef.current?.getBoundingClientRect(), () => zoomRef.current, applyPinchZoom);

    let drag: { x: number; y: number; left: number; top: number; moved: boolean } | null = null;
    const onWheel = (e: WheelEvent) => {
      if (!e.ctrlKey && !e.metaKey) return;
      if (e.cancelable) e.preventDefault();
      const rect = stageRef.current?.getBoundingClientRect();
      if (!rect) return;
      const z = zoomRef.current;
      const next = Math.min(2.5, Math.max(0.24, +(z * Math.exp(-Math.max(-80, Math.min(80, e.deltaY)) * 0.008)).toFixed(3)));
      applyPinchZoom(next, { u: (e.clientX - rect.left) / z, v: (e.clientY - rect.top) / z, x: e.clientX, y: e.clientY });
    };
    const onPointerDown = (e: PointerEvent) => {
      if (e.pointerType !== "mouse" || e.button !== 0) return;
      suppressClickRef.current = false;
      drag = { x: e.clientX, y: e.clientY, left: el.scrollLeft, top: el.scrollTop, moved: false };
    };
    const onPointerMove = (e: PointerEvent) => {
      if (!drag) return;
      const dx = e.clientX - drag.x;
      const dy = e.clientY - drag.y;
      if (!drag.moved) {
        if (Math.hypot(dx, dy) < 5) return;
        drag.moved = true;
        userPositioned.current = true;
        suppressClickRef.current = true;
        setPanning(true);
      }
      el.scrollLeft = drag.left - dx;
      el.scrollTop = drag.top - dy;
    };
    const endDrag = () => {
      if (!drag) return;
      const moved = drag.moved;
      drag = null;
      if (moved) {
        setPanning(false);
        window.setTimeout(() => { suppressClickRef.current = false; }, 0);
      }
    };
    const onClickCapture = (e: MouseEvent) => {
      if (!suppressClickRef.current) return;
      e.preventDefault();
      e.stopPropagation();
      suppressClickRef.current = false;
    };

    el.addEventListener("wheel", onWheel, { passive: false });
    el.addEventListener("pointerdown", onPointerDown);
    window.addEventListener("pointermove", onPointerMove);
    window.addEventListener("pointerup", endDrag);
    window.addEventListener("pointercancel", endDrag);
    window.addEventListener("blur", endDrag);
    el.addEventListener("click", onClickCapture, true);
    return () => {
      unbindPinch();
      el.removeEventListener("wheel", onWheel);
      el.removeEventListener("pointerdown", onPointerDown);
      window.removeEventListener("pointermove", onPointerMove);
      window.removeEventListener("pointerup", endDrag);
      window.removeEventListener("pointercancel", endDrag);
      window.removeEventListener("blur", endDrag);
      el.removeEventListener("click", onClickCapture, true);
    };
  }, [positionPinch]);

  const forceExpandSsids = Boolean(query.trim()) || bandFilter !== "all" || uplinkFilter !== "all" || onlyActiveRate || (showOffline && !showOnline);
  const collapsed = useMemo<Record<string, boolean>>(() => (forceExpandSsids ? {} : savedGroups), [forceExpandSsids, savedGroups]);

  const onlineClients = useMemo(
    () => filterTopologyClients(snap.clients, { showOnline, showOffline, onlyActiveRate, uplinkFilter, bandFilter, query, apNodes: snap.apNodes, topologyLayout: snap.topologyLayout }),
    [snap.clients, snap.apNodes, snap.topologyLayout, bandFilter, query, showOnline, showOffline, onlyActiveRate, uplinkFilter],
  );

  const { livingGroups, wiredDirect, bedroomClients } = useMemo(() => groupTopologyClients(onlineClients, groupBy), [onlineClients, groupBy]);

  const { nodes, edges, pods, spotEdges, canvasW, canvasH } = useMemo(
    () =>
      buildTopologyGraph({
        snap,
        groupBy,
        livingGroups,
        wiredDirect,
        bedroomClients,
        onlineCount: onlineClients.length,
        collapsed,
        narrow,
        orientation,
        filterQuery: query,
        bandFilter,
        showOnline,
        onlyActiveRate,
      }),
    [snap, groupBy, livingGroups, wiredDirect, bedroomClients, onlineClients.length, collapsed, narrow, orientation, query, bandFilter, showOnline, onlyActiveRate],
  );
  const nodesRef = useRef(nodes);
  nodesRef.current = nodes;
  const spot = useMemo(() => spotlightPath(nodes, spotEdges, spotlightId), [nodes, spotEdges, spotlightId]);

  const viewport = useCallback(() => {
    const el = containerRef.current!;
    const rect = el.getBoundingClientRect();
    return { width: el.clientWidth, height: el.clientHeight, x: rect.left + el.clientWidth / 2, y: rect.top + el.clientHeight / 2 };
  }, []);
  const moveTo = useCallback((next: number, u: number, v: number) => {
    const { x, y } = viewport();
    focus.current = { u, v, x, y };
    if (next === zoomRef.current) positionPinch();
    setZoom(next);
  }, [positionPinch, viewport]);
  const zoomByButton = (next: number) => {
    userPositioned.current = true;
    const stage = stageRef.current!.getBoundingClientRect();
    const { x, y } = viewport();
    moveTo(next, (x - stage.left) / zoomRef.current, (y - stage.top) / zoomRef.current);
  };
  const handleFitView = useCallback((manual: boolean) => {
    const { width, height } = viewport();
    if (!width) return;
    userPositioned.current = false;
    const next = fitTree(width, height, canvasW, canvasH, manual || (!narrow && !anchor.current));
    const target = nodesRef.current.find((n) => n.collapsibleKey === anchor.current) ?? nodesRef.current.find((n) => n.kind === "gateway");
    anchor.current = null;
    moveTo(next, !manual && target && canvasW * next > width - 24 ? target.x : canvasW / 2, !manual && target && canvasH * next > height - 24 ? target.y : canvasH / 2);
  }, [canvasH, canvasW, moveTo, narrow, viewport]);

  useLayoutEffect(() => { userPositioned.current = false; anchor.current = null; }, [orientation, groupBy, narrow]);
  useLayoutEffect(() => {
    const el = containerRef.current!;
    let last = "";
    const syncFit = () => {
      const size = el.clientWidth + "/" + el.clientHeight;
      if (last === size || userPositioned.current) return;
      last = size;
      handleFitView(false);
    };
    syncFit();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(syncFit);
    ro.observe(el);
    return () => ro.disconnect();
  }, [orientation, groupBy, canvasW, canvasH, collapsed, narrow, handleFitView]);

  const toggleCollapse = (key: string) => { anchor.current = key; setCollapsed((prev) => ({ ...prev, [key]: !prev[key] })); };

  return (
    <>
      <div className="relative flex min-h-0 min-w-0 flex-1 flex-col">
      <div
        ref={containerRef}
        role="region"
        aria-label={tr("网络拓扑画布")}
        style={{ touchAction: "pan-x pan-y" }}
        className={"relative min-h-0 min-w-0 flex-1 overflow-auto overscroll-contain bg-[var(--u5-surface)] select-none " + (panning ? "cursor-grabbing" : "cursor-grab")}
      >
        <div
          className={`flex justify-center overflow-clip min-h-full ${
            narrow && orientation === "vertical" ? "items-start px-3 pt-6 pb-8" : "items-center p-3"
          }`}
          style={{ minWidth: Math.round(canvasW * zoom) + 24 }}
        >
          <div ref={stageRef} style={{ width: Math.round(canvasW * zoom), height: Math.round(canvasH * zoom) }} className="relative">
            <div style={{ width: canvasW, height: canvasH, transform: `scale(${zoom})`, transformOrigin: "top left" }} className="relative">
              <TopologyCanvasView edges={edges} canvasW={canvasW} canvasH={canvasH} animating orientation={orientation} spotEdges={spot ? spot.edges : null} reach={narrow ? undefined : 0} />
              <TopologyNodeOverlay nodes={nodes} edges={edges} pods={pods} ports={snap.ports} collapsed={collapsed} forceExpandSsids={forceExpandSsids} narrow={narrow} orientation={orientation} zoom={zoom} spotlightId={spotlightId} spot={spot} onToggleCollapse={toggleCollapse} onSpotlight={onSpotlight} onSelectClient={onSelectClient} />
            </div>
          </div>
        </div>
        {spotlightId && <TopologySpotlightBar spotlightId={spotlightId} spot={spot} onSelectClient={onSelectClient} onDismiss={() => onSpotlight?.(null)} />}
      </div>
        <div className="absolute bottom-4 left-4 z-20">
          <TopologyControls zoom={zoom} orientation={orientation} onOrientationChange={setOrientation} onZoomByButton={zoomByButton} onFitView={() => handleFitView(true)} />
        </div>
      </div>
    </>
  );
}
