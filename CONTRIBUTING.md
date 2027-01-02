# 开发与验证

使用 Linux、Go 1.26+、GNU Make、Bash。Go 模块为 `rillgate`，编译默认关闭 CGO。请先用虚构数据复现问题，不要提交生产配置、IP 清单、私钥、数据库、客户端订阅、编译产物或个人开发环境路径。

```sh
gofmt -w cmd internal
make check
go test -trimpath -count=1 -cover ./...
make build ARCH=amd64
make build ARCH=arm64
bash tools/notices.sh > dist/THIRD_PARTY_NOTICES.txt
(cd dist && sha256sum rillgate-linux-* > SHA256SUMS)
```

`make check` 运行单元测试、`go vet` 和 `go mod verify`。模块验证只检查已下载依赖的完整性，不是漏洞扫描。修改身份、额度或发布顺序时应包含成功、失败和重试测试。改变上游兼容性时更新 [参考记录](NOTICE.md)。

更新测试使用临时目录、模拟 GitHub 响应和 systemctl，不依赖联网。有更新流程变更时验证真实发行物摘要、旧版与新版核心的出站限制、计量与回退。不要用生产路径做升级测试。

## 回环冒烟测试

准备当前架构的 Xray 26.11.9 或 26.12.31、OpenSSL、curl、GNU coreutils。`tests/smoke.sh` 在回环使用端口 34443–34447、临时证书和临时目录，不需要 systemd。可不设置 `MIHOMO` 和 `RULES` 跳过客户端解析；若启用，规则目录中需有预先获取的 `geosite.mrs` 和 `geoip.mrs`，分别对应默认配置引用的两份 `cn.mrs`。

```sh
RG="$PWD/dist/rillgate-linux-$(go env GOARCH)" \
XRAY=/path/to/xray MIHOMO=/path/to/mihomo RULES=/path/to/rules \
bash tests/smoke.sh
```

## Debian 集成验收清单

只在独立测试机或隔离网络中执行，不能复用真实用户库。使用临时路径、临时服务身份和测试 CA。systemd 单元如启用 `PrivateTmp`，不要把它需要访问的程序或配置放在 `/tmp` 或 `/var/tmp`。在启动前验证各进程确实位于同一个隔离网络，没有外部路由。

1. 验证 sysusers、tmpfiles 和单元模板。订阅身份不可读数据库或核心配置；核心不可读订阅快照。HTTP 覆盖项应撤销 TLS 组。核对统计端口只监听回环。
2. 创建两个以上不同身份，取 HTTPS 订阅，运行实际 Mihomo 客户端，通过节点读取受控 HTTP 服务器上的随机文件并逐字节比对。读取两次统计，不应重复计量或串到其他用户。
3. 轮换订阅令牌时核心运行实例 ID 不变。将额度下调到已用值以下，确认链接返回 404、旧配置不能连接；提高额度验证恢复。停用、启用、完整轮换后分别检查旧链接与旧节点身份。
4. 在测试网络中使用自有的受控目标做出站隔离正反对照，确保客户端测试规则强制请求经节点转发，否则默认 LAN 直连会让结果失真。见 [安全说明](SECURITY.md)。
5. 验证正常快速更新；在隔离单元内触发启动限流，检查失败返回值、撤销条目和其他用户快照。窗口过去后让定时任务执行同步，检查核心恢复；手动停服后同步不应自行启动。
6. 独立验证 HTTP 无证书、HTTPS 缺证书时报错、外部基址、限频以及 `Retry-After`。确认结束后无测试服务、账号、私钥、数据库及监听残留。

7. 用同一测试 CA 轮换两套证书和密钥。保留一条传输中的代理连接及 HTTPS 长连接，用新的完整握手确认两个监听切到新证书，进程未重启，旧连接仍能收发。另测错配密钥和恢复。若加速 Xray 轮询，记录与实际部署的参数差异。

提交前检查 `git diff --check` 和待跟踪文件。添加依赖时注明必要性与许可证。不要在公共问题中贴出含完整 URL 的请求日志。
