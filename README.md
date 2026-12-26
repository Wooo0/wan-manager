# WAN Manager — 多 WAN 智能分流管理系统

> 运行在 OpenWrt / 小米路由器上的多出口网络管理面板：把不同的流量（游戏、网站、运营商网段、代理节点）精确分配到指定的 WAN 出口，并提供实时监控的 Web 管理界面。

单二进制、零依赖运行（Go 编译，前端资源内嵌），类似 ShellClash 的一键安装体验。

---

## ✨ 功能特性

### 多 WAN 实时监控
- 每个 WAN 口的实时速率、延迟、流量历史曲线
- 运营商自动识别（电信 / 联通 / 移动，基于 ipip.net，多方式兜底）
- 客户端设备列表（可选接入小米路由器 MiWiFi API，获取 Mesh 全量设备）

### 分层策略路由（核心）
按优先级逐层匹配，命中即决定出口 WAN：

```
流进入
 ├─[1] 代理节点选路      ← ShellClash 节点 IP 固定走最优 WAN（最高优先级）
 ├─[2] 游戏 IP 库分流    ← SSTap-Rule 社区规则库（原神 / Steam / Valorant / PUBG 等）
 ├─[3] 运营商分流        ← 电信目的 → 电信 WAN，联通 → 联通 WAN，避免跨网绕路
 ├─[4] 域名分流          ← dnsmasq + ipset，按域名解析结果选路
 └─[5] 自定义 IP / CIDR  ← 手动规则，兜底
       │
       ▼
   ip rule → 路由表 → 指定 WAN 出口
```

- **游戏 IP 库**：解析 `FQrabbit/SSTap-Rule` 的 `.rules` 文件，灌入 ipset 后按目的 IP 分流；随仓库分发种子库，每周自动更新
- **运营商分流**：电信/联通/移动 IP 段自动加载（远程最新优先，离线回退内置快照），WAN↔ISP 映射启动时自动识别，可手动覆盖
- **域名分流**：规则可配置域名列表，通过 dnsmasq 把解析 IP 自动灌入对应 ipset
- **代理节点固定选路**：读取 ShellClash `config.yaml`，解析全部节点 IP 并固定走质量最好的 WAN，定时自动同步
- **静态路由**：独立「静态路由」页面，系统路由表展示内核主路由表与 OpenWrt `/etc/config/network` 配置（类型区分默认路由 / 直连路由 / 静态路由 / 配置路由）；支持自定义静态路由（持久化到 `routing.toml`，独立生效，`ip route replace/del` 自动下发与清理）
- **OpenVPN 客户端（可选插件）**：默认不内置 OpenVPN 二进制，首次启用时从 OpenWrt 官方软件源（含国内镜像）下载 `openvpn-openssl` 与 `liblzo2` 的 `.ipk` 并做 sha256 校验、解包到 `<可执行文件目录>/openvpn/`（无需自行编译；亦支持 `download_url` 自定义地址）；支持多 `.ovpn`/多 `<connection>` 配置项聚合展示、单配置账号密码与连接/断开（同一时间仅一个在线）；支持规则分流（源设备 MAC / 源 IP / 目标 IP / 域名）与全局模式，独立路由表 + fwmark 优先于 WAN 分流；可选阻断转发 IPv6 防止泄漏；`.ovpn` 私钥仅保存在路由器本地（0600），接口不回显

### 可靠性
- **WAN 故障联动**：每 10s 探测各 WAN 网关，主出口故障自动切换到备出口
- **配置热重载**：`routing.toml` 变化 10s 内自动生效，无需重启
- **规则命中统计**：每条规则实时显示命中包数，便于验证分流是否生效
- **日志轮转**：1MB 自动轮转，避免日志膨胀
- **IPv6 双栈**：可选开启 IPv6 分流（ip6tables / ip -6 rule）

### Web 管理面板
- 状态总览、策略路由管理、安全设置，全中文界面
- 鉴权：**账号密码登录**（推荐，会话 token 内存态）或 **静态 Token**（脚本/备用通道）

