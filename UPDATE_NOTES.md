# V2bX 更新说明（2026-12-19）

原仓库：https://github.com/wyx2685/V2bX ，HEAD 71277de（2025-12-03），一年多未更新。
本次原则：**稳定性压倒一切**。能安全升的升，会破坏功能的坚决不升，并说明原因。

## 为什么三大内核没升到最新（重要取舍）

实测发现 V2bX 的 sing 内核依赖作者自己的 fork（go.mod 里 replace 到
`wyx2685/sing-box_mod`），fork 里有上游 sing-box 没有的动态用户管理 API
（各协议 inbound 的 AddUsers/DelUsers、InboundManager.Remove）。
这是 V2bX 对接面板增删用户的核心功能。

逐个实测结果：
- sing-box 升到上游 v1.14.10：编译失败，AddUsers 等 API 不存在，功能直接没了。**不升。**
- xray-core 升到 v1.260327.0：它带入的新版 x/net、quic-go/qpack 与 sing fork 的
  旧 quic-go 不兼容（qpack API 变化、http2 linkname 失效），编译/链接失败。**不升。**
- hysteria 升到 v2.14.1：要求 x/net v0.57+，同样与 sing fork 冲突。**不升。**
- x/crypto 升到最新 v0.62：带入 x/net v0.65，sing-box linkname 失效。退到 v0.48.0 通过。
- lego 升新版：sing fork 的 ACME 代码用了旧版 alidns 字段，编译失败。**不升。**

结论：三大内核（sing-box fork v1.13.0、xray-core v1.251202.0 fork、
hysteria v2.6.4）保持原版。这是目前能保证功能完整的唯一稳妥选择。
将来要升内核，前提是把 fork 的动态用户 API 移植到新版 sing-box，
那是大工程，需要单独排期和真实面板联调，不能硬升。

## 本次实际升级的依赖（逐批升级、每批构建验证）

| 依赖 | 原版 | 新版 |
|---|---|---|
| Go 语言指令 | 1.25 | 1.27（代码用了 encoding/json/v2，vet 要求；构建需 Go 1.27） |
| spf13/cobra | v1.9.1 | v1.10.2 |
| spf13/viper | v1.19.0 | v1.21.0 |
| go.uber.org/zap | v1.27.0 | v1.28.0 |
| go-resty/resty | v2.16.5 | v2.17.2 |
| golang.org/x/crypto | v0.44.0 | v0.48.0（最新版与 sing fork 冲突，取兼容的最高版） |
| golang.org/x/sys | v0.38.0 | v0.41.0 |
| golang.org/x/net | v0.47.0 | v0.49.0（间接，同上受限） |
| google.golang.org/protobuf | v1.36.10 | v1.36.12 |

## 代码修复（只做确定无副作用的）

1. `node/node.go`：Node.Close() 某个控制器关闭出错时直接 panic，
   后面的控制器就关不掉了。改为记录日志、继续关闭其余控制器。
2. `core/sing/node.go`：生成 Shadowsocks 随机密码时忽略 rand.Read 错误，
   失败会用全零密码。改为返回错误。

审查过但**没改**的（拿不准逻辑，记录在此）：
- `core/xray/app/dispatcher/default.go` 有一处 panic（上游 xray 代码风格，改动风险大于收益）。
- 多处 `_ =` 忽略错误（删文件、写 masquerade 内容、解析 ed 参数等），多为无害场景。
- `conf/conf_test.go` 的 TestConf_Watch 写了 `select {}` 死等，测试永远跑不完（原项目问题）。

## 自我检验结果

- 基线构建（原代码）：通过，二进制 126MB。
- 升级后构建（全内核 tags：sing xray hysteria2 with_quic with_grpc
  with_utls with_wireguard with_acme with_gvisor）：通过，127MB。
- `go vet ./...`：干净（go 指令升到 1.27 后 json/v2 相关警告消失）。
- `go test`：cmd、common/task、conf 的 LoadFromPath 通过；
  conf 的 Watch 测试原项目写死等、node 的 lego 测试要连 Let's Encrypt
  （本环境网络超时），这两项无法在本环境验证，非本次改动引入。
- 二进制启动：`--help`、`version` 正常输出。
- 未做：真实面板对接联调、真实节点流量测试、race 构建。
  上线前建议先在测试机对接面板验证增删用户、流量上报。

## 构建方法

需要 Go 1.27：
```
GOEXPERIMENT=jsonv2 go build -tags "sing xray hysteria2 with_quic with_grpc with_utls with_wireguard with_acme with_gvisor" -o V2bX .
```
