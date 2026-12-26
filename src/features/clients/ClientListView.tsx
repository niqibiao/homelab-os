import { tr } from "../../i18n/index.ts";
import { useMemo, useState } from "react";
import {
  IconArrowDown as ArrowDown,
  IconArrowUp as ArrowUp,
  IconChevronRight as ChevronRight,
  IconChevronsUpDown as ChevronsUpDown,
  IconTimeMachine as TimeMachine,
  IconSearch as Search,
} from "../../components/v5/KubaiIcons";
import type { ApRadioNode, ClientDevice, NetworkSnapshot } from "../../types/network";
import { HardwareGlyph } from "../../components/HardwareGlyph";
import { deviceControlState, type ControlStatus } from "../../components/control/controlModel";
import { wifiSignalTextClass } from "../../lib/signalTone";
import { CapsuleSeg, InlineSparkline, MobileGlassHeader, OutlineSeg, SignalBars, fmtCompactRate, fmtGb } from "../../components/v5/UniFiPrimitives";
import type { ClientsSubTab } from "../../components/v5/ClientsV5";
import {
  DEFAULT_CLIENT_SORT,
  sortClients,
  toggleClientSort,
  type ClientSortKey,
  type ClientSortState,
} from "./clientSort";

interface ClientListViewProps {
  snap: NetworkSnapshot;
  compact: boolean;
  selectedClientId: string | null;
  control: ControlStatus | null;
  managedClient: (c: ClientDevice) => boolean;
  onSubTabChange: (tab: ClientsSubTab) => void;
  onOpenTimeline?: () => void;
  onSelectClient: (id: string) => void;
}

function BluetoothIcon({ size = 16.5, strokeWidth = 1.9 }: { size?: number; strokeWidth?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={strokeWidth}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
    >
      <path d="m7 7 10 10-5 5V2l5 5L7 17" />
    </svg>
  );
}

function resolveClientUplink(c: ClientDevice, apNodes: ApRadioNode[]): string | undefined {
  if (c.uplinkLabel) return c.uplinkLabel;
  if (c.uplinkNodeId) {
    const matched = apNodes.find((a) => a.id === c.uplinkNodeId);
    if (matched?.name) return matched.name;
    if (c.uplinkNodeId === "router") return tr("主路由");
    return c.uplinkNodeId;
  }
  return undefined;
}

function shortenApName(raw?: string): string {
  if (!raw) return "";
  let s = raw.trim();
  const noParen = s.replace(/\s*[（(][^）)]*[）)]\s*$/, "").trim();
  if (noParen) s = noParen;
  const stripped = s
    .replace(/(?:[\s/_-]+(?:(?:wifi|wi-fi)\s*\d+|mesh|pro|max|plus|ultra|lite|router|ap|[a-z]{1,3}\d{2,5}[a-z0-9-]*))+$/i, "")
    .trim();
  return stripped || s;
}

function buildDesktopSubtitle(c: ClientDevice, displayName: string): string {
  const norm = (v?: string) => (v ?? "").trim().toLowerCase();
  const dNorm = norm(displayName);
  const ipNorm = norm(c.ip);
  const hostRaw = (c.hostname ?? "").trim();
  const hostNorm = norm(hostRaw);
  const hostBase = hostNorm.replace(/\.(lan|local)$/i, "");
  const modelRaw = (c.model ?? "").trim();
  const modelNorm = norm(modelRaw);

  const parts: string[] = [];
  const hostValid =
    hostRaw.length > 0 &&
    hostNorm !== ipNorm &&
    hostNorm !== dNorm &&
    hostBase !== dNorm;
  if (hostValid) {
    parts.push(hostRaw);
  }

  const modelValid =
    modelRaw.length > 0 &&
    modelNorm !== ipNorm &&
    modelNorm !== dNorm &&
    !dNorm.includes(modelNorm) &&
    (!hostValid || (modelNorm !== hostNorm && !hostNorm.includes(modelNorm)));
  if (modelValid) {
    parts.push(modelRaw);
  }

  if (parts.length === 0 && c.mac && norm(c.mac) !== dNorm && norm(c.mac) !== ipNorm) {
    parts.push(c.mac);
  }
  return parts.join("  ");
}

