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

## v0.1.2-wei 深度修复（2026-12-19）

审查后修复约 26 项，原则不变：稳字当头，三大内核不升。

### 危险/崩溃类
- 卸载确认答 n 仍继续删文件：已加 return。
- limiter AliveList/UUIDtoUID/UserLimitInfo/rules 并发读写：加锁；
  GetOnlineDevice 不再换 map 指针。
- LinkManager.CloseAll 无锁遍历 map（可 fatal）：快照后关。
- common/task 间隔变更时监控协程自我复制：捕获本轮 stop 通道；
  Interval 读写加锁，PushInterval 误赋 PullInterval 已改。
- 面板非法正则 MustCompile 崩进程：改 Compile，坏规则保留旧规则。
- 面板数据多处类型断言/空 matchs/BaseConfig 为 nil/interval 非法：安全解析。
- hy2 配置错误 Fatal、logger Panic、masquerade Fatal、xray 配置 Panic：
  改为返回 error 或记日志。
- 多节点启动部分失败后 Close 必 panic（nil controller）：清理已启动的。
- 配置热加载坏配置重载成空配置：先加载到临时对象，成功才替换并 reload。
- xray trojan 空 NetworkSettings 报错、vless 空 network：默认 tcp。
- sing shadowsocks 2022 短 uuid 切片 panic、DelUsers 未知类型 nil 调用：加防护。

### 流量/对接类
- sing ConnCounter Read/Write 用 Store 覆盖计数：改 Add。
- 三内核 Load-then-Store(0) 竞态少报：改原子 Swap 排空（DrainAbove，
  低于上报阈值放回继续累计）。
- 上报失败即丢：失败流量保留 pending，下次合并上报；
  删用户/删节点前先排空到 pending。
- etag/hash 在校验/解析前提交导致节点变更永久丢失：解析成功才提交；
  本地应用失败（删/加节点、增删用户）时重置 etag 下次重拉。
- 跨节点越权：hy2 改每节点独立鉴权表；sing uidMap 改 tag+uuid 键。
- 自定义 Name 时节点变更不重建 limiter 导致用户集冻结：始终重建；
  旧 limiter 删除顺序修正。
- 设备数限制可被并发新 IP 绕过：同时计本节点当前 IP 数。
- alive 拉取失败清零：失败返回 nil，保留旧数据。

### 证书/配置类
- 证书续期：CheckCert 错误被吞、Renew 未传现有私钥、路径占位符未展开：已修。
- 私钥文件 0644 改 0600（lego、自签、lego 账户文件）；
  自签 RSA 密钥 PEM 标签误写 EC PRIVATE KEY 已改；fd 泄漏已关。
- Include 远程配置完全不可用（scheme 判断写错）：已修，加超时/状态/大小限制。

### 依赖
- 升级：fsnotify v1.10.1、logrus v1.10.2、ntp v1.5.0、brotli v1.3.0、
  chi v5.5.0、go-jose v4.1.9、klauspost/compress v1.21.0、utls v1.8.2 等。
- x/crypto/x/net/x/text/x/sys 试升最新后全内核链接失败
  （sing-box http2 linkname relocation target not defined），
  退回兼容版 v0.48.0/v0.49.0/v0.34.0/v0.41.0。卡内核的漏洞仍修不了。

### 未动（记录）
- 动态限速整体是死的：任务创建后从未 Start，c.traffic 从未填充。
  启用需要真实面板联调验证，本次只加 nil 配置防护，不启用。
- dispatcher 对非法 destination 的 panic 为上游 xray 风格，未改。
- 真实面板对接、真实流量仍需实机测试（143 测试机）。

## v0.2.0-wei（2026-12-19）：三大内核彻底更新

Wei 同意后完成此前记录的「大工程」：把 fork 动态用户 API 移植到新版 sing-box。

| 内核 | 旧 | 新 |
|---|---|---|
| sing-box | wyx2685 fork v1.13.0-alpha.5 基底 | 上游 v1.14.10 + 移植 AddUsers/DelUsers（8 协议）、xtls/reality 替换、InboundManager.Remove、动态 inbound 启动适配；源码随仓库放在 `sing-box/` 子目录（go.mod replace ./sing-box） |
| xray-core | wyx2685 fork 20251202（v1.251202.0） | wyx2685 fork 20261210（8b958a12，含上游 v26.11.9） |
| hysteria2 | v2.6.4 | v2.14.1（修复旧版已披露漏洞） |

适配改动：hy2 salamander/ACL 新 API；xray dispatcher ExcludeForDomain/ExcludeForIP、删已移除包
（reverse/blackhole/headers）、SS IVCheck/CipherType_NONE；V2bX sing hook RoutedFlow、
box.Context 证书注册表参数；sing SS MultiInbound users 字段、reality PrivateKey ecdh 类型。

验证：全内核 tags 构建通过、go vet 干净、common/limiter/cmd 测试+race 通过。
143 独立测试实例（节点 91-95，xray VLESS Reality / hy2 核心 / sing VMess+Trojan+SS）
五协议实连出口正确、流量上报、用户增删同步（约 60 秒周期）均通过；测完已清理实例，
生产香港.3 与 V2bX-test 全程未动。注意：xray 新版 Reality 需较新客户端，
旧 sing-box 客户端握手失败，新版客户端正常。