---

## 📦 系统要求

| 项 | 要求 |
|---|---|
| 系统 | Linux（OpenWrt / 小米路由器等嵌入式系统） |
| 架构 | `aarch64/arm64`、`armv7l/armhf`、`x86_64/amd64` |
| 依赖 | `iptables`、`ipset`、`ip`（iproute2）；域名分流需要 `dnsmasq`；下载需要 `curl` 或 `wget` |
| 权限 | root（需操作 iptables / ip rule） |

---

## 🚀 安装

### 一键安装（推荐）

```sh
# 默认安装：程序 /usr/bin，配置 /etc/wan-manager，开机自启
curl -sSL https://raw.githubusercontent.com/Wooo0/wan-manager/main/scripts/install.sh | sh

# 或 wget
wget -qO- https://raw.githubusercontent.com/Wooo0/wan-manager/main/scripts/install.sh | sh
```

> 国内网络自动多镜像重试（ghfast / ghproxy 等）。脚本会检测架构、下载最新 Release、生成默认配置、注册开机自启，最后询问是否立即启动。

### 自定义安装路径

```sh
curl -sSL https://raw.githubusercontent.com/Wooo0/wan-manager/main/scripts/install.sh | \
  WM_INSTALL_DIR=/opt/wan-manager WM_CONFIG_DIR=/opt/wan-manager/etc sh
```

### 手动安装（下载失败时）

1. 浏览器打开 Release 页面，下载 `wan-manager-linux-arm64.tar.gz`（按你的架构选）
2. 上传到路由器（scp 或 U 盘）
3. 解压并按需配置：

```sh
tar -xzf wan-manager-linux-arm64.tar.gz
# 内含: wan-manager 二进制 + data/isp/ 运营商快照 + rules/game/ 游戏规则库
cp deploy/config.toml.example /etc/wan-manager/config.toml   # 生成配置
./wan-manager -version                                        # 验证
```

---

## 🖥️ 快速开始

### 1. 配置 `config.toml`

```toml
[server]
listen_addr = "auto"              # auto=自动绑定路由器 LAN IP；或固定 "192.168.1.1:8899"
enable_login = true
username = "admin"                # 账号密码登录（首次访问面板可在线设置）
password = "请改成你的密码"

[collector]
interval = 1                      # 数据采集间隔（秒）

[collector.miwifi]
password = ""                     # 小米路由器 admin 密码，留空不启用（可选）

[[wan]]
name = "wan1"
interface = "pppoe-wan"           # 你的 WAN 接口名（ip link 可查）
label = "WAN1"

[[wan]]
name = "wan2"
interface = "pppoe-wan_2"
label = "WAN2"
```

### 2. 配置 `routing.toml`（策略路由，与 config.toml 同目录）

```toml
enabled = true
default_wan = "wan1"              # 默认出口
balance_mode = "balanced"         # 未命中规则的流量：balanced 负载均衡 / primary 只走默认口
balance_ratio = "1:1"

# 运营商分流（可选）：电信→电信WAN、联通→联通WAN
[isp]
  enabled = true
  auto_detect = true              # 启动时自动识别每个 WAN 的运营商

# 代理节点固定选路（可选，ShellClash）
[proxy]
  enabled = true
  config_path = "/etc/ShellClash/config.yaml"
  wan = "wan1"                    # 节点固定走的 WAN

# 分流规则（游戏 / 自定义 IP / 域名）
[[rules]]
name = "原神走WAN2"
type = "game"                     # game=游戏IP库 | ip=自定义IP | domain=域名
game = "GenshinImpact.exe_SSTAP"
wan = "wan2"
```

### 3. 启动与访问

```sh
/usr/bin/wan-manager.sh start     # 启动服务
```

浏览器打开 **http://路由器IP:8899**，首次访问会引导设置管理员账号密码。

---

## 🛠️ 命令行管理

