# 参考来源与第三方软件

Rillgate 采用 [GNU GPL v3](LICENSE)。发布可执行文件时应同时提供匹配的完整相应源码、构建脚本、许可证和所需的第三方声明。`bash tools/notices.sh >dist/THIRD_PARTY_NOTICES.txt` 根据当前目标的 Go 依赖图汇总随模块提供的许可证和声明；它不代替发布前的合规核对。

## 行为参考

- [3X-UI v3.12.0](https://github.com/MHSanaei/3x-ui/tree/0ed4e0355cf1fe94a396d60cb637745a2ded28ec)（GPLv3）：对照 `internal/sub/{sub,controller,rate_limiter}.go` 的服务启动、响应头和限频，`internal/web/service/{setting,client_crud,xray_depletion_restart}.go` 的订阅地址、用户名与耗尽后的失败重试，以及相应生命周期测试。Rillgate 使用自行实现的 CLI、SQLite 游标和文件快照，不链接或运行该面板。不同点包括显式选择 HTTP、不因证书错误降级、按 TCP 对端而非转发头限频、由独立 systemd 单元和同步操作恢复核心。
- [Xray-core v26.11.9](https://github.com/XTLS/Xray-core/tree/v26.11.9)：`proxy/vless/validator.go` 的用户唯一性、`app/dispatcher/default.go` 的计数命名、`infra/conf/freedom.go` 和 `proxy/freedom/freedom.go` 的出站规则。另对照 [v26.12.31](https://github.com/XTLS/Xray-core/tree/v26.12.31) 的 Freedom `firewall` 变更和 `transport/internet/tls/config.go` 的文件证书轮询行为。Xray 是独立安装的外部程序，版本变更需重新验证配置语义。
- [Mihomo v1.19.35](https://github.com/MetaCubeX/mihomo/tree/v1.19.35) 用于客户端兼容性验证。[MetaCubeX/meta-rules-dat](https://github.com/MetaCubeX/meta-rules-dat) 是默认配置引用的第三方规则源，规则由客户端获取，不打包进本项目。

## 构建依赖

直接依赖为 `github.com/google/uuid`、`golang.org/x/mod/semver`（BSD-3-Clause，比较版本）与 `modernc.org/sqlite`；精确版本和间接依赖见 [go.mod](go.mod)，校验记录见 [go.sum](go.sum)。不将开发用参考仓库、外部二进制或实际运行数据纳入源码分发。
