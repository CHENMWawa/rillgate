# Rillgate

Rillgate 是面向单台 Debian 服务器的私人代理管理工具。用本机 CLI 管理用户、配额和订阅；由独立的 Xray 进程处理连接。没有 Web 管理面板、远程管理接口或常驻数据库服务器。

**0.1.0-alpha.7** · [更新说明](CHANGELOG.md) · [Debian 安装与运维](deploy/README.md) · [安全边界](SECURITY.md) · [开发与测试](CONTRIBUTING.md) · [来源与许可](NOTICE.md)

例行续期可保留现有连接。内置 HTTPS 订阅在新握手时按需加载文件，节点由 Xray 定期重读证书。已有部署请检查外部续期脚本是否仍会重启服务。见[证书热加载](deploy/README.md#证书热加载)。

## 快速体验：不安装服务，不需要证书

需要 Linux、GNU Make 和 Go 1.26 或更新版本。以下示例只在临时目录中生成配置和订阅，不会启动 Xray 或监听网络。

```sh
make build ARCH="$(go env GOARCH)"
RG="$PWD/dist/rillgate-linux-$(go env GOARCH)"
work=$(mktemp -d)
sed -e 's/192.0.2.1/127.0.0.1/' -e 's/"https"/"http"/' deploy/config.example.json >"$work/node.json"
rg() { "$RG" -offline -config "$work/node.json" -state "$work/state" "$@"; }
rg user add '测试.用户@example.org' 20GiB
rg user list
rg link '测试.用户@example.org'
```

要在回环上试取订阅，继续执行：

```sh
"$RG" -config "$work/node.json" -state "$work/state" serve &
feed_pid=$!
sleep 1
curl --noproxy '*' -fsS -o "$work/profile.yaml" "$(rg link '测试.用户@example.org')"
kill "$feed_pid"
wait "$feed_pid" || :
rm -rf -- "$work"
```

`-offline` 跳过 systemd、采样和核心校验，会写入所选状态目录。只用于隔离预览或准备环境，不是运行中服务的强制修改选项。示例可以取到 YAML，但要实际连接节点仍需要服务器证书和 Xray。

## 管理命令

安装后在服务器本地以管理员身份执行，选项放在命令之前。运行 `rillgate -h` 查看路径选项。除 `link` 外，正常用户管理输出不包含订阅令牌。

| 命令 | 效果 |
|---|---|
| `rillgate user add alice [20GiB]` | 建立独立 UUID 和 32 字节随机订阅令牌；省略额度或填 `0` 为不限量 |
| `rillgate user quota alice 50GB` | 调整自然月上下行合计额度，保留本月用量 |
| `rillgate user list` | 查看已保存的状态和字节数，不依赖节点配置文件，不主动采样 |
| `rillgate link alice [mihomo]` | 打印 Mihomo 订阅 URL；`sub` 为通用 Base64 格式 |
| `rillgate user disable alice` / `enable` | 停用或恢复；手动停用不会因跨月自动解除 |
| `rillgate user rotate-token alice` | 更换链接；已下载的节点身份仍能使用 |
| `rillgate user rotate-id alice` | 保留链接、更换节点身份；客户端需更新订阅 |
| `rillgate user rotate alice` | 同时更换链接和节点身份 |
| `rillgate user delete alice` | 删除用户及其计量记录，不可撤销 |
| `rillgate sync` | 采样、处理跨月与耗尽状态、校验并应用变更 |

额度接受非负整数字节和不区分大小写的 `B`、`KB` 至 `TB`（1000 进制）、`KiB` 至 `TiB`（1024 进制）。用户名可包含中文、邮箱、点号和其他可打印字符；不要使用空白、路径分隔符、`>`、单独的 `.` 或 `..`。Xray 按小写检查唯一性，管理命令使用创建时的拼写。

**链接可打印不代表账户可用。** 已停用或耗尽时可提前分发链接，但订阅端返回 404。恢复后同一链接重新可用，除非发生轮换或删除。URL 是持有即授权的凭据。

## 服务状态与更新

```sh
rillgate status          # 服务、定时器与版本概览，不联网
rillgate update status   # 只看版本、策略和上次检查结果
rillgate update check    # 立即向 GitHub 查询两个组件，不安装
rillgate update xray     # 安装较新的 Xray；更新自身用 self，两者用 all
rillgate rollback xray   # 回退到上一次替换前的版本；自身用 self
```

启用 `rillgate-update.timer` 后，默认每 24 小时只检查，不自动安装。可分别指定周期和 `off`、`check`、`auto`，也可接本地通知脚本。`version` 仍只输出自身版本，日常操作、用户表格和订阅 URL 不附带更新提醒。核心更新会中断现有连接。见[自动更新与回滚](deploy/README.md#自动更新与回滚)。

## 多入口订阅

同一个用户可以通过多个地址接入同一个 Xray 服务。例如继续使用原来的 IPv4 订阅链接，同时发布 IPv4 和 IPv6 节点。用可选的 `endpoints` 列表声明全部入口，`tls_server_name` 指定要验证的证书身份。Mihomo 完整配置提供手动选择组，通用订阅提供一行一个的 VLESS URI（整体 Base64 编码）。所有入口共享该用户的 UUID、流量、停用状态和额度。省略列表则沿用旧单节点格式。参见[配置示例](deploy/README.md#多入口订阅)。

如果服务器公网 IPv6 会变化，可在对应入口用 `ipv6_interface` 代替 `host`，同时保留固定入口。同步时自动更新两种订阅及精确直连规则，原订阅 URL 不变。客户端需刷新订阅。见[跟随网卡 IPv6](deploy/README.md#跟随网卡-ipv6)。

## 服务端出站策略

管理员可在节点配置中指定 `outbound_strategy`。`system`（默认）保留 Xray 原有行为；`ipv4_only` 或 `ipv6_only` 限制代理访问目标的地址族。入站连接与出站策略相互独立，不改变订阅及用户身份。详见[部署说明](deploy/README.md)。

## 客户端和计量

- `mihomo` 提供 VLESS + TCP + TLS + Vision，验证证书，启用 UDP/XUDP，默认不允许局域网接入。规则模式下，节点及公开订阅主机优先直连，再匹配本地网段、国内域名集和已知的国内 IP，其余使用节点。MRS 由客户端从 MetaCubeX 获取，建议刷新间隔 24 小时；客户端可能覆盖规则。`sub` 只提供节点，不带这些规则。
- 国内 IP 集使用 `no-resolve`，不会为判断某个域名是否应直连而额外请求 DNS。域名集未覆盖且尚无目的 IP 的国内服务可能走节点。模板不覆盖客户端 DNS 或强制 Fake-IP。参见 [Mihomo 匹配语义](https://wiki.metacubex.one/config/rules/#no-resolve)。
- 每个身份可在多个设备上使用，共享额度。计量来自 Xray 用户上下行，不等于云厂商账单。统计以核心运行实例 ID 和累计值去重，不主动清零核心计数。定时器默认每次完成后约 60 秒再采样。
- 这是**采样配额**，不是逐字节硬上限。跨月第一次采样的增量计入新月；进程异常退出或重启前未采样的流量会损失。停机后第一次同步补办跨月重置。
- 活跃身份集合或核心配置变化会重启整个 Xray，所有在途连接受影响。只更新用量、轮换订阅令牌或调整未改变活跃状态的额度通常不会重启。

## 结构

`cmd/rillgate` 提供 CLI；`internal/store` 管理 SQLite 和计量游标；`internal/control` 串行协调变更与文件发布；`internal/core` 适配 Xray；`internal/update` 检查和替换本机程序；`internal/profile` 生成并提供只读订阅。管理命令和订阅命令共用一个二进制，但以不同进程和权限运行。

许可证：[GNU GPL v3](LICENSE)。Xray、客户端和规则数据不随本仓库分发。