function formatMobileBand(c: ClientDevice): string {
  if (c.band === "wired") return tr("有线");
  if (c.band === "5g") return "5G";
  if (c.band === "2.4g") return "2.4G";
  if (c.band === "iot") return "IoT";
  return c.band ? c.band.toUpperCase() : "";
}

function ClientTableRow({
  client: c,
  apNodes,
  isSelected,
  isPaused,
  onSelect,
}: {
  client: ClientDevice;
  apNodes: ApRadioNode[];
  isSelected: boolean;
  isPaused: boolean;
  onSelect: () => void;
}) {
  const displayName = c.alias || c.name;
  const subtitle = buildDesktopSubtitle(c, displayName);
  const uplinkText = resolveClientUplink(c, apNodes);
  const hasRx24 = typeof c.totalRxGb === "number" && Number.isFinite(c.totalRxGb);
  const hasTx24 = typeof c.totalTxGb === "number" && Number.isFinite(c.totalTxGb);
  const has24 = (hasRx24 && c.totalRxGb! > 0.0005) || (hasTx24 && c.totalTxGb! > 0.0005);
  const linkSpeed = c.linkSpeedMbps;

  return (
    <tr onClick={onSelect} className={`clickable ${isSelected ? "bg-[var(--u5-selected)]" : ""}`}>
      <td>
        <div className="flex min-w-0 items-center gap-2.5">
          <HardwareGlyph kind={c.kind} size="sm" />
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-1.5 font-medium text-[var(--u5-ink)]">
              <span className={`truncate ${c.online ? "" : "text-[var(--u5-ink-3)]"}`}>{displayName}</span>
              <span
                className={`inline-block h-1.5 w-1.5 shrink-0 rounded-full ${
                  c.online ? "bg-[var(--u5-ok)]" : "bg-[var(--u5-border-strong)]"
                }`}
              />
              {isPaused && (
                <span className="u5-badge bg-[var(--u5-bad-soft)] text-[var(--u5-bad)]">
                  {tr("已暂停")}
                </span>
              )}
            </div>
            {subtitle && (
              <div className="u5-mono truncate text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
                {subtitle}
              </div>
            )}
          </div>
        </div>
      </td>
      <td>
        <div className="u5-mono font-medium text-[var(--u5-blue)]">{c.ip}</div>
        {c.fixedIp && <div className="text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{tr("固定 IP")}</div>}
      </td>
      <td>
        <div className="text-[var(--u5-ink)]">{uplinkText || "—"}</div>
        <div className="u5-mono text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
          {c.band === "wired"
            ? typeof linkSpeed === "number" && linkSpeed > 0
              ? tr("有线 {0}", linkSpeed >= 1000 ? `${linkSpeed / 1000}GbE` : `${linkSpeed}M`)
              : tr("有线直连")
            : c.ssid
              ? c.band && c.ssid.toLowerCase().includes(c.band.toLowerCase())
                ? c.ssid
                : c.band
                  ? `${c.ssid} ${c.band.toUpperCase()}`
                  : c.ssid
              : c.band
                ? c.band.toUpperCase()
                : "—"}
        </div>
      </td>
      <td className="u5-mono">
        {c.band === "wired" ? (
          <span className="text-[var(--u5-ink-2)]">{tr("100% 有线")}</span>
        ) : typeof c.signalDbm === "number" && c.signalDbm < 0 ? (
          <span className={`inline-flex items-center font-medium ${wifiSignalTextClass(c.signalDbm)}`}>
            <SignalBars dbm={c.signalDbm} />
            {c.signalDbm} dBm
          </span>
        ) : (
          <span className="text-[var(--u5-ink-3)]">-</span>
        )}
      </td>
      <td>
        <span
          className={`text-[length:var(--u5-fs-sm)] ${
            c.policy === "rule"
              ? "text-[var(--u5-ink-2)]"
              : c.policy === "direct"
                ? "text-[var(--u5-ok)]"
                : "text-[var(--u5-blue)]"
          }`}
        >
          {c.policy === "rule" ? tr("智能分流") : c.policy === "direct" ? tr("本地直连") : c.policy.toUpperCase()}
        </span>
      </td>
      <td className="u5-mono text-[length:var(--u5-fs-sm)]">
        {c.online ? (
          <div className="flex items-center gap-2">
            <InlineSparkline values={c.historyRx} upValues={c.historyTx ?? []} width={68} height={26} />
            <div className="flex min-w-[54px] flex-col leading-[1.35]">
              <span className="text-[var(--rate-up)]">↑ {fmtCompactRate(c.txMbps)}</span>
              <span className="text-[var(--rate-down)]">↓ {fmtCompactRate(c.rxMbps)}</span>
            </div>
          </div>
        ) : (
          <span className="text-[var(--u5-ink-3)]">-</span>
        )}
      </td>
      <td>
        {has24 ? (
          <div className="u5-mono flex flex-col items-end text-[length:var(--u5-fs-sm)] leading-[1.35]">
            <span className="text-[var(--u5-ink-2)]">
              <span className="mr-1 text-[var(--rate-up)]">↑</span>
              {fmtGb(c.totalTxGb)}
            </span>
            <span className="font-medium text-[var(--u5-ink)]">
              <span className="mr-1 font-normal text-[var(--rate-down)]">↓</span>
              {fmtGb(c.totalRxGb)}
            </span>
          </div>
        ) : (
          <div className="u5-mono text-right text-[length:var(--u5-fs-sm)] text-[var(--u5-ink-3)]">—</div>
        )}
      </td>
    </tr>
  );
}

function ClientMobileRow({
  client: c,
  apNodes,
  isPaused,
  onSelect,
}: {
  client: ClientDevice;
  apNodes: ApRadioNode[];
  isPaused: boolean;
  onSelect: () => void;
}) {
  const displayName = c.alias || c.name;
  const uplinkText = resolveClientUplink(c, apNodes);
  const shortAp = shortenApName(uplinkText);
  const bandText = formatMobileBand(c);
  const mobileSub = [bandText, shortAp].filter(Boolean).join(" / ") || c.mac || "";
  const rightMetric = (() => {
    if (!c.online) {
      const hasTotal = typeof c.totalRxGb === "number" || typeof c.totalTxGb === "number";
      const total24 = hasTotal
        ? (typeof c.totalRxGb === "number" ? c.totalRxGb : 0) + (typeof c.totalTxGb === "number" ? c.totalTxGb : 0)
        : undefined;
      return (
        <span className="u5-mono text-[length:var(--u5-fs-sm)] text-[var(--u5-ink-3)]">
          {total24 != null && total24 > 0.01 ? fmtGb(total24) : tr("离线")}
        </span>
      );
    }
    if (c.band === "wired") {
      const speed = c.linkSpeedMbps;
      const is25g = typeof speed === "number" && speed >= 2500;
      return (
        <span
          className={`u5-mono text-[length:var(--u5-fs-base)] font-medium ${
            is25g ? "text-[var(--u5-port-25g)]" : "text-[var(--u5-port-1g)]"
          }`}
        >
          {is25g ? "2.5GbE" : typeof speed === "number" && speed >= 1000 ? "GbE" : tr("有线")}
        </span>
      );
    }
    if (typeof c.signalDbm === "number" && c.signalDbm < 0) {
      return (
        <span className={`u5-mono text-[length:var(--u5-fs-base)] font-medium ${wifiSignalTextClass(c.signalDbm)}`}>
          {c.signalDbm} dBm
        </span>
      );
    }
    const liveRate =
      (typeof c.rxMbps === "number" && Number.isFinite(c.rxMbps) ? c.rxMbps : 0) +
      (typeof c.txMbps === "number" && Number.isFinite(c.txMbps) ? c.txMbps : 0);
    if (liveRate >= 0.05) {
      return <span className="u5-mono text-[length:var(--u5-fs-sm)] text-[var(--u5-ink-2)]">{fmtCompactRate(liveRate)}</span>;
    }
    if (bandText) return null;
    return <span className="u5-mono text-[length:var(--u5-fs-sm)] text-[var(--u5-ink-3)]">—</span>;
  })();

  return (
    <button
      type="button"
      onClick={onSelect}
      className="flex min-h-[58px] w-full items-center gap-3 px-4 py-2.5 text-left active:bg-[var(--u5-hover)]"
    >
      <div
        className={`flex h-9 w-9 shrink-0 items-center justify-center rounded-[var(--u5-r-ctrl)] bg-[var(--u5-subtle)] ${
          c.online ? "" : "opacity-55"
        }`}
      >
        <HardwareGlyph kind={c.kind} size="sm" />
      </div>
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-1.5 text-[length:var(--u5-fs-md)] font-medium text-[var(--u5-ink)]">
          <span className={`truncate ${c.online ? "" : "text-[var(--u5-ink-3)]"}`}>{displayName}</span>
          {isPaused && (
            <span className="u5-badge bg-[var(--u5-bad-soft)] text-[var(--u5-bad)]">
              {tr("已暂停")}
            </span>
          )}
        </div>
        <div className="mt-0.5 truncate text-[length:var(--u5-fs-sm)] text-[var(--u5-ink-3)]">
          {mobileSub}
        </div>
      </div>
      <div className="flex shrink-0 items-center gap-1.5">
        {rightMetric}
        <ChevronRight size={15} className="text-[var(--u5-ink-3)]" />
      </div>
    </button>
  );
}

function SortableHeaderCell({
  sortKey,
  label,
  sort,
  align = "left",
  onSort,
}: {
  sortKey: ClientSortKey;
  label: string;
  sort: ClientSortState;
  align?: "left" | "right";
  onSort: (key: ClientSortKey) => void;
}) {
  const active = sort.key === sortKey;
  const ariaSort = active ? (sort.dir === "asc" ? "ascending" : "descending") : "none";
  return (
    <th aria-sort={ariaSort} className={align === "right" ? "text-right" : undefined}>
      <button
        type="button"
        data-sort-key={sortKey}
        aria-label={tr("按{0}排序", label)}
        onClick={() => onSort(sortKey)}
        className={`group inline-flex cursor-pointer items-center gap-1 whitespace-nowrap rounded-[var(--u5-r-xs)] py-0.5 transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--u5-blue)] ${
          align === "right" ? "ml-auto justify-end" : "justify-start"
        } ${active ? "text-[var(--u5-blue)]" : "text-[var(--u5-ink-3)] hover:text-[var(--u5-ink)]"}`}
      >
        <span>{label}</span>
        {active ? (
          sort.dir === "asc" ? (
            <ArrowUp size={12} strokeWidth={2.2} className="shrink-0" />
          ) : (
            <ArrowDown size={12} strokeWidth={2.2} className="shrink-0" />
          )
        ) : (
          <ChevronsUpDown size={12} strokeWidth={1.85} className="shrink-0 opacity-55 transition-opacity group-hover:opacity-100" />
        )}
      </button>
    </th>
  );
}

type ClientScope = "all" | "online" | "5g" | "2.4g" | "wired" | "managed";

export function ClientListView({
  snap,
  compact,
  selectedClientId,
  control,
  managedClient,
  onSubTabChange,
  onOpenTimeline,
  onSelectClient,
}: ClientListViewProps) {
  const [scope, setScope] = useState<ClientScope>("all");
  const [query, setQuery] = useState("");
  const [sort, setSort] = useState<ClientSortState>(DEFAULT_CLIENT_SORT);

  const counts = useMemo(() => {
    const all = snap.clients.length;
    const online = snap.clients.filter((c) => c.online).length;
    const g5 = snap.clients.filter((c) => c.online && c.band === "5g").length;
    const g24 = snap.clients.filter((c) => c.online && (c.band === "2.4g" || c.band === "iot")).length;
    const wired = snap.clients.filter((c) => c.online && c.band === "wired").length;
    const managed = snap.clients.filter(managedClient).length;
    return { all, online, g5, g24, wired, managed };
  }, [snap.clients, managedClient]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    const matched = snap.clients.filter((c) => {
      if (scope === "online" && !c.online) return false;
      if (scope === "5g" && c.band !== "5g") return false;
      if (scope === "2.4g" && c.band !== "2.4g" && c.band !== "iot") return false;
      if (scope === "wired" && c.band !== "wired") return false;
      if (scope === "managed" && !managedClient(c)) return false;
      if (q) {
        const hay = `${c.alias || ""} ${c.name} ${c.hostname} ${c.ip} ${c.mac} ${c.model}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
    return sortClients(matched, sort, snap.apNodes);
  }, [snap.clients, snap.apNodes, scope, query, sort, managedClient]);

  const handleSortColumn = (key: ClientSortKey) => setSort((cur) => toggleClientSort(cur, key));

  const isClientPaused = (c: ClientDevice) =>
    control && c.mac ? deviceControlState(control, c.mac) === "paused" : Boolean(c.internetPaused);

  const onlineRows = filtered.filter((c) => c.online);
  const offlineRows = filtered.filter((c) => !c.online);

  return (
    <div className="mx-auto flex w-full max-w-[1440px] flex-col gap-4 px-4 py-4 lg:gap-6 lg:px-8 lg:py-6">
      <div className="flex flex-col gap-3 md:hidden">
        <MobileGlassHeader
          title={tr("网络终端")}
          right={
            <div className="u5-glass-pill">
              <button type="button" onClick={() => onSubTabChange("bluetooth")} aria-label={tr("蓝牙终端")} title={tr("蓝牙终端")}>
                <BluetoothIcon size={16.5} strokeWidth={1.9} />
              </button>
              <button type="button" onClick={() => onOpenTimeline?.()} aria-label={tr("时光机")} title={tr("时光机")}>
                <TimeMachine size={16.5} strokeWidth={1.9} />
              </button>
            </div>
          }
        />

        <div className="flex items-center gap-1.5">
          <div className="u5-search u5-search-raised min-w-0 flex-1">
            <Search size={15} className="shrink-0" />
            <input
                type="search"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder={tr("搜索设备 / IP / MAC")}
            />
          </div>

          {(
            [
              { id: "2.4g", label: "2.4G", count: counts.g24 },
              { id: "managed", label: tr("已管控"), count: counts.managed },
            ] as const
          ).map((chip) => {
            const active = scope === chip.id;
            return (
              <button
                key={chip.id}
                type="button"
                aria-pressed={active}
                onClick={() => setScope(active ? "all" : chip.id)}
                className={`inline-flex h-[var(--u5-ctrl-h)] shrink-0 items-center gap-1 rounded-[var(--u5-r-ctrl)] border px-2.5 text-[length:var(--u5-fs-sm)] whitespace-nowrap transition ${
                  active
                    ? "border-[var(--u5-blue)] bg-[var(--u5-selected)] font-medium text-[var(--u5-blue)]"
                    : "border-[var(--u5-border)] bg-[var(--u5-surface)] font-medium text-[var(--u5-ink-2)] active:bg-[var(--u5-hover)]"
                }`}
              >
                <span>{chip.label}</span>
                <span className="u5-mono text-[length:var(--u5-fs-xs)] opacity-75">{chip.count}</span>
              </button>
            );
          })}
        </div>

        <OutlineSeg<ClientScope>
          ariaLabel={tr("终端筛选")}
          value={scope}
          onChange={setScope}
          options={[
            { id: "all", label: tr("全部 ({0})", counts.all) },
            { id: "online", label: tr("在线 ({0})", counts.online) },
            { id: "5g", label: `5G (${counts.g5})` },
            { id: "wired", label: tr("有线 ({0})", counts.wired) },
          ]}
        />
      </div>

      <div className="hidden flex-wrap items-center justify-between gap-3 md:flex">
        <div className="flex flex-wrap items-center gap-2">
          <CapsuleSeg
            value={scope}
            onChange={setScope}
            options={[
              { id: "all", label: tr("全部 {0}", counts.all) },
              { id: "online", label: tr("在线 {0}", counts.online) },
              { id: "5g", label: `5G ${counts.g5}` },
              { id: "2.4g", label: `2.4G ${counts.g24}` },
              { id: "wired", label: tr("有线 {0}", counts.wired) },
              { id: "managed", label: tr("已管控 {0}", counts.managed) },
            ]}
          />

          <div className="u5-search w-[240px]">
            <Search size={13.5} />
            <input
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={tr("搜索设备名称 / IP / MAC")}
            />
          </div>
        </div>

        <div className="u5-mono flex items-center gap-4 text-[length:var(--u5-fs-sm)] text-[var(--u5-ink-2)]">
          <span>
            {tr("全网上行")}{" "}<strong className="font-medium text-[var(--rate-up)]">{fmtCompactRate(snap.router.wan1UpMbps)}</strong>
          </span>
          <span>
            {tr("全网下行")}{" "}<strong className="font-medium text-[var(--rate-down)]">{fmtCompactRate(snap.router.wan1DownMbps)}</strong>
          </span>
        </div>
      </div>

      {!compact && (
        <div className="overflow-x-auto">
          <table className="u5-tbl w-full table-fixed">
            <colgroup>
              <col style={{ width: "30%" }} />
              <col style={{ width: "12%" }} />
              <col style={{ width: "16%" }} />
              <col style={{ width: "10%" }} />
              <col style={{ width: "9%" }} />
              <col style={{ width: "13%" }} />
              <col style={{ width: "10%" }} />
            </colgroup>
            <thead>
              <tr>
                <SortableHeaderCell sortKey="name" label={tr("终端设备")} sort={sort} onSort={handleSortColumn} />
                <SortableHeaderCell sortKey="ip" label={tr("IP 地址")} sort={sort} onSort={handleSortColumn} />
                <SortableHeaderCell sortKey="uplink" label={tr("接入上联")} sort={sort} onSort={handleSortColumn} />
                <SortableHeaderCell sortKey="signal" label={tr("信号体验")} sort={sort} onSort={handleSortColumn} />
                <SortableHeaderCell sortKey="policy" label={tr("代理出口")} sort={sort} onSort={handleSortColumn} />
                <SortableHeaderCell sortKey="rate" label={tr("实时速率")} sort={sort} onSort={handleSortColumn} />
                <SortableHeaderCell sortKey="traffic" label={tr("累计流量")} sort={sort} align="right" onSort={handleSortColumn} />
              </tr>
            </thead>
            <tbody>
              {filtered.map((c) => (
                <ClientTableRow
                  key={c.id}
                  client={c}
                  apNodes={snap.apNodes}
                  isSelected={c.id === selectedClientId}
                  isPaused={isClientPaused(c)}
                  onSelect={() => onSelectClient(c.id)}
                />
              ))}
            </tbody>
          </table>
        </div>
      )}

      {compact &&
        (filtered.length === 0 ? (
          <section className="u5-m-card px-4 py-12 text-center text-[length:var(--u5-fs-base)] text-[var(--u5-ink-3)]">
            {tr("暂无匹配终端")}
          </section>
        ) : (
          <div className="flex flex-col gap-4">
            {onlineRows.length > 0 && (
              <section className="flex flex-col gap-2">
                <h2 className="px-1 text-[length:var(--u5-fs-sm)] font-medium text-[var(--u5-ink-3)]">{tr("在线")}</h2>
                <div className="u5-m-card divide-y divide-[var(--u5-hairline)]">
                  {onlineRows.map((c) => (
                    <ClientMobileRow
                      key={c.id}
                      client={c}
                      apNodes={snap.apNodes}
                      isPaused={isClientPaused(c)}
                      onSelect={() => onSelectClient(c.id)}
                    />
                  ))}
                </div>
              </section>
            )}
            {offlineRows.length > 0 && (
              <section className="flex flex-col gap-2">
                <h2 className="px-1 text-[length:var(--u5-fs-sm)] font-medium text-[var(--u5-ink-3)]">{tr("离线")}</h2>
                <div className="u5-m-card divide-y divide-[var(--u5-hairline)]">
                  {offlineRows.map((c) => (
                    <ClientMobileRow
                      key={c.id}
                      client={c}
                      apNodes={snap.apNodes}
                      isPaused={isClientPaused(c)}
                      onSelect={() => onSelectClient(c.id)}
                    />
                  ))}
                </div>
              </section>
            )}
          </div>
        ))}
    </div>
  );
}
