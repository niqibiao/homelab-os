import type { ApRadioNode, ClientDevice } from "../../types/network.ts";

export type ClientSortKey = "name" | "ip" | "uplink" | "signal" | "policy" | "rate" | "traffic";
export type ClientSortDir = "asc" | "desc";

export interface ClientSortState {
  key: ClientSortKey;
  dir: ClientSortDir;
}

export const DEFAULT_CLIENT_SORT: ClientSortState = {
  key: "traffic",
  dir: "desc",
};

export function defaultSortDir(key: ClientSortKey): ClientSortDir {
  return key === "signal" || key === "rate" || key === "traffic" ? "desc" : "asc";
}

export function toggleClientSort(cur: ClientSortState, nextKey: ClientSortKey): ClientSortState {
  if (cur.key === nextKey) {
    return { key: nextKey, dir: cur.dir === "asc" ? "desc" : "asc" };
  }
  return { key: nextKey, dir: defaultSortDir(nextKey) };
}

function ipv4Number(ip?: string): number | null {
  const s = (ip ?? "").trim();
  const parts = s.split(".");
  if (parts.length !== 4) return null;
  let val = 0;
  for (const part of parts) {
    if (!/^\d{1,3}$/.test(part)) return null;
    const n = Number(part);
    if (n < 0 || n > 255) return null;
    val = (val * 256) + n;
  }
  return val;
}

function uplinkSortValue(c: ClientDevice, apNodes: ApRadioNode[]): string | null {
  const label =
    c.uplinkLabel ||
    (c.uplinkNodeId ? apNodes.find((a) => a.id === c.uplinkNodeId)?.name || c.uplinkNodeId : "");
  const parts = [label, c.ssid || "", c.band || ""].map((x) => x.trim()).filter(Boolean);
  return parts.length > 0 ? parts.join(" ").toLowerCase() : null;
}

function signalSortValue(c: ClientDevice): number | null {
  if (!c.online) return null;
  if (c.band === "wired") return 0; // Wired ranks strongest above negative Wi-Fi dBm.
  if (typeof c.signalDbm === "number" && Number.isFinite(c.signalDbm) && c.signalDbm < 0) {
    return c.signalDbm;
  }
  return null;
}

function rateSortValue(c: ClientDevice): number | null {
  if (!c.online) return null;
  const hasRx = typeof c.rxMbps === "number" && Number.isFinite(c.rxMbps);
  const hasTx = typeof c.txMbps === "number" && Number.isFinite(c.txMbps);
  if (!hasRx && !hasTx) return null;
  return (hasRx ? c.rxMbps! : 0) + (hasTx ? c.txMbps! : 0);
}

function trafficSortValue(c: ClientDevice): number | null {
  const hasRx = typeof c.totalRxGb === "number" && Number.isFinite(c.totalRxGb);
  const hasTx = typeof c.totalTxGb === "number" && Number.isFinite(c.totalTxGb);
  if (!hasRx && !hasTx) return null;
  const total = (hasRx ? c.totalRxGb! : 0) + (hasTx ? c.totalTxGb! : 0);
  return total > 0.0005 ? total : null;
}

function compareNullable<T extends string | number>(a: T | null, b: T | null, dir: ClientSortDir): number {
  if (a === null && b === null) return 0;
  if (a === null) return 1; // Always pin missing / dash values at the bottom regardless of sort direction.
  if (b === null) return -1;
  const cmp =
    typeof a === "string" && typeof b === "string"
      ? a.localeCompare(b, "zh-CN")
      : (a as number) - (b as number);
  return dir === "asc" ? cmp : -cmp;
}

export function sortClients(
  list: ClientDevice[],
  sort: ClientSortState,
  apNodes: ApRadioNode[]
): ClientDevice[] {
  return [...list].sort((a, b) => {
    if (a.online !== b.online) return a.online ? -1 : 1;
    let cmp: number;
    switch (sort.key) {
      case "name":
        cmp = compareNullable(
          (a.alias || a.name).trim() || null,
          (b.alias || b.name).trim() || null,
          sort.dir
        );
        break;
      case "ip":
        cmp = compareNullable(ipv4Number(a.ip), ipv4Number(b.ip), sort.dir);
        break;
      case "uplink":
        cmp = compareNullable(uplinkSortValue(a, apNodes), uplinkSortValue(b, apNodes), sort.dir);
        break;
      case "signal":
        cmp = compareNullable(signalSortValue(a), signalSortValue(b), sort.dir);
        break;
      case "policy":
        cmp = compareNullable(a.policy || null, b.policy || null, sort.dir);
        break;
      case "rate":
        cmp = compareNullable(rateSortValue(a), rateSortValue(b), sort.dir);
        break;
      case "traffic":
      default:
        cmp = compareNullable(trafficSortValue(a), trafficSortValue(b), sort.dir);
        break;
    }
    if (cmp !== 0) return cmp;
    const nameTie = (a.alias || a.name).localeCompare(b.alias || b.name, "zh-CN");
    if (nameTie !== 0) return nameTie;
    return compareNullable(ipv4Number(a.ip), ipv4Number(b.ip), "asc");
  });
}
