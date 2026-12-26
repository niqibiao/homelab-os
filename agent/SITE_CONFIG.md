# Site Configuration (`site.json`)

`homelab-agent` separates deployment-specific topology (IPs, domains, AP hardware, storage mounts, room labels, probe targets) from source code. At startup, the agent reads `<DataDir>/site.json`.

A synthetic template is provided in [site.example.json](site.example.json). Real site files MUST stay outside git and remain readable only by root (`chmod 600`).

---

## Configuration Schema

### 1. Host & Network Identity

| Field | Type | Description |
| --- | --- | --- |
| `hostName` | `string` | Display hardware/host name shown in telemetry (fallback: OS hostname / `"HomeLab Gateway"`). |
| `routerLabel` | `string` | Label for router-owned IPs in client/traffic views (default: `"主路由本机"`). |
| `gatewayIp` | `string` | Primary LAN gateway IPv4 address (e.g. `192.0.2.1`). Also added to `allowedHosts` and used for rescue listener binding. |
| `lanSubnet` | `string` | LAN CIDR block (e.g. `192.0.2.0/24`). Controls LAN trust scope, static DHCP validation, port-forward target validation, and WoL directed broadcast. |
| `modemIp` | `string` | Optional upstream optical modem management IP. |
| `rescuePort` | `int` | TLS port for the LAN-only rescue endpoint (default: `4443`, valid range `1..65535`). |

### 2. Host & Domain Policies

| Field | Type | Description |
| --- | --- | --- |
| `allowedHosts` | `string[]` | Hostnames/IPs permitted in HTTP `Host` / `Origin` checks (anti-DNS-rebinding). Loopback (`127.0.0.1`, `localhost`, `::1`) is always allowed. |
| `speedHosts` | `string[]` | Dedicated speedtest virtual hosts (automatically included in `allowedHosts`). |
| `publicSpeedHost` | `bool` | Allow unauthenticated access on `speedHosts` (default: `false`; requires normal authentication unless explicitly enabled). |
| `privateDomains` | `string[]` | Internal/private root domains excluded from external DNS/analytics classification. |
| `protectedDomains` | `string[]` | Domains protected against accidental local DNS rewrites (`homeassistant.local`, `localhost`, `local`, plus `allowedHosts` and `speedHosts` are always included). |

### 3. Wireless Infrastructure (`apNodes`, `infraMacs`, `infraMacMasks`)

- `apNodes[]`: Managed APs and Mesh satellites.
  - `id`, `name`, `model`, `ip`, `mac`, `isMesh`, `location`
  - `sshHost`, `sshPort`, `sshUser`, `sshKeyPath`, `firmware`: SSH coordinates used for radio telemetry on the primary AP. `sshPort` defaults to `22` (validated in `1..65535`); `sshKeyPath` must be an absolute path without `..`, whitespace, control characters, or a leading `-`. `firmware` supports `auto` (default), `openwrt` (`trafficd`/`iwinfo`), and `asuswrt` (read-only Broadcom `wl`, `dnsmasq.leases`, `dhcp_staticlist`, `custom_clientlist`, `/tmp/clientlist.json`, and `/jffs/nmp_cl_json.js`). When `<DataDir>/ssh/known_hosts` is pre-populated, `StrictHostKeyChecking=yes` is enforced. Without `sshKeyPath` the AP is not polled.
  - `radioMacPrefix`: Lowercase substring identifying BSSIDs belonging to this AP.
  - `uplinkNode`, `uplinkBand`, `uplinkSsid`: Topology edge metadata.
  - `radios[]`: Maps wireless interface names (`ifname` exact match or `ifnamePrefix` prefix match) to `uplinkNode`, `band` (`5g` / `2.4g` / `iot`), and `ssid`.
- `infraMacs[]`: Additional infrastructure device MACs excluded from regular client controls.
- `infraMacMasks[][2]`: `[mask, expected]` 6-byte MAC bitmask pairs identifying multi-BSSID AP radios.

### 4. Floorplan Room Presence (`roomPresence`)

Map of keyword/area name to `{ "roomId", "roomName", "order" }`. Longer keys are matched before shorter substrings when mapping Home Assistant entities to floorplan rooms.

### 5. Shared Storage Switch & File Browser Roots (`enableSharedStorage`, `driveRoots`)

