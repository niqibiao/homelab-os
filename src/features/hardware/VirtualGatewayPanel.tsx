import { tr } from "../../i18n/index.ts";
import type { EthernetPort, NetworkSnapshot } from "../../types/network";
import { IconCpu as Cpu, IconNetwork as Network } from "../../components/v5/KubaiIcons";
import { PortSocketSvg } from "../../components/v5/UniFiPrimitives";

export function VirtualGatewayPanel({
  snap,
  ports,
  activePort,
  onSelectPort,
}: {
  snap: NetworkSnapshot;
  ports: EthernetPort[];
  activePort: EthernetPort | undefined;
  onSelectPort: (id: string) => void;
}) {
  const hvLabel = snap.router.hypervisor || "VM";
  const upCount = ports.filter((p) => p.status !== "down").length;
  const colsClass =
    ports.length <= 1
      ? "grid-cols-1"
      : ports.length === 2
        ? "grid-cols-2"
        : ports.length === 3
          ? "grid-cols-3"
          : "grid-cols-2 sm:grid-cols-4";

  return (
    <div className="flex flex-col gap-3 rounded-[var(--u5-r-panel)] border border-[var(--u5-hairline)] bg-[var(--u5-subtle)]/45 p-4">
      <div className="flex items-start justify-between gap-3">
        <div className="flex min-w-0 items-center gap-3">
          <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-[var(--u5-r-ctrl)] bg-[var(--u5-selected)] text-[var(--u5-blue)]">
            <Cpu size={20} strokeWidth={1.8} />
          </span>
          <div className="min-w-0">
            <div className="flex flex-wrap items-center gap-2">
              <span className="truncate text-[length:var(--u5-fs-md)] font-semibold text-[var(--u5-ink)]">
                {snap.router.model}
              </span>
              <span className="u5-badge bg-[var(--u5-selected)] text-[var(--u5-blue)]">{hvLabel}</span>
            </div>
            <div className="u5-mono mt-0.5 truncate text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
              {snap.router.platformModel || tr("虚拟化平台")}
            </div>
          </div>
        </div>
        <span className="u5-mono shrink-0 text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
          {snap.router.cpuCount ? `${snap.router.cpuCount} vCPU` : "—"}
        </span>
      </div>

      <div className="flex flex-col gap-2 border-t border-[var(--u5-hairline)] pt-3">
        <div className="flex items-center justify-between text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
          <span className="inline-flex items-center gap-1.5 font-medium text-[var(--u5-ink-2)]">
            <Network size={13} />
            {tr("虚拟网口")}
          </span>
          <span className="u5-mono">{tr("{0}/{1} 口在线", upCount, ports.length)}</span>
        </div>

        <div className={`grid gap-2 ${colsClass}`} role="group" aria-label={tr("虚拟网口")}>
          {ports.map((p) => {
            const isSelected = activePort?.id === p.id;
            const up = p.status !== "down";
            const linkLabel = up
              ? p.virtual
                ? "VirtIO"
                : p.status === "up-2.5g"
                  ? "2.5G"
                  : p.speedMbps > 0
                    ? `${p.speedMbps}M`
                    : tr("虚拟高速")
              : tr("未连接");
            return (
              <button
                key={p.id}
                type="button"
                onClick={() => onSelectPort(p.id)}
                aria-pressed={isSelected}
                className={`flex min-h-[64px] items-center justify-between gap-3 rounded-[var(--u5-r-ctrl)] border px-3 py-2 text-left transition ${
                  isSelected
                    ? "border-[var(--u5-blue)]/40 bg-[var(--u5-selected)]"
                    : "border-[var(--u5-hairline)] bg-[var(--u5-surface)] hover:bg-[var(--u5-hover)]"
                }`}
              >
                <div className="flex min-w-0 items-center gap-2.5">
                  <PortSocketSvg up={up} speedMbps={p.speedMbps || (up ? 1000 : 0)} selected={isSelected} />
                  <div className="min-w-0">
                    <div
                      className={`u5-mono text-[length:var(--u5-fs-sm)] font-semibold uppercase ${
                        isSelected ? "text-[var(--u5-blue)]" : up ? "text-[var(--u5-ink)]" : "text-[var(--u5-ink-3)]"
                      }`}
                    >
                      {p.id}
                    </div>
                    <div className="truncate text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">
                      {p.singleArm ? tr("单臂 WAN+LAN") : p.role}
                    </div>
                  </div>
                </div>
                <span
                  className={`u5-mono shrink-0 text-[length:var(--u5-fs-xs)] font-medium ${
                    up ? "text-[var(--u5-ok)]" : "text-[var(--u5-ink-3)]"
                  }`}
                >
                  {linkLabel}
                </span>
              </button>
            );
          })}
        </div>
      </div>
    </div>
  );
}
