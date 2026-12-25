# 安全加固与单臂旁路由适配说明

本文档记录本 Fork 相对上游 `imetn/homelab-os` 的单臂旁路由适配点、源码安全加固边界以及主机运行层收口基线。所有示例地址均使用 RFC 5737 测试网段（`192.0.2.0/24`、`198.51.100.0/24`、`203.0.113.0/24`），不包含真实私网拓扑、设备 MAC、公网地址或凭据。

## 一、单臂旁路由适配范围

| 模块 | 适配行为 | 关键文件 |
| --- | --- | --- |
| 动态 WAN 识别（PR #2） | 通过 OpenWrt `netifd`（`ubus call network.interface.wan status`）识别 `device` 与 `l3_device` 及接入协议，避免硬编码 `eth0`/`pppoe-wan`。 | `agent/internal/gateway/wan_status.go`、`agent/collect_ports.go` |
| 直连速率统计（PR #3） | 未安装或未经过代理内核时，保留 conntrack 直连终端实时速率统计。 | `agent/internal/gateway/direct.go`、`agent/internal/gateway/direct_conntrack.go` |
| 单臂 `lan` 回退与桥接端口解析 | 当 `wan` 接口不存在或未就绪时，仅在 `lan` 处于 `up` 且携带 IPv4 默认路由（`0.0.0.0/0`）时回退为逻辑 WAN，并从 `/sys/class/net/<dev>/brif` 解析底层物理网口。 | `agent/internal/gateway/wan_status.go`、`agent/internal/gateway/wan_addresses.go` |
| 虚拟网卡状态识别 | 针对 virtio 等 `operstate` 为 `unknown` 但 `carrier` 为 `1` 的虚拟网卡，按链路 `up` 统计。 | `agent/collect_ports.go` |
| 私网 WAN IP 外查与历史抑制 | 当识别到的 `wanIp` 属于私网、回环、链路本地、多播、未指定、CGNAT（`100.64.0.0/10`）或基准网段（`198.18.0.0/15`）时，禁止发往 `ipwho.is` / `rdap.apnic.net` 查询公网 ASN，亦不写入 `wan-addresses` 变更历史。 | `agent/internal/gateway/wan_status.go`、`agent/internal/gateway/wan_addresses.go`、`agent/telemetry.go` |
| 暴露面采集与单臂 DNAT 审计 | `CollectExposure` 复用 `ReadWANStatus` / 缓存的 `WANStatus`，消除单臂无 `network.interface.wan` 时的冗余 `ubus` 调用；在单臂 `lan` 回退模式下兼容审计 `src="lan"` 的 DNAT 转发规则。 | `agent/internal/gateway/exposure.go`、`agent/internal/gateway/env.go`、`agent/gateway_bridge.go` |
| 单臂局域网发现与多源主机名融合 | 可选 `lanDiscovery` 按周期执行限并发轻量探测预热内核邻居表，严格仅收录携带有效非零 MAC 且状态存活的真实主机，绝不伪造离线 `knownHosts`；主机名按「设备备注库 > `knownHosts` > 主路由客户端表（`custom_clientlist` / DHCP 静态与动态租约） > `/etc/ethers` & `/etc/hosts` > `dhcp.leases` > 异步短超时 PTR 缓存」融合。 | `agent/internal/config/site_discovery.go`、`agent/internal/gateway/lan_discovery.go`、`agent/collect_clients.go` |
| 通用 ASUSWRT / Broadcom `wl` 只读无线采集 | `apNodes[]` 新增 `sshPort`（`1..65535`，默认 `22`）、`sshKeyPath` 防注入校验与 `firmware`（`auto` / `openwrt` / `asuswrt`）；预置 `known_hosts` 后自动切换为 `StrictHostKeyChecking=yes`；单次短连接只读批量读取射频信道/噪声底/关联终端（5G / 2.4G / IoT）、DHCP 租约与客户端昵称/类型提示，仅合并实时在线无线终端，不伪造离线设备。 | `agent/internal/config/site.go`、`agent/internal/wireless/asuswrt.go`、`agent/collect_wireless.go` |
| 虚拟化硬件视图、公网出口 IP 与外部双活 Tailscale | 按 `/proc/stat` 动态输出 `cpuCores`，通过 DMI / hypervisor 识别虚拟网关并过滤 QEMU USB Tablet 噪音，标注 `virtio_net` 单臂网口；可选 `publicIp.commandPath` 无 shell 直接执行并强制 ≥15 分钟缓存与公网单播校验后才送 `wan_isp` 解析；可选 `tailscaleRouters` 在本机无 `tailscaled` 时按实测可达性聚合外部子网路由状态。 | `agent/internal/hardware/platform.go`、`agent/internal/hardware/hardware_io.go`、`agent/internal/gateway/public_ip.go`、`agent/internal/gateway/tailscale_external.go`、`src/features/hardware/VirtualGatewayPanel.tsx` |
| 配置驱动物理级联与虚拟化拓扑（`topologyLayout`） | 通过私有 `site.json` 声明可选 `primaryRouter`、`switches`、`virtualizationHosts`、`wiredAttachments` 与 `defaultWiredUplink`；仅基于真实邻居/无线在线状态投影，零离线伪造；交换机与主路由 MAC 自动归入基础设施去重，未显式指定插线位置的新有线设备默认落入 `defaultWiredUplink` 分支。 | `agent/internal/config/site_topology.go`、`agent/telemetry_topology.go`、`src/features/topology/topologyCascadeBuilder.ts`、`src/components/observe/MobileCascadeTopology.tsx` |

