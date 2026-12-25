import { tr } from "../../i18n/index.ts";
import { useEffect, useRef, useState, type ReactNode } from "react";
import {
  IconChevronLeft as ChevronLeft,
  IconChevronRight as ChevronRight,
  IconFile as File,
  IconFolder as Folder,
  IconSquare as Square,
} from "../v5/KubaiIcons";
import { useDeferPageUpdate } from "../../engine/pageUpdate.ts";
import { Button } from "../ui/Primitives";
import { CapsuleSeg, Seg } from "../v5/UniFiPrimitives";
import {
  ToolError,
  errorText,
  fmtBytes,
  fmtTime,
  getJSON,
  postJSON,
  usageTiles,
  useGuardedAction,
  type UsageResult,
} from "./toolsApi";
import {
  ROOTS,
  SmartSection,
  WakeList,
  type DiskRoot,
} from "../../features/drive/StorageDiskSection";

export { WakeList };

const USAGE_PALETTE = [
  "var(--u5-blue)",
  "color-mix(in srgb, var(--u5-blue) 76%, var(--u5-surface))",
  "color-mix(in srgb, var(--u5-blue) 56%, var(--u5-surface))",
  "color-mix(in srgb, var(--u5-blue) 40%, var(--u5-surface))",
  "color-mix(in srgb, var(--u5-blue) 28%, var(--u5-surface))",
  "color-mix(in srgb, var(--u5-ink-3) 45%, var(--u5-surface))",
];

function fmtSharePct(share: number): string {
  const pct = share * 100;
  if (pct >= 10) return `${pct.toFixed(0)}%`;
  if (pct >= 0.1) return `${pct.toFixed(1)}%`;
  if (pct > 0) return "<0.1%";
  return "0%";
}

export function UsageMap({ result, onOpen }: { result: UsageResult; onOpen?: (name: string) => void }) {
  const tiles = usageTiles(result);
  if (tiles.length === 0) return <div className="tool-empty">{result.partial ? tr("未能获取目录明细") : tr("目录为空")}</div>;
  return (
    <div className="flex flex-col gap-3">
      <div
        className="flex h-2.5 w-full overflow-hidden rounded-full bg-[var(--u5-subtle)]"
        aria-label={tr("目录容量占比分布条")}
      >
        {tiles.map((t, idx) => {
          const pct = Math.max(0, Math.min(100, t.share * 100));
          if (pct < 0.15) return null;
          const color = t.other ? "var(--u5-ink-3)" : USAGE_PALETTE[idx % USAGE_PALETTE.length];
          const clickable = t.dir && !!onOpen;
          return (
            <div
              key={t.name}
              title={`${t.name} ${fmtBytes(t.kb * 1024)} (${fmtSharePct(t.share)})`}
              onClick={clickable ? () => onOpen?.(t.name) : undefined}
              style={{ width: `${pct}%`, backgroundColor: color }}
              className={`h-full border-r border-[var(--u5-surface)] last:border-r-0 ${
                clickable ? "cursor-pointer transition-opacity hover:opacity-85" : ""
              }`}
            />
          );
        })}
      </div>

      <div className="-mx-2.5 divide-y divide-[var(--u5-hairline)] sm:mx-0 md:overflow-hidden md:rounded-[var(--u5-r-panel)] md:border md:border-[var(--u5-border)] md:bg-[var(--u5-surface)]">
        {tiles.map((t, idx) => {
          const pctNum = Math.max(0, Math.min(100, t.share * 100));
          const pctLabel = fmtSharePct(t.share);
          const color = t.other ? "var(--u5-ink-3)" : USAGE_PALETTE[idx % USAGE_PALETTE.length];
          const rowContent = (
            <>
              <div className="flex min-w-0 flex-1 items-center gap-2.5">
                <span
                  aria-hidden="true"
                  className="h-2.5 w-2.5 shrink-0 rounded-[var(--u5-r-xs)]"
                  style={{ backgroundColor: color }}
                />
                {t.dir ? (
                  <Folder size={15} className="shrink-0 text-[var(--u5-blue)]" />
                ) : (
                  <File size={14} className="shrink-0 text-[var(--u5-ink-3)]" />
                )}
                <span className="[overflow-wrap:anywhere] sm:truncate text-[length:var(--u5-fs-base)] font-medium text-[var(--u5-ink)]">
                  {t.name}
                </span>
              </div>

              <div className="hidden w-[160px] shrink-0 sm:block md:w-[220px]">
                <div className="h-[5px] w-full overflow-hidden rounded-full bg-[var(--u5-subtle)]">
                  <div
                    className="h-full rounded-full"
                    style={{
                      width: pctNum > 0 ? `${Math.max(1.2, pctNum)}%` : "0%",
                      backgroundColor: color,
                    }}
                  />
                </div>
              </div>

              <div className="flex shrink-0 items-center justify-end gap-1 u5-mono text-[length:var(--u5-fs-sm)] sm:gap-2.5">
                <span className="text-right font-medium text-[var(--u5-ink)] sm:w-[72px]">
                  {fmtBytes(t.kb * 1024)}
                </span>
                <span className="w-[40px] text-right text-[var(--u5-ink-3)] sm:w-[46px]">{pctLabel}</span>
                <span className="flex w-4 justify-end text-[var(--u5-ink-3)]">
                  {t.dir && onOpen ? <ChevronRight size={14} /> : null}
                </span>
              </div>
            </>
          );

          return t.dir && onOpen ? (
            <button
              key={t.name}
              type="button"
              title={t.name}
              onClick={() => onOpen(t.name)}
              className="flex w-full items-center justify-between gap-2 px-2.5 py-2.5 text-left transition hover:bg-[var(--u5-hover)] sm:gap-3 sm:px-3.5"
            >
              {rowContent}
            </button>
          ) : (
            <div
              key={t.name}
              title={t.name}
              className="flex w-full items-center justify-between gap-2 px-2.5 py-2.5 text-left sm:gap-3 sm:px-3.5"
            >
              {rowContent}
            </div>
          );
        })}
      </div>
    </div>
  );
}

