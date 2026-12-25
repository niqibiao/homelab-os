import { useEffect, useMemo, useRef } from "react";
import type { TopoEdge } from "./topologyGraph";
import {
  ACTIVE_RATE_EPS,
  TUBE_MAX_WIDTH,
  buildTubes,
  flowIntensity,
  particleCounts,
  tubeWidth,
  uploadShare,
  type TubeEdge,
} from "./flowTube";

interface Particle {
  /** Position along the link, 0 to 1. */
  t: number;
  /** Pixels per second before the rate is applied. */
  speed: number;
  /** Position across the tube, -1 to 1. */
  lane: number;
  size: number;
  /** Below the upload share the particle runs up, above it down. */
  mix: number;
}

interface LinkState {
  rate: number;
  share: number;
}

const FRAME_INTERVAL_MS = 1000 / 30;

/** Canvas cannot use CSS variables, so read the shared colours once per theme. */
function readPalette(dark: boolean) {
  const css = getComputedStyle(document.documentElement);
  const color = (name: string) => css.getPropertyValue(name).trim();
  return {
    dark,
    tube: color("--u5-blue"),
    up: color("--rate-up"),
    down: color("--rate-down"),
    haloAlpha: dark ? 0.08 : 0.055,
    tubeAlpha: dark ? 0.16 : 0.11,
    idleAlpha: dark ? 0.3 : 0.22,
    particleAlpha: dark ? 0.85 : 0.65,
  };
}

function prefersReducedMotion(): boolean {
  return typeof window !== "undefined" && typeof window.matchMedia === "function"
    ? window.matchMedia("(prefers-reduced-motion: reduce)").matches
    : false;
}

function buildParticles(tubes: TubeEdge[]): Particle[][] {
  return particleCounts(tubes).map((count) =>
    Array.from({ length: count }, (_, i) => ({
      t: (i * 0.618034 + Math.random() * 0.02) % 1,
      speed: 16 + Math.random() * 18,
      lane: Math.random() * 2 - 1,
      size: 1.1 + Math.random() * 0.7,
      mix: Math.random(),
    })),
  );
}

function traceTube(ctx: CanvasRenderingContext2D, { path }: TubeEdge) {
  ctx.beginPath();
  ctx.moveTo(path.x[0], path.y[0]);
  for (let i = 1; i < path.count; i++) ctx.lineTo(path.x[i], path.y[i]);
}

function sameEdgeIds(prev: string[], tubes: TubeEdge[]): boolean {
  return prev.length === tubes.length && tubes.every((t, i) => prev[i] === t.edge.id);
}