## 二、源码安全加固边界（10 项）

1. **系统备份接口二次验密、同源保护与审计（前后端同步）**：`/api/v1/system/backup` 由裸 `GET` 改为仅接受 `POST`（非 `POST` 返回 `405`），自动纳入 `securityMiddleware` 的 `Origin`/`Sec-Fetch-Site` 同源校验；拒绝免密白名单直通（返回 `403`）；启用 `auth.json` 时强制通过 `VerifyAdminPassword` 校验当前管理员密码（含失败限流与并发限制）并校验 `system.backup`/`router` 二次确认令牌（`428`）；无论成功、验密失败、确认缺失或执行失败均写入 `security`/`warn` 审计日志。前端 `SettingsV5.tsx` 改为弹窗组件 `SystemBackupAction.tsx` 走 `POST` 下载流。
2. **免密白名单分级鉴权 Step-Up**：`auth.Manager.Evaluate` 优先校验有效密码 Cookie（`method="cookie"`），使白名单设备在完成密码登录后可升级会话；`RequiresPasswordSession` 拦截免密白名单（`whitelist` / `whitelist_tailscale`）对 `POST /api/v1/system/crontab`、`POST /api/v1/system/backup`、`POST /api/v1/system/port-forwards`、`POST /api/v1/system/samba-shares`、`POST /api/v1/notify`、`POST /api/v1/notify/config` 及所有非 `GET`/`HEAD` 的 `/api/v1/files/*` 写接口的直接调用（返回 `403` 并记录安全审计）。
3. **文件浏览器数据根目录自挂载保护**：修复 `Root.dataRel()` 在 `MountPoint == DataDir` 时返回空串导致保护失效的边界问题；`inDataDir()` 与 `targetInDataDir()` 同时覆盖路径包含关系与 `EvalSymlinks` 真实路径；`RootsFromSite` 在根目录与 `DataDir` 互为包含时保留归属标记；`isProtectedSegment` 追加 `dist`、`ssh`、`audit`、`wan-addresses`、`config-snapshots` 兜底。
4. **设备断网管控与 IoT 安全域双栈管理端口集补齐**：`ctl_nft.go` 与 `zbf_apply.go` 共用去重排序后的 `defaultMgmtPorts(site)`（含 `22, 80, 443, 1080, 4180, rescuePort, 7890, 7891, 7892, 8080, 8443, 8444, 9090`）；`LimitIoTGateway` 升级为 IPv4/IPv6 双栈 `fib daddr type local meta l4proto { tcp, udp } th dport { ... } counter drop`；`reservedGatewayPorts` 补齐 `1080, 7890, 7891, 7892, 8443, 8444, 9090, 41641..41645`。
5. **回环转发头严格绑定 `X-HL-Proxy`**：`securityMiddlewareWithAuth` 与 `auth.Manager.Middleware` 在入口最前端调用 `SanitizeProxyHeaders`，当 TCP 直连对端为 `127.0.0.1` / `::1` 且未通过 `X-HL-Proxy` 常量时间校验时，立即剥离 `X-Forwarded-For` 与 `X-Forwarded-Proto`，确保下游 `httpx.ClientIP`、同源判断、限流桶与审计日志统一取真实回环地址。
6. **`publicSpeedHost` 默认闭锁与限流桶合并**：`site.json` 新增显式布尔字段 `publicSpeedHost`（默认 `false`），未显式开启时 `speed.*` / `speedHosts` 必须正常鉴权；`POST /api/v1/speedtest` 与 `GET /api/v1/speedtest/stream` 合并共用同一限流桶 Key（`wan-speedtest`）。
7. **Samba 路径符号链接与最长存在祖先校验**：`validateSambaPath(..., true)` 对主存储卷与所有次级存储卷统一执行 `EvalSymlinks` 校验；目标末级目录尚不存在时，逐级向上定位最长存在祖先目录执行 `EvalSymlinks` 并重新校验卷边界与受保护系统目录，消除 Fail-Open。
8. **代码卫生加固**：`collect_wireless.go` 使用 `-o HostKeyAlgorithms=+ssh-rsa` 并在 SSH `target` 前插入 `--` 选项终止符，`PrimaryAPSSHTarget()` 拒绝以 `-` 开头或含空白/控制字符的 `sshUser`/`sshHost`；`internal/mcp/tools.go` 新增 `SanitizeDeviceHostname` 剥离控制字符/Unicode 行分隔符并截断至 ≤63 个字符；`nikki_config.go` 在 trim 前拒绝全部 Unicode 控制字符及 `U+0085`/`U+2028`/`U+2029`，写入 YAML 标量统一使用 `strconv.Quote`。
9. **共享存储攻击面默认硬闭锁与全入口裁剪**：`site.json` 新增布尔字段 `enableSharedStorage`（默认 `false`）；未显式开启时，中间件前置门禁与处理器入口双重拦截 `/api/v1/files/*`、`/api/v1/system/samba-shares`、`/api/v1/system/hd-idle`、`/api/v1/tools/storage/wake` 与 `/api/v1/tools/storage/samba`，无论是否携带有效管理员 Cookie、Bearer Token 或白名单会话均统一返回 `HTTP 404 Not Found`；前端彻底摘除桌面主导航、移动端控制台、概览快捷跳转、`Cmd+K` 全局搜索及硬件存储深度面板中的 `samba`/`wake` 入口，访问 `/drive`（含子路径及历史 hash）直接回落至概览首页 `/`。
10. **容器服务攻击面默认硬闭锁、后台轮询停用与全入口裁剪**：`site.json` 新增布尔字段 `enableContainers`（默认 `false`）；未显式开启时，安全中间件前置门禁与处理器入口双重拦截 `/api/v1/docker/*`、`/api/v1/containers/*`、`/api/v1/tools/docker/*` 与 `/api/v1/tools/caddy/routes`，无论是否携带有效管理员 Cookie 或 Token 均统一返回 `HTTP 404 Not Found`（`{"code":"not_found","error":"not found","ok":false}`）；同时拒绝通过 `/api/v1/service` 控制 `dockerd`、跳过 `dockerd` 服务探测并停用后台 `fetchDockerStats` / `readDocker` Docker socket 轮询，在 `/api/v1/ai/overview` 与 MCP `homelab_overview` 中省略 `dockerRunning`/`dockerTotal`；前端摘除桌面主导航（10 项精简为 9 项）、移动端控制台、概览指标与快捷入口及全局搜索（含历史过滤），并将 `/containers`、`/containers/*`、`/docker`、`/docker/*` 与对应 hash 平滑重定向至首页 `/`。