function UsageSection({
  controlledRoot,
  onSelectRoot,
  hideRootSwitcher = false,
  header,
  mountPoint,
}: {
  mountPoint?: string;
  controlledRoot?: DiskRoot;
  onSelectRoot?: (next: DiskRoot) => void;
  hideRootSwitcher?: boolean;
  header?: ReactNode;
}) {
  const [innerRoot, setInnerRoot] = useState<DiskRoot>(controlledRoot ?? "nvme");
  const root = controlledRoot ?? innerRoot;
  const [path, setPath] = useState("/");
  const [result, setResult] = useState<UsageResult | null>(null);
  const [loadingCache, setLoadingCache] = useState(false);
  const [scanning, setScanning] = useState(false);
  useDeferPageUpdate(scanning);
  const [error, setError] = useState("");
  const abort = useRef<AbortController | null>(null);
  const prevRootRef = useRef<DiskRoot>(root);
  const { armed, running, press } = useGuardedAction([root, path].join(":"));
  const cached = useRef<AbortController | null>(null);
  useEffect(() => () => abort.current?.abort(), []);

  useEffect(() => {
    if (prevRootRef.current !== root) {
      prevRootRef.current = root;
      abort.current?.abort();
      setScanning(false);
      setPath("/");
    }
  }, [root]);

  useEffect(() => {
    const ctrl = new AbortController();
    setLoadingCache(true);
    setError("");
    cached.current = ctrl;
    getJSON<{ cached: boolean; result?: UsageResult }>(
      `/api/v1/tools/storage/usage?root=${root}&path=${encodeURIComponent(path)}`,
      ctrl.signal,
    )
      .then((res) => {
        if (!ctrl.signal.aborted) setResult(res.result ?? null);
      })
      .catch((err) => {
        if (!ctrl.signal.aborted) {
          console.warn("Failed to load cached storage usage", err);
          setResult(null);
        }
      })
      .finally(() => {
        if (!ctrl.signal.aborted) setLoadingCache(false);
      });
    return () => ctrl.abort();
  }, [root, path]);

  const scan = (token?: string, guard?: AbortSignal) => {
    if (guard?.aborted) return;
    cached.current?.abort();
    const ctrl = new AbortController();
    guard?.addEventListener("abort", () => ctrl.abort(), { once: true });
    abort.current = ctrl;
    setScanning(true);
    setError("");
    return postJSON<{ result: UsageResult }>("/api/v1/tools/storage/usage", { root, path }, token, ctrl.signal)
      .then((res) => {
        if (!ctrl.signal.aborted) setResult(res.result);
      })
      .catch((e) => {
        if (!ctrl.signal.aborted) {
          setError(e instanceof ToolError && e.status === 428 ? tr("需要重新确认") : errorText(e));
        }
      })
      .finally(() => abort.current === ctrl && setScanning(false));
  };

  const up = () => setPath(path.replace(/\/[^/]+\/?$/, "") || "/");
  const fullPath = (mountPoint ?? "") + (path === "/" ? "" : path) || "/";
  const shortPath = fullPath.length > 22 ? "/…/" + fullPath.split("/").filter(Boolean).pop() : fullPath;

  const scanAction = scanning ? (
    <Button
      variant="danger"
      className="min-w-[64px] shrink-0 justify-center tool-touch"
      onClick={() => abort.current?.abort()}
    >
      <Square size={11} />{" "}{tr("停止")}
    </Button>
  ) : root === "sata" ? (
    <Button
      variant={armed === "scan" ? "danger-solid" : "secondary"}
      className="min-w-[64px] shrink-0 justify-center tool-touch"
      disabled={loadingCache || running === "scan"}
      onClick={() => press("scan", "storage.scan", `sata:${path}`, scan, (e) => setError(errorText(e)))}
    >
      {armed === "scan" ? tr("确认唤醒") : tr("扫描")}
    </Button>
  ) : (
    <Button
      variant="secondary"
      className="min-w-[64px] shrink-0 justify-center tool-touch"
      disabled={loadingCache}
      onClick={() => void scan()}
    >
      {tr("扫描")}
    </Button>
  );

  return (
    <div className="tool-stack">
      {header ? (
        <>
          <div className="flex items-center justify-between gap-2">
            <div className="min-w-0 flex-1">{header}</div>
            {scanAction}
          </div>
          <div className="flex min-w-0 flex-wrap items-center justify-between gap-2">
            <div className="flex min-w-0 flex-1 items-center gap-1.5">
              {path !== "/" && (
                <Button variant="ghost" className="tool-touch !px-2" disabled={scanning} onClick={up} aria-label={tr("上一级目录")}>
                  <ChevronLeft size={15} />
                </Button>
              )}
              <details className="group min-w-0 text-[length:var(--u5-fs-sm)] font-medium text-[var(--u5-ink)]">
                <summary className="tool-mono inline-flex cursor-pointer list-none items-center gap-1 [overflow-wrap:anywhere] [&::-webkit-details-marker]:hidden" title={fullPath}>
                  <ChevronRight size={13} className="shrink-0 text-[var(--u5-ink-3)] transition-transform group-open:rotate-90" />
                  <span className="group-open:hidden">{shortPath}</span>
                  <span className="hidden group-open:inline">{fullPath}</span>
                </summary>
              </details>
            </div>
            {result && (
              <span className="shrink-0 u5-mono text-[length:var(--u5-fs-sm)] text-[var(--u5-ink-3)]">
                {tr("扫描目录 {0} / {1}", fmtBytes(result.totalKb * 1024), fmtTime(result.scannedAt))}
              </span>
            )}
          </div>
        </>
      ) : (
        <div className="tool-bar">
          {!hideRootSwitcher ? (
            <CapsuleSeg
              options={ROOTS}
              value={root}
              onChange={(v) => {
                abort.current?.abort();
                setInnerRoot(v);
                onSelectRoot?.(v);
                setPath("/");
              }}
            />
          ) : (
            <div className="flex min-w-0 flex-1 items-center gap-1.5 max-sm:flex-wrap">
              {path !== "/" && (
                <Button variant="ghost" className="tool-touch !px-2" disabled={scanning} onClick={up} aria-label={tr("上一级目录")}>
                  <ChevronLeft size={15} />
                </Button>
              )}
              <details className="group min-w-0 text-[length:var(--u5-fs-sm)] font-medium text-[var(--u5-ink)]">
                <summary className="tool-mono inline-flex cursor-pointer list-none items-center gap-1 [overflow-wrap:anywhere] [&::-webkit-details-marker]:hidden" title={fullPath}>
                  <ChevronRight size={13} className="shrink-0 text-[var(--u5-ink-3)] transition-transform group-open:rotate-90" />
                  <span className="group-open:hidden">{shortPath}</span>
                  <span className="hidden group-open:inline">{fullPath}</span>
                </summary>
              </details>
              {result && (
                <span className="shrink-0 u5-mono text-[length:var(--u5-fs-sm)] text-[var(--u5-ink-3)] max-sm:w-full">
                  {tr("扫描目录 {0} / {1}", fmtBytes(result.totalKb * 1024), fmtTime(result.scannedAt))}
                </span>
              )}
            </div>
          )}
          <div className="ml-auto">{scanAction}</div>
        </div>
      )}
      {!hideRootSwitcher && (
        <div className="tool-bar">
          {path !== "/" && (
            <Button variant="ghost" className="tool-touch" disabled={scanning} onClick={up} aria-label={tr("上一级目录")}>
              <ChevronLeft size={15} />
            </Button>
          )}
          <span className="tool-mono min-w-0 flex-1 truncate text-[length:var(--u5-fs-sm)] text-[var(--u5-ink)]">{path}</span>
          <span className="shrink-0 u5-mono text-[length:var(--u5-fs-sm)] text-[var(--u5-ink-3)]">
            {result ? `${fmtBytes(result.totalKb * 1024)} / ${fmtTime(result.scannedAt)}` : "-"}
          </span>
        </div>
      )}
      {root === "sata" && !scanning && (
        <div className="tool-note" data-tone="warn">
          {tr("扫描会唤醒机械盘并让它保持运转到扫描结束。{0}", result ? tr("下方为上次扫描的结果。") : "")}
        </div>
      )}
      {scanning && (
        <div className="tool-note" role="status">
          {tr("正在扫描，离开此页会停止")}
        </div>
      )}
      {error && (
        <div className="tool-note" data-tone="err" role="alert">
          {error}
        </div>
      )}
      {result?.partial && (
        <div className="tool-note" data-tone="warn" role="status">
          {tr("部分目录未能读取，结果不完整，未保存")}
        </div>
      )}
      {result ? (
        <UsageMap
          result={result}
          onOpen={scanning ? undefined : (name) => setPath(`${path === "/" ? "" : path}/${name}`)}
        />
      ) : (
        !scanning && <div className="tool-empty">{tr("尚未扫描")}</div>
      )}
    </div>
  );
}