Shared storage endpoints (`/api/v1/files/*`, `/api/v1/system/samba-shares`, `/api/v1/system/hd-idle`, `/api/v1/tools/storage/wake`, and `/api/v1/tools/storage/samba`) are disabled by default (`enableSharedStorage: false`). When disabled, requests return `HTTP 404 Not Found` even for authenticated admin sessions.

`driveRoots` is the array of storage volumes exposed to the Drive API (`/api/v1/files/*`) and Samba path validation when `enableSharedStorage` is explicitly set to `true`:

| Field | Type | Description |
| --- | --- | --- |
| `key` | `string` | Stable root ID (e.g. `nvme`, `sata`). |
| `label` | `string` | Primary UI display title. |
| `subtitle` | `string` | Secondary UI description. |
| `path` | `string` | Absolute mount path (e.g. `/mnt/nvme-docker`). |
| `filesystem` | `string` | Filesystem hint (`ext4`, `exfat`, `vfat`, etc.; `exfat`/`vfat` triggers case-insensitive rename conflict checks). |
| `requireMount` | `bool` | When `true`, writes refuse to proceed unless `path` is actively mounted. |

When `driveRoots` is omitted, Drive defaults to an empty root list (fail-closed) rather than hardcoding host mount points.

### 6. Storage Mounts & Router Data Directory (`storageMounts`)

| Field | Type | Description |
| --- | --- | --- |
| `primaryMount` | `string` | Primary application/Docker volume mount point (e.g. `/mnt/nvme-docker`). Used for mount readiness checks, Samba allowlist (subdirectories only, excluding `apps`/`caddy`/`docker`/`homelab`), and storage telemetry. |
| `secondaryMount` | `string` | Secondary bulk/HDD volume mount point (e.g. `/mnt/sata-data`). Never stat'd for symlink checks during Samba validation to avoid waking spun-down disks. |
| `overlayMount` | `string` | Router system overlay mount (e.g. `/overlay`). |
| `primaryBlockDev`, `secondaryBlockDev`, `overlayBlockDev` | `string` | Block device paths for I/O and disk health telemetry. |
| `primaryFs`, `secondaryFs`, `overlayFs` | `string` | Filesystem labels for display. |
| `primaryLabel`, `secondaryLabel`, `overlayLabel` | `string` | Human-readable volume titles. |
| `primaryRole`, `secondaryRole`, `overlayRole` | `string` | Short role descriptions. |
| `routerDataDir` | `string` | Canonical persistent data directory passed via `-data` on the installed router (e.g. `/mnt/nvme-docker/apps/hl-home`). |

### 7. Home Assistant & Probes

| Field | Type | Description |
| --- | --- | --- |
| `haRecorderDb` | `string` | Path to Home Assistant SQLite recorder database (read-only). |
| `haStorageDir` | `string` | Path to Home Assistant `.storage` directory (read-only). |
| `probeTargets.localUrl` | `string` | Local gateway URL/host:port probed by guardian. |
| `probeTargets.externalHost` | `string` | Domain resolved through `localDns` during guardian verification. |
| `probeTargets.extraTcp` | `string[]` | Extra `host:port` TCP targets probed by guardian. |
| `probeTargets.localDns` | `string` | Local DNS server address for guardian resolution checks (default `127.0.0.1:53`). |
| `probeTargets.pingHosts` | `string[]` | Public IP addresses pinged to tell whether the line is up, the first one also gives the WAN latency. Names and LAN addresses are ignored; `1.1.1.1` and `8.8.8.8` are asked when these stay silent (shorthand array form `["198.51.100.53"]` is also accepted). |
| `probeTargets.proxyGroups` | `string[]` | Mihomo groups tried in order to measure proxied targets (default `["GLOBAL"]`). |
| `probeTargets.targetProxyGroups` | `object` | Optional per-target map of probe target ID (e.g. `"google"`, `"github"`) to preferred Mihomo groups; falls back to `probeTargets.proxyGroups` when unset or missing. |
| `speedNodeLabel` | `string` | Display label for WAN speedtest node (default `"外网测速节点"`). |

### 8. Speed Test & Proxy View (`speedTest`, `proxyView`)

All optional. Without them the agent picks a nearby server and the UI lists every group the same way.