## 三、部署主机运行层基线

部署至目标网关主机时，配套落实以下系统级收口：

- 静态资源目录 `/opt/hl-home/dist` 使用 `root:root`，目录 `0755`，文件 `0644`（解压时显式使用 `--no-same-permissions --no-same-owner`）。
- 敏感数据与代理运行目录 `/opt/hl-home`、`/etc/nikki/run`、`/etc/nikki/subscriptions` 设为 `0700`，数据库与代理配置文件设为 `0600`。
- 无独立数据盘的旁路由实例在 `site.json` 中保持 `"driveRoots": []` 且不开启 `"enableSharedStorage"`（默认 `false`），同时不开启 `"enableContainers"`（默认 `false`），彻底闭锁文件浏览、Samba 共享、外置机械盘休眠/唤醒与 Docker 容器管理接口。
- 反向代理 `:8444` 站点块注入 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: same-origin`。
- 确认密钥免密 SSH 与宿主机 Guest Agent 双通道可用后，关闭 Dropbear `PasswordAuth` 与 `RootPasswordAuth`。
- 生产二进制由完全干净的 Git 工作区编译，并通过 `go version -m` 核验 `vcs.modified=false`，同时确保 `homelab-agent` 与 `homelab-guard` 指向同一二进制 inode。

## 四、显式边界与非目标

- 本文档不替代上游 `SECURITY.md` 与 `agent/SITE_CONFIG.md` 的基础安全模型。
- 单臂旁路由仍默认不对外网开放任何管理端口，也不自动修改宿主机或主路由的转发/切流配置。
- `publicSpeedHost`、`enableSharedStorage` 与 `enableContainers` 默认均保持 `false`；仅在维护者明确需要免密内网测速域名、共享存储管理接口或本地 Docker 容器管理接口时，才应在私有 `site.json` 中显式启用。