export type StorageDeepSection = "usage" | "smart";

const SECTIONS: Array<{ id: StorageDeepSection; label: string }> = [
  { id: "usage", label: tr("空间") },
  { id: "smart", label: "SMART" },
];

/** Storage detail. Each section loads only while it is the one shown. */
export function StorageDeepPanel({
  activeSection,
  selectedRoot,
  onSelectRoot,
  hideRootSwitcher = false,
  header,
  mountPoint,
}: {
  mountPoint?: string;
  activeSection?: StorageDeepSection;
  selectedRoot?: DiskRoot;
  onSelectRoot?: (next: DiskRoot) => void;
  hideRootSwitcher?: boolean;
  header?: ReactNode;
} = {}) {
  const [innerSection, setInnerSection] = useState<StorageDeepSection>("usage");
  const section = activeSection ?? innerSection;
  if (activeSection) {
    return (
      <div>
        {section === "usage" && (
          <UsageSection
            controlledRoot={selectedRoot}
            onSelectRoot={onSelectRoot}
            hideRootSwitcher={hideRootSwitcher}
            header={header}
            mountPoint={mountPoint}
          />
        )}
        {section === "smart" && <SmartSection />}
      </div>
    );
  }
  return (
    <section className="ui-panel overflow-hidden">
      <div className="px-3.5 pt-1 md:px-4">
        <Seg
          variant="underline"
          ariaLabel={tr("存储详情分区")}
          value={section}
          onChange={setInnerSection}
          options={SECTIONS}
        />
      </div>
      <div className="p-3.5 md:p-4">
        {section === "usage" && <UsageSection />}
        {section === "smart" && <SmartSection />}
      </div>
    </section>
  );
}