| Field | Type | Description |
| --- | --- | --- |
| `speedTest.serverId` | `string` | Preferred Speedtest server ID. Empty means automatic. |
| `speedTest.preferredRegions` | `string[]` | City or region words, in any language, preferred when the first server fails. |
| `speedTest.proxyGroup` | `string` | Mihomo selector the proxy speed test runs through. |
| `proxyView.expandedGroups` | `string[]` | Groups opened by default. |
| `proxyView.hiddenGroups` | `string[]` | Helper groups folded away from the main list. |
| `proxyView.nodeProviders` | `object` | Word in a node name mapped to the hosting provider shown next to it. |

### 9. Containers Switch & Metadata (`enableContainers`, `containers`)

Container management and inspection endpoints (`/api/v1/docker/*`, `/api/v1/containers/*`, `/api/v1/tools/docker/*`, and `/api/v1/tools/caddy/routes`), `dockerd` control via `/api/v1/service`, and background local Docker socket polling are disabled by default (`enableContainers: false`). When disabled, those endpoints return `HTTP 404 Not Found` even for authenticated admin sessions.

`containers` maps a container name to `{ "role", "webUrl" }`: a short description and the address its "open" button uses when `enableContainers` is explicitly set to `true`.

### 10. Rescue Interface (`escapeInterface`)

A physical LAN port, such as `eth5`, that device policies never restrict, so a wired computer there can always reach the console. Leave empty when you have no spare port.

### 11. Exit Autopilot (`autopilot`)

Off until both lists are filled in. It only switches Mihomo selectors that you name here.

- `hosts[]`: one per exit server. `groupName` is a selector holding that server's protocols, `tier` is `core` or `bulk`. Each `protocols[]` entry names the proxy (`nodeName`), a group containing only that proxy (`probeGroup`), and the local listener bound to that group (`port`).
- `lanes[]`: one per selector to manage. `priorityHosts` lists host groups in order of preference. `allowPublic` permits an entry that is not a managed host, `syncWithCore` follows the `core` lane, and `pinnedHost` keeps the lane on one host once it is there.

### 12. Single-Arm Discovery & External Integrations (`lanDiscovery`, `knownHosts`, `publicIp`, `tailscaleRouters`)

All optional. Used when deploying `homelab-agent` on a non-DHCP single-arm side-router or virtual gateway.

| Field | Type | Description |
| --- | --- | --- |
| `lanDiscovery.enabled` | `bool` | Enable periodic lightweight neighbor discovery across `lanSubnet` (default `false`). Only hosts with a valid non-zero MAC actually present in the kernel neighbor table (and not `FAILED`/`INCOMPLETE`) are reported online. |
| `lanDiscovery.intervalSec` | `int` | Sweep interval in seconds (default `180`, clamped to `60..3600`). |
| `knownHosts[]` | `object[]` | Static hostname hints `{ "mac", "ip", "name", "role" }` merged behind saved device aliases and before `/etc/ethers`, `/etc/hosts`, `dhcp.leases`, and short-timeout PTR lookups. Offline entries are never fabricated as online. |
| `publicIp.commandPath` | `string` | Optional absolute path to a local executable that prints the real public egress IPv4 on stdout (executed directly without a shell). Must be a regular executable file with no whitespace or `..`. |
| `publicIp.cacheMinutes` | `int` | Cache TTL for the discovered public IP (default and minimum `15`). Results failing public unicast validation are discarded before ASN/ISP lookup. |
| `publicIp.timeoutSec` | `int` | Hard timeout in seconds for executing `publicIp.commandPath` (default `12`, clamped to `3..30`). |
| `tailscaleRouters[]` | `object[]` | External LAN hosts acting as Tailscale subnet routers (`{ "name", "ip", "tailscaleIp", "role", "probePort" }`). When `tailscaled` is not installed locally, the agent probes these LAN hosts (TCP `probePort` or ICMP) and aggregates live availability. |

### 13. Physical Cascade Topology (`topologyLayout`)

Optional layout declaration for sites where the console runs on a single-arm or virtualized side gateway behind a physical upstream router, cascaded switches, or virtualization hosts. All real hostnames, IPs, and MACs stay in the private `site.json` (`0600`) outside git.

