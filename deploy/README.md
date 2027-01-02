# Debian 13 部署与运维

目标为一台运行 systemd 的 Debian 13 主机。下文的安装命令在仓库根目录以 root 执行，适用于首次安装，**不是升级覆盖脚本**。示例默认仅监听回环，不修改防火墙或申请证书。

## 1. 准备程序与目录

在构建机执行 `make check` 和 `make build ARCH=amd64`（ARM64 目标使用 `ARCH=arm64`）。按目标架构准备上游 [Xray-core v26.12.31](https://github.com/XTLS/Xray-core/releases/tag/v26.12.31) 并核对发行校验值；下例假设解压的程序位于当前目录 `./xray`。不需要额外的 `geoip.dat`。确保系统有 `tzdata`、`ca-certificates` 和 `systemd-sysusers`、`systemd-tmpfiles`。

```sh
arch=$(dpkg --print-architecture)
install -m755 "dist/rillgate-linux-$arch" /usr/local/bin/rillgate
install -m755 ./xray /usr/local/bin/xray
/usr/local/bin/xray version
install -m644 deploy/rillgate.sysusers /etc/sysusers.d/rillgate.conf
install -m644 deploy/rillgate.tmpfiles /etc/tmpfiles.d/rillgate.conf
systemd-sysusers /etc/sysusers.d/rillgate.conf
systemd-tmpfiles --create /etc/tmpfiles.d/rillgate.conf
install -m644 deploy/rillgate-*.service deploy/rillgate-*.timer /etc/systemd/system/
systemctl daemon-reload
install -m644 deploy/config.example.json /etc/rillgate/config.json
```

不要让服务账户拥有程序、配置文件或状态目录的写权限。`private` 为 root 专用；`core`、`feed` 由不同的组只读访问，通过 setgid 继承组。先创建这些目录，再执行 `sync`。

## 2. 编辑 `/etc/rillgate/config.json`

从 [示例](config.example.json) 开始。配置为单个严格 JSON 对象，不支持注释。该文件需供订阅进程读取，不在里面保存私钥或令牌。

| 字段 | 含义 |
|---|---|
| `host` | 默认节点与订阅链接的主机名或 IP；IPv6 不写方括号。未指定 `endpoints` 时也是节点 TLS 验证身份 |
| `listen`、`port` | 单个 Xray 入站的监听 IP 和端口 |
| `endpoints` | 可选，完整的公开入口列表，见下文；不增加监听或改变订阅 URL |
| `stats_port` | 仅绑定 `127.0.0.1` 的 Xray StatsService 端口，不对外开放 |
| `outbound_strategy` | 管理员指定代理出口的地址族：`system`（默认）、`ipv4_only` 或 `ipv6_only` |
| `updates` | 可选，两个组件的更新周期、模式和通知程序，见下文 |
| `timezone` | 自然月边界的时区，如 `UTC`、`Asia/Shanghai` |
| `subscription_port` | 订阅进程监听端口 |
| `subscription_listen` | 可选，默认继承 `listen`。示例显式绑定回环，改变 `listen` 不会自动公开订阅 |
| `subscription_scheme` | 可选，`https`（默认）或 `http`，指本地监听协议 |
| `subscription_base_url` | 可选，覆盖生成链接的协议、主机、端口和路径前缀，适合反向代理；不改变监听地址 |
| `subscription_requests_per_minute` | 可选，每个 TCP 对端每分钟请求数，`0` 或省略表示关闭 |
| `blocked_ips` | 可选，附加禁止代理访问的 IP 或 CIDR 数组。域名节点请手动填入本机的所有公网地址、其他管理地址并随地址变更更新 |

三个监听点都需要有效端口。不同具体 IP 可复用端口，通配地址与同端口的其他监听按冲突处理。指定 `0.0.0.0` 或 `::` 前检查实际暴露范围。客户端看到的地址不应是通配地址。

### 多入口订阅

以下是配置片段。原 `host`、`port`、`listen` 仍需保留。假设已有 `192.0.2.1` 的 IP 证书、订阅地址不变，且两个地址的 TCP 443 都能到达同一个 Xray 入站：

```json
{
  "host": "192.0.2.1",
  "endpoints": [
    {"name": "Rillgate", "host": "192.0.2.1", "port": 443},
    {"name": "Rillgate IPv6", "host": "2001:db8::2", "port": 443, "tls_server_name": "192.0.2.1"}
  ]
}
```

- 非空列表**替换**默认节点，不会自动追加顶层 `host`。省略或空列表使用原单节点格式。名称须唯一、可打印、首尾没有空白，不使用 `Rillgate-Select` 或 Mihomo 内置策略名。保持名称和顺序稳定，方便客户端保留选择；新导入时选择组首项为默认入口。
- 入口 `host` 为实际连接地址，IPv6 不加方括号。`port` 是公开端口，1–65535。`tls_server_name` 省略时按本入口的 `host` 校验证书；填写时必须与证书 SAN 匹配。订阅地址本身仍按其 URL 主机校验。确认客户端支持验证身份与连接地址分离；IP 身份不一定发送 TLS SNI 扩展。Rillgate 不负责签发证书、配置网络转发或开放防火墙。
- 完整 Mihomo 配置在显式入口包含 IPv6 地址时写入 `ipv6: true`，不指定 DNS。各入口和订阅主机生成去重直连规则。只导入节点时不包含分组和规则。通用订阅为多条换行分隔的 URI，整体编码一次。
- 改地址后执行 `rillgate sync` 并刷新订阅。出站拒绝列表自动覆盖入口 IP；如实际核心配置改变，会重启 Xray。只改名称、验证身份、公开端口或被出站策略整族禁止的额外地址时，不因此重启。入口的增删不会撤销已分发的身份。

### 跟随网卡 IPv6

如果同一台主机有固定入口，另一个入口直连本机可变的公网 IPv6，可这样配置：

```json
{
  "endpoints": [
    {"name": "IPv4", "host": "192.0.2.1", "port": 443},
    {"name": "IPv6", "ipv6_interface": "eth0", "port": 443, "tls_server_name": "192.0.2.1"}
  ]
}
```

- `ipv6_interface` 与本入口 `host` 二选一。必须另有固定入口，且自动入口需指定稳定的证书验证身份。保留原顶层 `host` 和订阅地址。仅限新地址可在本机直连该 TLS 端口的场景。
- 管理端使用 `ip`（iproute2）检查指定网卡和 IPv6 默认路由。选取 `2000::/3` 内非临时、非弃用、已完成地址检测的全局地址。上次地址仍符合条件就沿用，否则仅在候选唯一且本机严格 TLS 1.3 验证成功时发布。无合适地址时仅撤下该自动入口，下次同步重新判断。不会修改主机地址、云防火墙或配置文件。
- `rillgate sync` 立即同步，平时沿用约一分钟一次的计量定时器。`rillgate status` 显示上次同步的动态入口；记录在 `private/ipv6.json`。离线预览只用指定状态目录已有的记录，不探测网络。订阅服务不主动联网。出站策略为 `ipv4_only` 时，仅此换址不重启核心；其他策略若需调整自身地址禁令则会重启。
- 本机验证不代表公网可达，需另从外部复核防火墙、TLS 与出口。客户端下次刷新原链接才会使用新地址。回退到旧版本前应将 `ipv6_interface` 改回当前固定 `host`，或移除此入口。

### 出站地址族

省略 `outbound_strategy` 或使用 `system` 时，不写额外的解析策略或地址族限制；它不代表自动测速择优。选 `ipv4_only` 或 `ipv6_only` 时，Xray 的 `streamSettings.sockopt.domainStrategy` 强制使用对应地址族的解析结果，Freedom 的 `firewall`（旧核心用 `finalRules`） 同时禁止另一地址族，避免直接指定 IP 绕过限制。原有私网、自身地址和 `blocked_ips` 限制保留。没有对应地址的目标会失败，不自动切换到另一地址族，也不提供地址转换。

这只限制经本节点转发的目标，不控制客户端直连流量、主机其他进程、DNS 查询的传输协议或入口监听；不保证多地址主机一定使用某个具体源 IP。先确认主机具备所选地址族的出站路径。修改策略后运行 `rillgate sync`，策略变化会重启运行中的 Xray。用双栈域名、单栈域名和两种 IP 字面量分别核对 TCP/UDP：成功请求应抵达预期地址，拒绝请求应在目标端确认零到达。通配监听可能同时接受 IPv4 和 IPv6，启用公网双栈前须分别复查防火墙。

### HTTP 或反向代理

例如让订阅进程仅在回环上提供 HTTP，而由前置服务终止 HTTPS：

```json
{
  "host": "node.example.org",
  "listen": "127.0.0.1",
  "port": 14443,
  "stats_port": 10085,
  "timezone": "UTC",
  "subscription_listen": "127.0.0.1",
  "subscription_port": 18443,
  "subscription_scheme": "http",
  "subscription_base_url": "https://feed.example.org/links",
  "blocked_ips": ["192.0.2.1"]
}
```

以上地址均为示例。反向代理需将 `/links/mihomo/...` 和 `/links/sub/...` 去掉 `/links` 前缀后转发，禁用路径日志与缓存。要直接使用 HTTP 链接，删除 `subscription_base_url` 或指定真实的 `http://` 基址。直连 HTTP 不提供保密性或内容完整性，部分客户端不接受它。订阅走 HTTP 不会关闭节点 TLS。

当订阅不使用本地 TLS 时，可安装附带的 drop-in，撤掉订阅进程对节点私钥的读取权限：

```sh
install -D -m644 deploy/rillgate-feed-http.conf /etc/systemd/system/rillgate-feed.service.d/http.conf
systemctl daemon-reload
```

切回本机 HTTPS 前移除此 drop-in 并重新加载 systemd。订阅监听参数和限频变更后重启 `rillgate-feed`。`subscription_base_url` 影响新打印的链接与 Mihomo 完整订阅内的精确主机直连规则，修改后运行 `rillgate sync`。它不会自动配置反向代理或更改客户端保存的 URL。

## 3. TLS、启动与验收

节点始终使用 TLS。将现有证书链和对应密钥安装到专用目录（将下例路径换成真实来源）。默认本机 HTTPS 订阅与节点共用该证书；若需要不同证书，可通过前置代理终止订阅 TLS 或为 `rillgate-feed` 单独覆盖 `ExecStart` 使用 `-tls-dir`。

```sh
install -o root -g rillgate-tls -m640 /path/to/fullchain.pem /etc/rillgate/tls/fullchain.pem
install -o root -g rillgate-tls -m640 /path/to/privkey.pem /etc/rillgate/tls/privkey.pem
rillgate sync
rillgate user add alice 20GiB
systemctl enable --now rillgate-xray.service rillgate-feed.service rillgate-sync.timer
systemctl is-active rillgate-xray rillgate-feed rillgate-sync.timer
rillgate sync
rillgate user list
rillgate link alice
```

检查 `ss -lnt`、实际客户端的证书验证和订阅刷新，确认出站边界符合 [安全说明](../SECURITY.md)，再决定开放哪些入口。只使用手动导入时，可不启动 `rillgate-feed`。若只需无证书的订阅演示，见 [离线示例](../README.md)。

## 自动更新与回滚

从 alpha.4 升级：备份数据库、配置和程序后，先安装 alpha.5 二进制，保留现有节点设置，执行 `rillgate sync` 并重启正在使用的 `rillgate-feed`。旧版不识别 `updates`，回退到旧版时先停用更新定时器、等更新服务结束，并还原兼容的配置。升级或首次安装可用以下命令开启定时检查：

```sh
install -m644 deploy/rillgate-update.service deploy/rillgate-update.timer /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now rillgate-update.timer
rillgate status
```

没有 `updates` 或省略某一组件时，该组件默认为 `check`、`24h`。下例是顶层配置片段：每天自动更新 Xray，每周只检查 Rillgate。

```json
{
  "updates": {
    "xray": {"mode": "auto", "interval": "24h"},
    "rillgate": {"mode": "check", "interval": "168h"}
  }
}
```

- `off` 不参与定时检查，`check` 只检查，`auto` 有新版才安装。间隔采用 Go 时长格式，最短 `1h`。定时器开机约 5 分钟后触发，之后每 15 分钟执行一次 `rillgate update run`，只对到期组件联网。首次无记录即到期，之后从各自上次定时尝试开始计算，关机时错过的检查在下次运行时补做。实际时间受定时器精度影响。修改策略后下次执行读取，不必重启核心或订阅。
- `rillgate status` 查看服务、定时器和缓存，`rillgate update status` 只看两个组件。`private/updates.json` 记录上次成功检查、定时尝试、通知和失败标记；失败时展示的旧版本信息只对应上次成功检查。`journalctl -u rillgate-update` 查看定时任务错误。
- `rillgate update check` 立即刷新两个组件，不安装。`rillgate update xray`、`rillgate update self` 分别安装新版，`rillgate update all` 依次处理两者，单项失败不撤销另一项。手动操作不受定时策略限制，也不推迟定时任务。稳定版取 GitHub 最新正式发布，预发布版在最近 30 条公开发行中按版本比较，包含预发布和正式版。来源为 [XTLS/Xray-core](https://github.com/XTLS/Xray-core/releases) 与 [CHENMWawa/rillgate](https://github.com/CHENMWawa/rillgate/releases)，Linux amd64/arm64。
- 可选 `updates.notify_command` 填本地可执行文件的绝对路径，仅传入四个位置参数：`available|failed`、`xray|rillgate`、当前版本、目标版本。只检查发现新版时触发 `available`，同一组件同一目标成功通知后不重复；自动安装失败触发 `failed`。不传错误正文或凭据，不解析 shell 命令行。超时 15 秒；不要在回调中递归运行更新命令。
- 更新面向上述 systemd 单元和标准安装路径。校验附件与程序版本后，在管理锁内同步计量并预检。Xray 26.12.22 及之后使用 `firewall`，更早版本使用 `finalRules`；`-offline` 不指定 `-xray` 时按旧格式预览，显式传入时读取相应核心版本。更新期间会重启运行中的对应服务，Xray 重启会断开现有连接，检查 Stats API；自更新重启订阅并检查监听。手动停用的服务保持停用。自更新使用数据库副本试运行，只接受兼容的数据库结构、用户与渲染输出；需迁移、改配置或改服务文件的版本请按发行说明人工部署。
- `rillgate rollback xray` 或 `rillgate rollback self` 使用对应程序旁的 `.xray.previous` 或 `.rillgate.previous`，不联网。每次成功替换只保留上一份程序，回滚也会交换这两个版本。回滚前如不想再次自动升级，将该组件改为 `check`。更新失败尝试恢复原程序及对应服务；这不会恢复旧数据库或撤销计量。如恢复失败，先停用更新定时器、检查服务和版本，再人工恢复并 `rillgate sync`。不要在更新期间手工替换配置或程序。

## 运维

### 证书热加载

续期仍由外部工具负责。升级到 alpha.7 后让运行中的 `rillgate-feed` 使用新程序一次（`update self` 已处理）。升级不修改已有续期脚本；如果脚本每次都重启服务，仍会断线。

1. 提前续期，核验完整信任链、所有实际 TLS 身份、有效期、证书与私钥配对。先在受限临时目录准备好文件，确保 `root:rillgate-tls`、`0640`，再在同一文件系统内逐个重命名到原路径。不要先删除、截断或原地覆盖运行中的文件。两个文件不是一次原子操作，尽量缩短切换间隔。
2. 本机 HTTPS 订阅在完整握手时读取新证书，每 10 秒最多一次，即使客户端没有 SNI 也适用。检查配对和有效期；未指定 `subscription_base_url` 时还检查 `host`。指定了外部基址时，源站身份由部署方验证。读取或检查失败会记录错误，保留尚未过期的上一对，后续握手重试；启动失败不会回落到 HTTP。这些检查不代替签发链验证。已有 TLS 连接无需重建。
3. 节点使用 `certificateFile` 和 `keyFile`。[Xray 26.12.31](https://github.com/XTLS/Xray-core/blob/v26.12.31/transport/internet/tls/config.go) 默认约每 3600 秒重读一次，读取错误可能让轮询停止。`rillgate sync` 不会强制它立即加载证书。留出超过一个周期的余量，安排延后复核，不必阻塞续期任务。其他核心版本需实测。
4. 用新的完整 TLS 握手分别验证每个活动监听的链、身份和叶证书指纹；旧连接和会话恢复不能证明换证成功。以下示例为 IP 证书；域名证书改用 `-servername 主机名 -verify_hostname 主机名`。按实际监听地址、端口和信任库调整，并从外部复测。

```bash
set -eo pipefail
expected=$(openssl x509 -in /etc/rillgate/tls/fullchain.pem -outform DER | sha256sum)
for port in 443 8443; do
  actual=$(timeout 5 openssl s_client -connect "127.0.0.1:$port" -verify_ip 192.0.2.1 -verify_return_error </dev/null | openssl x509 -outform DER | sha256sum)
  test "$actual" = "$expected"
done
```

如果超过轮询窗口仍不一致，先检查路径、权限、证书和日志。确认新文件可用后只重启未成功切换的活动服务；对 Xray 先 `rillgate sync` 采样，再 `systemctl try-restart rillgate-xray`，复核监听并再次同步。重启会中断连接。旧证书即将到期或密钥泄露时不要等待常规窗口。回退 alpha.6 或更早版本时恢复 HTTPS 订阅续期重启步骤。

### 日常操作

- **核心变更**：更新配置后运行 `rillgate sync`。更改 `stats_port` 时先用旧配置同步，再停止定时器和核心，修改配置并同步，随后启动核心和定时器，否则管理端会向新端口查询旧进程。
- **失败恢复**：出现 `state saved but not fully applied` 时不要重复执行轮换；检查 `systemctl status rillgate-xray`、`journalctl -u rillgate-xray -u rillgate-sync` 和证书权限，修复后执行 `rillgate sync`。若达到每 10 秒 15 次的启动限制，先等限流窗口过去。同步会重试 `failed`，但不会自行启动 `inactive` 的服务。`activating` 等过渡状态下应先检查故障原因。紧急撤销不确定是否生效时，先停止核心和订阅，并暂停同步定时器。
- **备份与升级**：停止定时器并等待进行中的同步结束，最后采样一次，停止两项服务，确保没有并发管理操作。使用 SQLite 的 `.backup` 备份 `private/users.sqlite`，同时安全备份配置、证书与本地覆盖项；按敏感凭据保管。在隔离环境验证恢复。替换二进制前保留先前版本。恢复数据库后运行 `rillgate sync` 重新生成输出，再启动服务和定时器。恢复旧备份可能恢复已撤销的身份。

### 卸载（保留数据）

```sh
systemctl disable --now rillgate-update.timer
# 确认进行中的更新已结束，再继续
systemctl disable --now rillgate-sync.timer rillgate-feed.service rillgate-xray.service
systemctl stop rillgate-sync.service
rm -f /etc/systemd/system/rillgate-feed.service.d/http.conf
rm -f /etc/systemd/system/rillgate-feed.service /etc/systemd/system/rillgate-xray.service
rm -f /etc/systemd/system/rillgate-update.service /etc/systemd/system/rillgate-update.timer
rm -f /etc/systemd/system/rillgate-sync.service /etc/systemd/system/rillgate-sync.timer
rm -f /etc/sysusers.d/rillgate.conf /etc/tmpfiles.d/rillgate.conf /usr/local/bin/rillgate
systemctl daemon-reload
```

上述步骤保留 `/var/lib/rillgate`、`/etc/rillgate`、系统账号及组、Xray 和外部续期任务，避免破坏共享资源或遗留可被重新分配的文件权限。彻底移除前单独核对备份、身份撤销、证书回调和其他服务依赖。