export function TopologyCanvasView({
  edges,
  canvasW,
  canvasH,
  animating,
  orientation,
  spotEdges,
  reach,
}: {
  edges: TopoEdge[];
  canvasW: number;
  canvasH: number;
  animating: boolean;
  orientation: "horizontal" | "vertical";
  spotEdges: Set<string> | null;
  reach?: number;
}) {
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const isVert = orientation === "vertical";
  const edgeReach = reach !== undefined ? reach : isVert ? 0 : 14;
  const tubes = useMemo(() => buildTubes(edges, isVert, edgeReach), [edges, isVert, edgeReach]);
  const tubesRef = useRef<TubeEdge[]>(tubes);
  tubesRef.current = tubes;
  const spotEdgesRef = useRef<Set<string> | null>(spotEdges);
  spotEdgesRef.current = spotEdges;

  const linkStateRef = useRef<Map<string, LinkState>>(new Map());
  const particlesRef = useRef<Particle[][]>([]);
  const lastEdgeIdsRef = useRef<string[]>([]);
  const lastSyncedTubesRef = useRef<TubeEdge[] | null>(null);
  const syncLoopRef = useRef<(() => void) | null>(null);

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    const maxDpr = Math.min(
      window.devicePixelRatio || 1,
      2,
      8192 / canvasW,
      8192 / canvasH,
      Math.sqrt(8_000_000 / (canvasW * canvasH)),
    );
    canvas.width = canvasW * maxDpr;
    canvas.height = canvasH * maxDpr;

    const syncEdgesIfNeeded = () => {
      const tubes = tubesRef.current;
      if (lastSyncedTubesRef.current === tubes) return;
      lastSyncedTubesRef.current = tubes;

      const linkState = linkStateRef.current;
      const validIds = new Set<string>();
      for (let i = 0; i < tubes.length; i++) {
        validIds.add(tubes[i].edge.id);
      }
      for (const id of linkState.keys()) {
        if (!validIds.has(id)) {
          linkState.delete(id);
        }
      }

      if (!sameEdgeIds(lastEdgeIdsRef.current, tubes)) {
        lastEdgeIdsRef.current = tubes.map((g) => g.edge.id);
        particlesRef.current = buildParticles(tubes);
      }
    };

    const hasAnyActiveRate = (): boolean => {
      const linkState = linkStateRef.current;
      const tubes = tubesRef.current;
      for (let i = 0; i < tubes.length; i++) {
        const e = tubes[i].edge;
        const target = (e.rxMbps ?? 0) + (e.txMbps ?? 0);
        if (target > ACTIVE_RATE_EPS) return true;
        if ((linkState.get(e.id)?.rate ?? 0) > ACTIVE_RATE_EPS) return true;
      }
      return false;
    };

    let palette: ReturnType<typeof readPalette> | null = null;

    const drawFrame = (dtMs: number, advance: boolean): boolean => {
      const tubes = tubesRef.current;
      const linkState = linkStateRef.current;
      const dark = document.documentElement.classList.contains("dark");
      if (palette?.dark !== dark) palette = readPalette(dark);
      const colors = palette;
      const follow = advance ? 1 - Math.pow(0.9, dtMs / (1000 / 60)) : 1;
      const spot = spotEdgesRef.current;

      ctx.setTransform(maxDpr, 0, 0, maxDpr, 0, 0);
      ctx.clearRect(0, 0, canvasW, canvasH);
      ctx.lineCap = "round";
      ctx.lineJoin = "round";

      let anyActive = false;
      const links = tubes.map(({ edge: e }) => {
        const target = (e.rxMbps ?? 0) + (e.txMbps ?? 0);
        const targetShare = uploadShare(e.rxMbps, e.txMbps);
        const prev = linkState.get(e.id) ?? { rate: target, share: targetShare };
        let rate = prev.rate + (target - prev.rate) * follow;
        if (target <= ACTIVE_RATE_EPS && rate <= ACTIVE_RATE_EPS) rate = 0;
        // Keep the last split while a link fades out.
        const share = target > 0 ? prev.share + (targetShare - prev.share) * follow : prev.share;
        linkState.set(e.id, { rate, share });
        if (rate > ACTIVE_RATE_EPS) anyActive = true;
        return { width: tubeWidth(rate), pace: 1 + flowIntensity(rate) * 1.6, share, dimmed: Boolean(spot && !spot.has(e.id)) };
      });

      tubes.forEach((tube, i) => {
        const { width, dimmed } = links[i];
        const fade = dimmed ? 0.25 : 1;
        ctx.strokeStyle = colors.tube;
        traceTube(ctx, tube);
        if (width > 0) {
          ctx.globalAlpha = colors.haloAlpha * fade;
          ctx.lineWidth = width + 7;
          ctx.stroke();
          ctx.globalAlpha = colors.tubeAlpha * fade;
          ctx.lineWidth = width;
        } else {
          ctx.globalAlpha = colors.idleAlpha * fade;
          ctx.lineWidth = 2.5;
        }
        ctx.stroke();
      });

      ctx.globalAlpha = colors.particleAlpha;
      tubes.forEach(({ path }, i) => {
        const { width, pace, share, dimmed } = links[i];
        if (width <= 0) return;
        const particles = particlesRef.current[i] ?? [];
        const shown = Math.round((particles.length * width) / TUBE_MAX_WIDTH);
        const step = advance ? (pace * dtMs) / 1000 / path.length : 0;
        const half = width / 2 - 0.8;
        for (const up of [false, true]) {
          ctx.fillStyle = up ? colors.up : colors.down;
          for (let n = 0; n < shown; n++) {
            const p = particles[n];
            if (p.mix < share !== up) continue;
            if (step) p.t = (((p.t + (up ? -step : step) * p.speed) % 1) + 1) % 1;
            if (dimmed) continue;
            const at = Math.min(path.count - 1, Math.round(p.t * (path.count - 1)));
            const along = (p.t * (path.count - 1) - at) * (path.length / (path.count - 1));
            const off = p.lane * half;
            ctx.fillRect(
              path.x[at] + path.ny[at] * along + path.nx[at] * off - p.size / 2,
              path.y[at] - path.nx[at] * along + path.ny[at] * off - p.size / 2,
              p.size,
              p.size,
            );
          }
        }
      });
      ctx.globalAlpha = 1;
      return anyActive;
    };

    let rafId = 0;
    let lastTs = 0;

    const cancelLoop = () => {
      if (rafId !== 0) {
        window.cancelAnimationFrame(rafId);
        rafId = 0;
      }
    };

    const canAnimateNow = () => animating && !document.hidden && !prefersReducedMotion();

    const tick = (now: number) => {
      rafId = 0;
      syncEdgesIfNeeded();
      if (!canAnimateNow()) return;
      if (lastTs !== 0 && now - lastTs < FRAME_INTERVAL_MS - 1) {
        rafId = window.requestAnimationFrame(tick);
        return;
      }
      const rawDt = lastTs === 0 ? FRAME_INTERVAL_MS : now - lastTs;
      const dtMs = Math.min(100, Math.max(1, rawDt));
      lastTs = now;
      const stillActive = drawFrame(dtMs, true);
      if (stillActive && canAnimateNow()) {
        rafId = window.requestAnimationFrame(tick);
      }
    };

    const syncLoop = () => {
      syncEdgesIfNeeded();
      if (!canAnimateNow() || !hasAnyActiveRate()) {
        cancelLoop();
        lastTs = 0;
        drawFrame(0, false);
        return;
      }
      if (rafId === 0) {
        lastTs = 0;
        drawFrame(0, false);
        rafId = window.requestAnimationFrame(tick);
      }
    };

    const handleVisibilityChange = () => {
      if (document.hidden) {
        cancelLoop();
        lastTs = 0;
      } else {
        syncLoop();
      }
    };

    syncLoopRef.current = syncLoop;
    syncLoop();

    document.addEventListener("visibilitychange", handleVisibilityChange);
    const motionQuery =
      typeof window.matchMedia === "function" ? window.matchMedia("(prefers-reduced-motion: reduce)") : null;
    motionQuery?.addEventListener?.("change", syncLoop);
    // A paused or idle canvas is not redrawn by the loop, so follow theme changes here.
    const themeObserver = typeof MutationObserver === "function" ? new MutationObserver(syncLoop) : null;
    themeObserver?.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] });

    return () => {
      cancelLoop();
      if (syncLoopRef.current === syncLoop) syncLoopRef.current = null;
      document.removeEventListener("visibilitychange", handleVisibilityChange);
      motionQuery?.removeEventListener?.("change", syncLoop);
      themeObserver?.disconnect();
    };
  }, [animating, orientation, canvasW, canvasH]);

  useEffect(() => {
    syncLoopRef.current?.();
  }, [tubes, spotEdges]);

  return (
    <canvas
      ref={canvasRef}
      style={{ width: canvasW, height: canvasH }}
      className="pointer-events-none absolute inset-0"
    />
  );
}