安装后会生成 `wan-manager.sh` 管理脚本：

```sh
wan-manager.sh           # 进入交互式管理面板（服务控制/安全设置/诊断）
wan-manager.sh start     # 启动服务
wan-manager.sh stop      # 停止服务
wan-manager.sh restart   # 重启服务
wan-manager.sh status    # 查看运行状态
wan-manager.sh log       # 查看日志
wan-manager.sh config    # 编辑配置
wan-manager.sh update    # 升级到最新版本
```

交互面板内含：服务管理、安全设置（账号密码 / 登录开关 / 静态 Token）、系统诊断（API 测试、WAN 状态、客户端列表、网络诊断）。

---

## 🔐 OpenVPN 客户端（可选插件）

- **插件形态**：主程序不内置 OpenVPN。`OpenVPN` 页面点击「安装插件」后，优先从 OpenWrt 官方软件源（`downloads.openwrt.org`，不可用时尝试 `mirrors.aliyun.com/openwrt`）下载 `openvpn-openssl` 与 `liblzo2` 的 `.ipk` 安装包（候选：22.03.7 的 OpenVPN 2.5.8、21.02.7 的 2.5.3、19.07.10 的 2.4.11，架构 `aarch64_cortex-a53`），按硬编码的官方 sha256 校验后由 Go 纯标准库解包：`openvpn` 安装到 `<可执行文件目录>/openvpn/bin/openvpn`，`liblzo2.so.2` 安装到 `<可执行文件目录>/openvpn/lib/`，启动时通过 `LD_LIBRARY_PATH` 加载（依赖系统已有的 OpenSSL 1.1.1，即 OpenWrt 18.06–22.03 的 `libopenssl1.1`）。如需自定义来源，可在 `routing.toml` 的 `[openvpn]` 设置 `download_url`（tar.gz 插件包及配套 `<url>.sha256`，内含 `openvpn` 可执行文件），校验后解压到同一位置。插件已安装的来源会在面板「OpenVPN」页显示。
- **数据位置**：每个配置项独立保存在 `<可执行文件目录>/openvpn/profiles/<id>/`（`client.ovpn`、`auth.txt`、`runtime.ovpn` 均 0600）；旧版单文件 `<可执行文件目录>/openvpn/client.ovpn` 会作为「默认配置（旧版）」兼容展示。在路由器上即位于 USB 安装目录（如 `/mnt/usb-11e10c9b/mntusb/wan-manager/openvpn/`）。API 只返回不含私钥的解析信息。
- **多配置项管理**：可一次上传多个 `.ovpn` 文件；单个文件内含多个 `<connection>` 块时自动拆分为多个配置项，页面聚合展示。每个配置项可独立编辑账号密码、单独连接/断开；同一时间仅允许一个配置项在线，连接新配置项会自动断开原连接并重建分流规则。
- **分流方式**：程序接管分流——生成运行时配置时强制 `route-nopull` 并剥离 `redirect-gateway`、`route`、`up/down` 脚本等指令；使用 fwmark `0x300` 与独立路由表（默认 102）将命中流量导向 `tun` 设备，未连接时该表为 `unreachable` 防止回落主表泄漏；同时添加 NAT/转发规则，并可固定服务端 `/32` 路由走指定底层 WAN。
- **规则匹配**：`split` 模式支持源设备 MAC、源 IP/CIDR、目标 IP/CIDR、域名（dnsmasq 需配置 `dnsmasq_conf_dir` 并放在 `routing.toml` 顶层）；`global` 模式匹配整个 LAN 接口转发流量。可通过 `block_ipv6` 在连接期间阻断转发 IPv6，避免公网 IPv6 绕过 VPN。
- **与 ShellClash 共存**：不占用其路由表（200/201/2022）；若 ShellClash 启用 TUN 模式（utun）可能优先拦截流量，请按需调整或关闭其透明代理。

---

## 🔌 API 概览