| Field | Type | Description |
| --- | --- | --- |
| `opticalModem` | `object` | Optional upstream bridge/optical modem `{ "id", "name", "model", "ip", "mac", "probePort", "uplinkLabel", "downlinkPortLabel" }` rendered between `Internet (WAN)` and `primaryRouter`. Reachability is probed asynchronously (TCP `probePort`, default `80`, hard timeout `1.5s`, ICMP fallback) and cached so telemetry stays non-blocking; `online` is never hardcoded. |
| `primaryRouter` | `object` | Physical upstream root router `{ "id", "apNodeId", "name", "model", "ip", "mac", "role", "uplink" }`. When set, the topology renders `Internet (WAN) -> primaryRouter` as the root rather than placing the virtual side gateway upstream. Its MAC is automatically treated as infrastructure. |
| `switches[]` | `object[]` | Ordered or linked Ethernet switches `{ "id", "name", "model", "ip", "mac", "uplink", "uplinkPortLabel" }`. When `mac` is set, the backend tracks the switch's current live online IP from the L2 neighbor/client table and falls back to the configured `ip` when offline. Explicit `model` always takes precedence over discovered OUI vendor strings. Valid switch MACs are registered as infrastructure and deduplicated from regular endpoint buckets. |
| `virtualizationHosts[]` | `object[]` | Hypervisor enclosures `{ "id", "name", "model", "ip", "mac", "uplink", "uplinkPortLabel", "members": [...] }`. Each member entry `{ "name", "ip", "mac", "role", "selfGateway" }` maps a VM/container into the host's cluster pod; `selfGateway: true` pins the current console gateway with live `sys.lanIp` and throughput rates. |
| `wiredAttachments[]` | `object[]` | Explicit wired port pins `{ "mac", "ip", "name", "uplink", "portLabel" }` (for example, pinning a device directly to `primaryRouter` with `portLabel: "1GbE"`). |
| `defaultWiredUplink` | `string` | Fallback uplink node ID for newly discovered wired devices not matched by `wiredAttachments` (typically the leaf access switch ID), ensuring unknown online hosts are never dropped. |

Example (synthetic RFC 5737 addresses):

```json
"topologyLayout": {
  "opticalModem": { "id": "optical-modem", "name": "Optical-Modem", "model": "ONT-Bridge", "ip": "198.51.100.1", "mac": "02:00:00:00:01:00", "probePort": 80, "downlinkPortLabel": "1GbE PPPoE" },
  "primaryRouter": { "id": "primary-router", "apNodeId": "ap-main", "name": "Primary-Router", "ip": "192.0.2.1", "mac": "02:00:00:00:01:01" },
  "switches": [
    { "id": "sw-1", "name": "Switch-L1", "model": "Switch-2008", "ip": "192.0.2.2", "mac": "02:00:00:00:01:10", "uplink": "primary-router", "uplinkPortLabel": "1GbE" },
    { "id": "sw-2", "name": "Switch-L2", "model": "Switch-106", "ip": "192.0.2.3", "mac": "02:00:00:00:01:11", "uplink": "sw-1" }
  ],
  "virtualizationHosts": [
    {
      "id": "hv-1",
      "name": "Hypervisor-1",
      "ip": "192.0.2.30",
      "mac": "02:00:00:00:01:20",
      "uplink": "sw-2",
      "members": [
        { "name": "Side-Gateway", "ip": "192.0.2.102", "mac": "02:00:00:00:01:99", "selfGateway": true },
        { "name": "App-Host", "ip": "192.0.2.40", "mac": "02:00:00:00:01:40", "role": "server" }
      ]
    }
  ],
  "wiredAttachments": [
    { "ip": "192.0.2.50", "mac": "02:00:00:00:03:50", "uplink": "primary-router", "portLabel": "1GbE" }
  ],
  "defaultWiredUplink": "sw-2"
}
```

---

## Fail-Closed Semantics

### Missing `site.json`

When `<DataDir>/site.json` does not exist:

1. `config.Load` logs a warning and returns `config.Default()`.
2. `ContainsLANIP` trusts **only** loopback (`127.0.0.0/8`, `::1/128`) and Tailscale CGNAT (`100.64.0.0/10`) — never wildcard RFC 1918 subnets.
3. `IsLANHostIP` returns `false` (blocking port-forward/static-DHCP LAN targets until `lanSubnet` is configured).
4. `IsAllowedHost` allows **only** loopback (`127.0.0.1`, `localhost`, `::1`) to prevent DNS rebinding.
5. `enableSharedStorage` defaults to `false` (all shared storage, Samba share, and HDD spin-down/wake routes return `HTTP 404`). `drive.RootsFromSite` returns an empty slice, and `validateSambaPath` rejects all paths until `storageMounts` or `driveRoots` is configured.
6. `enableContainers` defaults to `false` (all Docker/container and Caddy route-inspection endpoints return `HTTP 404`, `dockerd` control is rejected, and background Docker socket polling is disabled).
7. **Router protection stays active**: in `prepareRouter`, if `site.json` is missing or omits `storageMounts.routerDataDir` on an installed router (detected via `HOMELAB_ROUTER_MODE=1`, `/etc/openwrt_release`, or `-data` matching `/etc/init.d/homelab-agent`), the agent binds `routerDataDir` to `-data` and emits a loud `WARN` log so cgroup limits, guardian recovery, and policy6 enforcement never silently turn off.

### Corrupt `site.json`

When `<DataDir>/site.json` exists on disk but fails to read or parse as JSON:

1. `config.Load` logs the parse/read error and returns `config.Default()` with `Corrupt = true` and `CorruptReason` populated.
2. `ContainsLANIP` and `IsLANHostIP` return `false` for all addresses (including loopback/Tailscale).
3. `IsAllowedHost` restricts access strictly to loopback (`127.0.0.1`, `localhost`, `::1`).
4. Fix the JSON syntax error (validate with `jq . <DataDir>/site.json`) and restart `homelab-agent`.

---

## Authentication (`auth.json`)

The first installation asks for a password. By hand, on the gateway: `printf %s "$PASSWORD" | homelab-agent --init-auth -out <DataDir>/auth.json`. Until it exists, or if it is damaged, the console stays locked. To turn authentication off on purpose, write `{"enabled": false}`. A file damaged while the agent runs keeps the last good login, or locks the console if authentication was off.

To reset a lost password, run `--init-auth` again. It writes a new file: everybody is signed out, trusted devices and custom session times are gone and have to be added again, and Caddy needs the new secret. Copy `proxySecretHex` to `HL_PROXY_SECRET` in `.env`, then run `docker compose up -d --force-recreate caddy-tls`.

## Hardware Limits

- WAN telemetry reads `network.interface.wan` from netifd. It uses `device` for port counters and `l3_device` for routed traffic and address tracking. LAN remains `br-lan`. The chassis drawing shows `eth0` to `eth5`.
- Usage and SMART views expect the `driveRoots` keys `nvme` and `sata`.
- Daily totals and schedules use Beijing time (UTC+8).

---

## Deployment Checklist

1. Copy the template to the router's persistent data directory (matching `-data` in `/etc/init.d/homelab-agent`):
   ```sh
   cp site.example.json /path/to/dataDir/site.json
   chmod 600 /path/to/dataDir/site.json
   chown root:root /path/to/dataDir/site.json
   ```
2. Edit `/path/to/dataDir/site.json` with your real deployment values:
   - `gatewayIp`, `lanSubnet`, `allowedHosts`, `speedHosts`, `privateDomains`, `protectedDomains`
   - `apNodes`, `infraMacs`, `infraMacMasks`, `roomPresence`
   - `driveRoots` and `storageMounts` (including `primaryMount`, `secondaryMount`, and `routerDataDir`)
   - `haRecorderDb`, `haStorageDir`, `probeTargets`, `speedNodeLabel`
3. Verify JSON validity before starting:
   ```sh
   jsonfilter -i /path/to/dataDir/site.json -e '@.storageMounts.routerDataDir'
   ```
4. Confirm `/etc/init.d/homelab-agent` passes `-data` equal to `storageMounts.routerDataDir`. For `homelab-guardian`, either set `HOMELAB_DATA_DIR=/path/to/dataDir` in `/etc/init.d/homelab-guardian` or ensure `/etc/init.d/homelab-agent` specifies `-data` so guardian can auto-discover `site.json`.
5. Restart services and verify protection is active:
   ```sh
   /etc/init.d/homelab-guardian restart
   /etc/init.d/homelab-agent restart
   curl -fsS http://127.0.0.1:4180/api/v1/health
   cat /proc/$(pidof homelab-agent)/cgroup
   ```
6. Ensure `site.json` is listed in `.gitignore` and never committed to git.