基础地址 `http://<路由器IP>:8899/api/v1/`，除 `health` / `version` 外均需鉴权（`Authorization: Bearer <token>` 或 `X-Wan-Manager-Token`）。

| 接口 | 说明 |
|---|---|
| `GET /summary` | 总览数据（WAN 状态、速率、客户端数） |
| `GET /wan` | 各 WAN 口实时数据（速率/延迟/ISP/历史） |
| `GET /clients` | 客户端设备列表 |
| `GET/POST/PUT/DELETE /routing` | 策略路由配置与规则管理 |
| `GET /routing/hits` | 规则命中统计 |
| `GET /game-library` | 可用游戏规则库列表 |
| `GET/POST /proxy-nodes` | 代理节点选路状态 / 手动同步 |
| `GET/POST/PUT/DELETE /static-routes` | 系统路由表（默认/直连/静态/配置）展示 / 自定义静态路由管理 |
| `GET/PUT /openvpn` | OpenVPN 插件/连接状态、配置项列表与分流规则管理 |
| `POST /openvpn/install` | 下载安装 OpenVPN 插件（OpenWrt 软件源 `.ipk` 或自定义 `download_url`，均做 sha256 校验） |
| `GET/POST /openvpn/profiles` | 查看全部配置项状态 / 上传 `.ovpn` 生成或更新配置项（多 `<connection>` 自动拆分） |
| `DELETE /openvpn/profiles/{id}` | 删除配置项（活动项会先断开并清理分流规则） |
| `PUT /openvpn/profiles/{id}/auth` | 编辑该配置项的用户名密码（`{username,password}` 或 `{clear_auth:true}`） |
| `POST /openvpn/profiles/{id}/connect` | 连接该配置项（同一时间仅一个在线，自动切换） |
| `POST /openvpn/profiles/{id}/disconnect` | 断开该配置项连接 |
| `POST/DELETE /openvpn/ovpn` | 兼容旧版：上传/删除数据目录根下的单份 `.ovpn`（接口不回显私钥） |
| `POST /auth/login` | 账号密码登录换取会话 token |
| `GET /events` | SSE 实时事件推送 |

---

## 🔄 升级

- **Web / 命令**：`wan-manager.sh update` 下载最新 Release 并替换（内置校验 + 失败回滚）
- **规则库**：游戏 `.rules` 每周自动从上游更新；运营商 IP 段每次启动自动拉取最新
- **配置隔离**：升级永不覆盖 `config.toml` 与 `routing.toml`

---

## ❓ 常见问题

**Q：腾讯系手游（王者荣耀等）为什么分不了流？**
该游戏对战服务器动态分配、IP 不可枚举，任何 IP-CIDR 方案都无法覆盖。建议用小米路由器自带的「设备级分流」把整台手机固定到某个 WAN。

**Q：如何验证分流是否生效？**
Web 面板「策略路由」页每条规则都有实时命中计数；或命令行执行 `iptables -L WAN_MANAGER -v -n` 查看。

**Q：监听不到数据 / 面板打不开？**
检查 `listen_addr` 是否绑定了正确的 LAN IP（建议用 `auto`）；确认 8899 端口未被防火墙拦截。

**Q：想用静态 Token 而不是账号密码？**
面板「安全设置」或 `config.toml` 的 `[server] token` 配置后，所有 API 需携带该 Token。

---

## 🔧 开发构建

```sh
# 要求 Go 1.26+
go build -ldflags "-s -w -X main.version=v0.6.4" -o wan-manager ./cmd/wan-manager

# 交叉编译 ARM64（路由器）
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o wan-manager ./cmd/wan-manager

# 测试
go test ./...
```

目录结构：`cmd/wan-manager`（入口）、`internal/`（采集/分流/路由/API/前端）、`rules/`（游戏规则库）、`scripts/`（安装与管理脚本）、`deploy/`（配置与开机自启模板）。

---

## 📄 License

> 本仓库暂未添加 LICENSE 文件，分享 / 使用前请先确认开源协议。
