# V2bX 更新说明（2026-12-26）

> 当前版本 **v0.2.15-wei**。本文按时间顺序记录各轮工作，靠前章节（如「三大内核没升到最新」）是当时结论，已被 v0.2.0-wei 起的内核彻底更新取代，勿单独引用；现状以文末最新一节和 README 为准。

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

## v0.2.0-wei 生产事故与修复（2026-12-19 下午，持续排查中）

换生产香港.3（sing 内核 VLESS Reality，2750 用户）后一有连接就 OOM 崩溃
（anon-rss 460MB，706MB 内存机），已立即回滚 v0.1.2-wei，生产恢复正常。
测试实例（克隆节点 96）复现 + pprof heap 定位根因：

- **vision rawInput 类型不匹配**：旧 wyx2685/sing-vmess（2025-07）的 VisionConn
  把 TLS conn 的 rawInput 字段地址强转 *bytes.Buffer；新版 xtls/reality 的
  rawInput 是 *bytes.Buffer 指针（旧版是 bytes.Buffer 值）。强转后 io.ReadAll
  读垃圾内存永不 EOF，指数分配至 OOM。91-95 测试没覆盖 sing VLESS Reality
  所以漏检。
- 修复：上游 sing-vmess v0.2.9 vendoring 到仓库 `sing-vmess/` 子目录
  （go.mod replace），vision_utls 增加 xtls/reality Conn 识别，
  VisionConn.rawInput 按字段类型（指针/值）正确解引用，nil 时跳过。
- 复测：sing VLESS Reality 实连正常，10MB 下载 36MB/s，RSS 稳定 ~81MB；
  5 用户并发各下 2-6MB，流量分别上报误差 <0.5%，在线 5 人正确，无串号。

代码审查另发现并已修 P0：sing InboundManager.Remove 不关监听（1.14 inbound
无 Close()，清理在 child scope）→ 新增 Scope.CloseChild，Remove 真关监听，
Create 启动失败回滚注册，hook 无 limiter 时拒绝连接（防孤儿监听免费代理）。

P1/P2 修复进行中：协议层用户索引串号改 Service[string]、tuic/hy2 uid map
加锁、删用户断连、AddUsers 去重/状态提交顺序、xray 增删幂等、uidMap
成功后写、Controller 并发锁、compareUserList 补 DeviceLimit、hy2 socket
泄漏/panic 路径/选核确定性。全部修完+多轮测试后发补丁版再换生产。

### v0.2.1-wei 修复与复测结果（2026-12-19 下午）

P1/P2 一并修复：sing 协议 Service[string] 防串号/panic、tuic/hy2 uid map
加锁、删用户断现有连接、AddUsers 去重与状态提交顺序、xray 增删幂等、
uidMap 成功后写、Controller 任务串行化、compareUserList 补 DeviceLimit、
xray/sing 节点增删半成品回滚清理、hy2 socket 泄漏与 masquerade 可停、
hy2 删用户踢连接、panic 路径防护、选核确定性。

复测（修复版二进制，143 独立实例 + 生产）：
- sing VLESS Reality / xray VLESS Reality / hy2 核心 / sing VMess(WS+TLS) /
  Trojan / SS / sing Hy2 七协议实连 + 下载全通。
- 5 用户并发（sing VLESS、hy2、生产香港.3）流量分别上报误差 <0.5%，
  在线人数正确，无串号；20 并发下载全通，RSS 峰值 ~36-85MB 无 panic。
- 面板改 sing 节点端口 14562→14563 自动重载，新端口通、旧端口关（P0 验证）。
- 删用户约 60 秒同步后新连接被拒；限速 2Mbps 实测 ~246KB/s 生效。
- 生产香港.3 已换 v0.2.1-wei（2750 用户同步，5 用户并发下载全通，
  日志无 error/panic），旧版备份 /usr/local/V2bX/V2bX.bak-v0.1.2-wei-20261219144632。
- 测试节点 96-100（测试3-*，隐藏）与测试用户 6200-6204 保留。

已知限制：sing UDP 不限速、xray 上行不限速、hy2 per-user 限速视核心 API；
面板断连时重启进程仍需面板恢复（无本地缓存，既有行为）；流量上报响应
丢失可能重复计数（协议无幂等键）。

### 2026-12-19 15:53 代码推送与下一轮排查

- v0.2.1-wei 代码已推送 emperorkingdom/hello-world master
  （commit 67f4e602，含完整 sing-box/ 与 sing-vmess/ 子目录，
  install.sh 已指向 v0.2.1-wei）。GitHub Release v0.2.1-wei 待创建
  （tag 应指向 67f4e602，上传 V2bX-wei-linux-amd64.tar.gz，
  SHA256 09ec98442ade61fbf44f1b5ac450f48966f400136c130bb3ba5070a094a3a837）；
  Release 创建前一键安装链接的下载地址为 404。
- 下一轮（未发布、未上生产）本地修复：sing UDP 限速接通
  （common/rate PacketConn + hook 启用，含单测）、xray DispatchLink
  路径 reader 侧限速补齐、snell 用户索引越界防护。
  需先在测试实例验证 UDP 限速实测后再发 v0.2.2-wei。

### v0.2.2-wei（2026-12-19 下午，持续排查）

- sing UDP 限速接通（common/rate PacketConn + hook）；实测发现 P0：
  wrapper 未委托 FrontHeadroom/RearHeadroom，sing packet copy 分配
  无 headroom 缓冲，shadowsocks AEAD WritePacket ExtendHeader
  buffer overflow panic（限速用户一发 UDP 就崩进程）。已委托
  CalculateFront/RearHeadroom 并加单测；复测 SS UDP 限速 2Mbps
  实测约 0.96Mbps/方向（上下行合并），hy2 core/sing UDP 同样生效，
  SS TCP 限速约 250KB/s，hy2 TCP 限速约 250KB/s。
- xray DispatchLink 路径 reader 侧限速补齐；snell 用户索引越界
  防护 + 空名用户 metadata.User 未赋值修复（潜伏，V2bX 未生成
  snell 节点）。
- hy2 per-user 限速 bucket 缺失逃逸修复：UpdateUser/节点重载删
  bucket 后长连接不限速，LogTraffic 现场重建 bucket。
- sing/xray AddNode 对异核 Options（SingOptions/XrayOptions 为 nil，
  如只配 sing 核却有 xray 节点被 selector 回退接管）panic 修复：
  用默认选项。
- 启动失败退出码修复：面板不可达等启动失败原退出 0，systemd
  Restart=on-failure 不重启、节点永久下线；改 os.Exit(1)，
  实测坏面板退出码 1。
- 验证：143 独立实例七协议（xray VLESS、hy2 core、sing VMess/
  Trojan/SS/VLESS/Hy2）实连+3MB 下载全通（sing Reality 需新版
  客户端，sing-box 1.14.4 客户端握手失败、1.14.10 正常，生产
  v0.2.1 同样如此，非回归）；5 用户并发流量分别上报误差 <0.5%；
  设备限制 1 实测第二 IP 被拒；重启恢复用户重同步+实连正常；
  race 定向测试全过（全量挂起主因 conf TestConf_Watch select{}
  死等 + 冷缓存编译撑爆 /tmp，非代码问题）。
- 测试节点 101-107（测试4-*，隐藏）保留；生产换版见下。

### v0.2.3-wei（2026-12-19 傍晚，三路排查修复）

- **P0：xray Shadowsocks 2022 密钥长度**（core/xray/inbound.go）：
  SS2022 方法的 server key 按方法要求长度派生/校验，修复此前
  长度不符导致 xray SS2022 节点无法正常建立的问题（含单测）。
- **在线上报错误透传 + 上报移出锁**（api/panel/user.go、node/user.go）：
  ReportNodeOnlineUsers 失败不再被吞、错误向上透传；上报网络调用
  移出用户锁，避免面板慢响应时长时间持锁阻塞用户同步（含单测）。
- **用户全到期不删除**：节点用户列表变空（全部到期/被删）时正确
  清空内核用户，不再残留旧用户可继续连接。
- **证书续期重载**：ACME 续期后触发节点重载加载新证书；证书路径
  展开（~ 等）；私钥原子写（临时文件+rename），避免写一半损坏。
- **xray 空 settings panic**：节点 settings 为空/缺字段时不再 panic。
- **SS uid 串号**：Shadowsocks 用户标识映射修复，避免多用户流量/
  在线串到他人。
- **DelNode 幂等**：重复删除不存在的节点视为成功，节点重载中途
  失败重试不再卡死；DelUsers 对已删节点同样幂等。
- **流量上报防双计**：上报失败/重试路径防重复计数。
- **hy2 审计规则**：hysteria2 核心域名审计规则接通，命中规则的
  连接被断开（此前 hy2 不执行审计）。
- **多开冲突**：同 tag 节点重复 AddNode 明确报错，不再静默合并
  用户到第一个节点；核心名重复配置启动时报错。
- **limiter / config 校验 / 泄漏修复**：limiter 并发与 bucket
  生命周期、config 字段校验（核心类型/节点配置非法值启动报错
  而非运行时 panic）、连接与 goroutine 泄漏修复一批（含新单测：
  api/panel、node、limiter、conf、core/xray、common/rate）。
- **vmess 默认选核改 sing 优先**（core/selector.go）：新版 xray
  拒绝 VMess security=auto，sing 正常；未指定 Core/CoreName 的
  vmess 节点默认走 sing，xray 为回退。vless/trojan/shadowsocks
  仍 xray 优先、hysteria2 仍专用核优先。配置里显式指定 Core
  的节点不受影响。
- 验证（2026-12-19 傍晚，143 独立测试实例，生产与 V2bX-test 未动）：
  全内核构建 + `go vet` 干净；新单测全过，定向 race
  （api/panel、node、limiter、core/xray、common/counter、
  common/rate）全过。11 节点同实例启动（测试4 101-107 +
  测试A xray Trojan/SS/SS2022 113-115 + 新建 0 用户节点 116，
  group 无用户，正常监听）：xray VLESS Reality、hy2 专用核、
  vmess（未指定 Core，默认 sing，实连通）、sing Trojan/SS/
  VLESS Reality/Hy2、xray Trojan/SS、**xray SS2022
  （2022-blake3-aes-128-gcm）实连 + 1MB 下载通**（P0 修复验证，
  旧版 bad key 崩进程）。5 用户并发下载 2-6MB，面板流量分别
  上报误差 <0.3%、无串号。hy2 审计：面板 block 路由
  speed.cloudflare.com 后 hy2 专用核断连（curl 失败 + 日志
  access domain reject by rule），example.com 正常；撤路由恢复。
  证书重载：换新自签证书文件 + 面板改端口触发节点重载后，
  Trojan 节点改监听新端口并出示新证书（指纹变更确认）；
  ACME 每日续期任务本身未等满周期实测，续期后重载走同一
  DelNode/AddNode/AddUsers 路径。日志无 panic。
- 生产香港.3 已换 v0.2.3-wei（2026-12-19 18:03 CST，2750 用户
  同步，2 测试用户实连 2MB 下载全通，日志无 error/panic；
  v0.2.2 备份 /usr/local/V2bX/V2bX.bak-v0.2.2-wei-20261219180320）。
  测试节点 116（测试5-0用户SS，隐藏）保留。

### v0.2.4-wei（2026-12-19 晚，已知未修清单清仓）

- **UDP 设备限制/在线统计绕过**：sing packet 与 xray SS UDP 此前传
  countOnline=false，UDP-only 用户不占设备数、不进在线上报，连带
  削弱跨节点 alive。三处调用点翻转；limiter 参数 noSSUDP 改名
  countOnline，空 IP 不计数，首 IP 被拒改 CompareAndDelete 防误删。
- **hy2 OverLimit 误杀**：删掉 per-user 单 bit 标志（同用户合法设备
  会被违规设备的标志误杀整条 QUIC 连接）。设备限制前移到
  Authenticate（身份精确），逐请求设备+域名规则走新增
  limitOutbound 同步拒绝单流。含单测（跨用户不误杀、域名规则）。
- **CertMode none 明文降级**：默认值改 ""（未配置）与显式 "none"
  区分；TLS 节点未配 CertConfig 打 Error、显式 none 打 Warn，
  新增 CertConfig.AllowPlaintext 消音（CDN 回源场景）。不拒绝启动。
- **lego DNSEnv 全局注入**：包级互斥 + 快照恢复包住 provider 构造，
  凭据不再泄漏/串扰（exec provider 脚本需自带凭据，见代码注释）。
  依赖"泄漏复用"的配置（节点没配 DNSEnv 靠别的节点）会失效。
- **面板 DNS 路由**：sing/hy2 收到面板 DNS 打 Warn 不再静默丢弃；
  未知 route action 打 Warn；xray 改 per-tag 注册表合并写文件
  （多节点 DNS 不同不再每 5 秒全量重载循环）、坏 DNS 降级默认
  不再拖死节点、原子写文件。sing/hy2 真支持面板 DNS 未做
  （sing DNS 固化于 box 创建，需静态 OriginalPath）。
- **面板断连在线丢失**：新增 pendingOnline 与流量对称，断连期
  在线 IP 并集补报（恢复首周期可能高估一周期）；GetUserAlive
  失败返回 error 打日志但不阻断 node/user 应用，启动时降级。
- **pull 挂死 121 秒**：30s×4 次尝试改单次上限 10s、仅 GET 非
  超时错误重试一次（POST 永不重试，防流量双计）；resty 日志与
  checkResponse 错误脱敏 token（此前明文进日志）。
- 附带：GetUserList 失败时 ResetNodeEtag（节点变更不再永久丢失
  在 304 后）；Start 时 node 为 nil 守卫。
- 验证：构建+vet 干净；limiter/hy2/api-panel/node 新单测+race 过；
  143 独立实例（节点 101-107）hy2/SS 实连下载通，hy2 设备限制
  实测第二 IP 认证被拒、第一 IP 不受影响，日志无 panic。
  生产已换 v0.2.4-wei（19:03 CST，2750 用户，实连 2MB 通，v0.2.3 备份在 143）；V2bX-test 未动。GitHub 推送审批超时未执行，Release 待建，一键链接暂 404。

### v0.2.5-wei（2026-12-19 晚，候选清单攻坚）

- **动态限速接通**（原死功能）：任务真正 Start、`c.traffic` 在新鲜 drain
  时填充（pending 重试不重复计数）；配置校验（阈值/限速/过期任一 ≤0
  禁用并打 Error，Periodic 钳 5s-1天）；reload 不再重置累积；删危险
  死函数 AddDynamicSpeedLimit（会抹掉用户静态限速/设备限制）。
  默认关，生产配置未开；测试实例实测阈值 1MB 限 1Mbps 精确生效。
- **Close 与在途 report 竞态**：reportMu 单飞 + reportWG，Close 等在途
  上报完成（含失败 merge 回 pending）再 drain/final report/DelNode，
  流量不再静默丢失；Close 幂等。代价 Close 最坏多等约 10s。
- **GetUserList 连接复用**：流式解码后排空尾巴再 Close，连接回空闲池
  （此前每轮 pull 新建 TCP+TLS）；≥400 错误摘要不再丢失。
- **pull/push 间隔下限**：NormalizePanelInterval（≤0→60s、<5s→5s、
  >24h→24h），interval 解析防溢出回绕；common/task 兜底 1s。
- 附带：etag/hash 数据竞态加锁；GetUserList JSON 改顶层结构解析
  （防误匹配嵌套 "users"）；Controller.Start 失败泄漏 limiter 补删；
  assembleURL 把 http:// 压成 http:/ 修复；lego 真 ACME 测试加门控。
- **sing/hy2 面板 DNS 真支持评估：本轮不做**。sing 无运行时换规则 API，
  真支持需给 fork 加 DNS 热替换（敏感区）或全量 reload（断连+面板
  不可达进程退出），且面板 DNS 是 xray 格式需语义翻译；hy2 原理可行
  但需先确认面板实际下发内容。当前 Warn 丢弃保留，不静默。
- 验证：vet 干净，node/api-panel/limiter/common-task 单测+race 过；
  143 独立实例七节点（101-107）实连下载全通、5 用户并发上报正常、
  动态限速实测生效、日志无 panic。生产已换 v0.2.5-wei（19:54 CST，
  2750 用户，实连 2MB 通，v0.2.4 备份在 143）；V2bX-test 未动。
  GitHub 推送审批再次超时（v0.2.4+v0.2.5 代码均未推），Release 待建，
  一键链接暂 404。包 SHA256
  724c8ce3e47406df37bcc546c4478adf00c13ec4afc01fc86a73e3602a706127。

### 未发布（hy2 面板 DNS 真支持，2026-12-19 晚）

- **hy2 面板 DNS 路由已实现**（此前 Warn 丢弃）：面板当前实际下发为空
  （v2_server_route 0 行），无 DNS 时链路与旧版逐字节一致、零行为变化。
  实现走 hysteria extras 的 PluggableOutbound 管线（core/hy2/dns.go）：
  命中域名 → 面板指定 resolver（UDP/TCP/DoT/DoH/localhost 均可）→
  ACL/direct；未命中 → 原链路（本地 resolver 配置/系统 DNS）不变。
  DNSMap 按路由顺序首命中；DNSJson（xray 格式）优先于 DNSMap，
  servers[].domains 分流、无 domains 的首个 server 作默认（其余忽略
  并 Warn）、hosts IP 钉死支持。域名规则支持 domain:/full:/keyword:/
  regexp:/裸词（xray 裸词=子串语义）；geosite:/ext:/fakedns/quic/h2c/
  expectedIPs 不支持，逐条 Warn 跳过，坏条目永不拖死节点。
- **失败回退（稳字当头）**：面板 resolver 无结果（超时/NXDOMAIN/坏
  服务器）时请求自动回退原链路解析，只多约 2-4 秒延迟，不会因面板
  DNS 写错把域名打死（对齐 xray 试下一个 server 的语义）。
- **sing 评估（本轮不做）**：sing DNS 固化于 box 创建、无 per-node
  运行时换规则 API，真支持需 fork 热替换或全量 reload（断连风险），
  维持 Warn 丢弃 + OriginalPath 静态配置。
- 验证：core/hy2 单测新增 6 个（匹配语义/DNSMap 分流/失败回退/
  DNSJson 默认+hosts/无 DNS 零改动/地址形式）+ race 过，vet 干净；
  143 独立实例全栈实测（假面板下发 dns 路由 + UDP 假 DNS 记录查询 +
  sing-box hy2 客户端）：命中域名仅经面板 DNS 解析成功、未命中走
  默认且假 DNS 未收到查询，测完清理，生产与 V2bX-test 未动。
  未推 GitHub、未换生产。

### v0.2.6-wei 候选（2026-12-19 晚，异常数据 fuzz + 泄漏长跑 + 性能剖析，未发布未上生产）

- **P0：面板返回 `{"data":null}` 崩进程**（api/panel/user.go）：
  jsontext 的 key token 被 PeekKind 作废后又被读取，panic。
  FuzzDecodeUsersJSON 首轮即命中（语料已入库 testdata）。先取
  key 字符串再 Peek。
- **P0：13 字节 msgpack 用户列表 OOM 崩进程**：vmihailenco/msgpack
  slice 解码按声称长度预分配且其 alloc-limit 守卫上游写错
  （`flags&8 != 1` 恒真），声称 40 亿用户 → 试图分配 160GB
  fatal。改手动解码：响应体上限 32MB、迭代式嵌套深度预检
  （≤128，防 Skip 递归爆栈）、用户数上限 100 万校验后才分配；
  msgpack 缺 "users" 字段改报错（此前解成空列表删光所有用户，
  与 JSON 路径对齐）。JSON 路径加 32MB 流式上限+用户数上限。
- **面板响应体上限**（api/panel/panel.go）：resty
  SetResponseBodyLimit 32MB（此前 60MB 节点配置建 126 万条审计
  规则、堆 +420MB）；body-too-large 不重试；NodeID≤0 启动报错。
- **审计规则上限**（limiter/rule.go）：域名/协议规则各 ≤10000、
  单模式 ≤4096 字节，超限保留旧规则报错。
- **用户行清洗**：空/超长（>1024）/重复 UUID 行丢弃并记日志，
  其余正常同步；alive 负数钳 0（此前可绕跨节点设备限制）；
  ReportUserTraffic 重复 UID 累加而非覆盖。
- **conf/json5**：json5 prep 此前无界读入（调用方 10MB
  LimitReader 只限读出不限读入），远程 Include 可 OOM；现
  10MB 上限报错。ReportMinTraffic/DeviceOnlineMinTraffic 钳
  [0, 2^40]（负数/溢出曾使零流量用户每周期上报）。
- **性能**：hy2 UntraceStream O(在线用户数) 持锁扫描 →
  反向映射（1000 用户 42.6µs→0.53µs）；hy2 LogTraffic 缓存
  counter + 单次查表（1.84µs→0.11µs，5→1 allocs）；limiter
  CheckLimit 同 IP 快路径（352→174ns，6→1 allocs）；
  format.UserTag 去 Sprintf；sing hook / xray dispatcher
  LoadOrStore 改 Load 先行免抛弃分配。CheckDomainRule 实测
  100 条规则 0.3µs，未做合并正则（收益小风险大）。
- **泄漏长跑**：进程内 churn 单测（limiter 重建/用户增删/
  在线排空/counter/task 启停/hy2 流追踪）goroutine 与堆无增长；
  本地假面板 e2e：sing vmess + xray vless + hy2 三节点每 5 秒
  改端口重载+用户集轮换+垃圾连接循环 160 秒（约 95 次重载），
  RSS 75.6→79MB 后平台（后 100 秒 78.4-79.4MB），线程 9、fd 10
  恒定，0 panic。
- 新增 fuzz：FuzzDecodeUsersJSON / FuzzDecodeUsersMsgpack /
  FuzzPanelResponses / FuzzConfUnmarshal / FuzzTrimNodeReader
  （本轮各跑 30-50 秒，合计约 200 万次执行，除上述 P0 外无
  新崩溃）+ 异常回归测试与 benchmark。构建+vet 干净，全包
  测试过（conf TestConf_Watch 原项目死等除外），定向 race 过。
  未推 GitHub、未换生产、未动 V2bX-test。

### v0.2.6-wei 发布（2026-12-19 晚）
- 含上两段全部内容：hy2 面板 DNS 真支持 + fuzz 双 P0 修复 +
  响应上限/规则上限/用户清洗 + 性能优化。面板当前无 DNS 路由
  下发，hy2 DNS 为零改动路径；将来下发即自动生效，失败回退
  默认解析。一键安装脚本 install.sh 已指向 v0.2.6-wei
  （Release 资产 V2bX-wei-linux-amd64.tar.gz）。

### v0.2.6-wei 生产验证（2026-12-19 晚，2026-12-19 22:10 按 143 实据补录）

- 发布前验证（已记录，见上两段）：全内核构建 + `go vet` 干净；
  fuzz 五入口合计约 200 万次执行无新崩溃；hy2 面板 DNS 全栈
  实测（假面板 + 假 DNS + sing-box hy2 客户端）命中/未命中/
  失败回退均正确；泄漏长跑约 95 次节点重载 RSS 平台、fd/线程
  恒定、0 panic。面板当前无 DNS 路由下发，生产 hy2 链路为
  零改动路径。
- 生产香港.3 已换 v0.2.6-wei（2026-12-19 20:33:32 CST 重启，
  2750 用户同步，节点 86 监听 14452；据 143 journal 与
  v0.2.5 备份文件时间戳 20:33:32 补录）。20:33–21:43 运行期
  journal 无 error/warning/panic。旧版备份
  /usr/local/V2bX/V2bX.bak-v0.2.5-wei-20261219203332。
  注：该二进制未注入版本号（日志显示 TempVersion）且未 strip
  （约 146MB），v0.2.7 起恢复 ldflags 版本号 + strip。
- 待补：v0.2.6 换版当时的测试用户实连/下载记录本地与 143
  日志均无据（journal 仅启动行），未编造；V2bX-test 未动
  （其进程自 12:54 起未重启）。

### v0.2.7-wei（2026-12-19 晚）

- ACME 续期 8 类 bug 修复（node/lego.go、node/cert.go、
  node/task.go、core/hy2/config.go 等）：① issuer-first 全链
  按 leaf 判断过期/域名，不再误判 CA 证书；② 证书新鲜但私钥
  缺失/损坏/不匹配、或证书域名与配置不符时改走 fresh Obtain
  自愈（旧代码报「无需续期」节点一直坏到临期）；③ Renew 域名
  变更不再为旧域名无限续期；④ ACME 返回不匹配 cert/key 对
  拒绝落盘；⑤ 写证书失败回滚已换的私钥，磁盘上始终是匹配对，
  ACME/写失败保留旧文件、运行节点继续用旧证书；⑥ 坏路径
  （CertFile/KeyFile 不可写等）在烧 ACME order 前校验拒绝；
  ⑦ DNSEnv 注入持有整个 Obtain/Renew 操作（懒读 env 的
  provider 在 Present 时仍可见）+ 并发节点隔离、事后恢复，
  不再泄漏/串扰凭据；⑧ lego 账户文件路径防 Email 含分隔符
  迁出目录 + 原子保存与损坏恢复。启动时损坏证书对同步
  re-obtain（否则 AddNode 先失败、续期任务不存在），可加载
  但已过期不阻塞启动等 ACME。续期成功后重载节点加载新证书，
  重载 AddNode 失败不 panic；hy2 GetCertificate 失败回退
  上次好证书。
- 面板/节点边界一批：hy2 Up/Down Mbps 钳制（ClampMbps，防
  溢出回绕成不限速）、审计/DNS 规则数量上限、msgpack 与 JSON
  用户解码等价性测试、fuzz 语料补充（api/panel、conf、
  core/sing、core/xray、limiter、node）；sing-box snell
  inbound 用户索引防护；go.mod/go.sum 同步。
- 生产香港.3 已换 v0.2.7-wei（2026-12-19 21:43:56 CST，
  2750 用户同步，journal 无 error/warning/panic；v0.2.6 备份
  /usr/local/V2bX/V2bX.bak-v0.2.6-wei-20261219214356）。
  代码已推 GitHub master c6485568（21:49 CST 快照，含上述
  ACME 修复；生产二进制构建于快照前，ACME 修复实际随
  v0.2.8 进入生产）。install.sh 指向 v0.2.7-wei。V2bX-test
  未动。待补：v0.2.7 换版当时实连记录无据，未编造。

### v0.2.8-wei（2026-12-19 晚，配置/面板边界 + 性能一批）

- 配置边界：空 Cores/Nodes 启动即报错（旧版打「Nodes started」
  空转不服务，常见于顶层键拼写错误）；未知 core Type 在配置
  加载时带值报错、Name 去空白；配置文件/Include 超 10MB
  明确报错（不再截断成 JSON 解析失败）；嵌套 Include 明确
  拒绝（旧版静默忽略留下半空节点配置）；SpeedLimit/设备/
  连接限制钳 [0,1e6]，limiter Mbps→bytes 乘法前钳制（旧版
  超大值溢出成负速率被当不限速）；Log.Level 大小写/空白/
  "warning" 归一化，未知值 Warn 并用 info（旧版静默停在
  info）；conf TestConf_Watch 死等 select{} 修复为有界等待
  真重载，全包测试可跑；watch 日志改 logrus。
- 选核/节点组合边界：selector 重复 core 名在构造前检查
  （旧版构造后才发现、泄漏已建 core）、启动失败回滚已启动
  core；协议与 core 不匹配（如 vless 节点钉 hysteria2 核）
  在三核 AddNode 入口明确拒绝（旧版 nil 解引用 panic，
  hy2 甚至先绑 UDP 端口再崩）；异核 Options 为 nil 用默认
  选项；重复节点检测按 panel.New 同样方式归一化身份
  （大小写/尾斜杠/v2ray→vmess/host 大小写），自定义 Name
  与他人生成 tag 撞车同样拒绝（旧版会删掉对方 limiter
  拒绝其全部连接）。
- 面板同步边界：节点配置端点失败不再阻断用户同步（旧版
  面板间歇 500 时到期/超流量用户一直保留访问）；证书重载
  失败重置 node etag 而非 user etag（旧版用户列表 diff 为空、
  重建 inbound 零用户永不补回）；sing hook 拒绝日志限频
  （logthrottle，防限速用户/扫描器重试刷爆日志，级别保持
  Error 以免默认级别下不可见）；面板失败日志限频。
- 性能：msgpack 用户行重复键检查改栈数组线性扫描（免每用户
  map 分配）、JSON 用户流式解码免整对象拷贝重扫、流量合并
  改 index-map+值切片、UID→UUID 小批量线性扫描免全表建图、
  无累积流量时跳过全用户集构建；ReportUserTraffic 请求体
  显式设 JSON Content-Type。
- 新增测试：boundary 系列（api/panel、conf、limiter、node）、
  selector、loglevel、cert_renew_sim（假 ACME+注入时钟模拟
  续期全路径）、hy2 cert_reload；node lego 真 ACME 测试
  门控（V2BX_LEGO_TEST）。
- 验证：全内核 tags 构建 v0.2.8-wei + `go vet ./...` 干净 +
  全包测试全过（conf TestConf_Watch 已修可跑，node lego 真
  ACME 门控跳过）。143 独立测试实例（节点 101-107，1502
  用户/节点）七协议（xray VLESS Reality / hy2 专用核 /
  sing VMess WS+TLS / Trojan / SS / sing VLESS Reality /
  sing Hy2）实连各下载 2MB 全通，5 测试用户并发各下载
  3MB 全通，RSS 约 70MB，日志无 error/panic；测完已停
  实例并清理客户端配置，V2bX-test 未动。
- 生产香港.3 已换 v0.2.8-wei（2026-12-19 22:07:52 CST，
  2750 用户同步；v0.2.7 备份
  /usr/local/V2bX/V2bX.bak-v0.2.7-wei-20261219220752，
  失败可回滚）。2 测试用户并发实连各下载 2MB 全通
  （约 0.63/0.66s），流量/在线上报正常（2 用户），
  journal 无 error/warning/panic，V2bX-test 未动。
  install.sh 指向 v0.2.8-wei，包
  V2bX-wei-linux-amd64.tar.gz SHA256
  3088f8115123dfb5ee09293c53f6245e3d9d017c5dca8f27a1aabaac4b1d6df0。

### v0.2.9-wei（2026-12-19 晚，并发竞态 + 资源上限 + 异常注入）

- **限速 bucket 并发竞态**（limiter）：同用户并发首连各自创建
  bucket 并各自使用，有效速率按竞态连接数倍增。改
  LoadOrStore/CAS 收敛到单 bucket，速率变更原子替换。
- **在线表竞态**（limiter）：CheckLimit 与在线排空
  （GetOnlineDevice）/删用户（UpdateUser）无同步，IP 可加进
  已被排空/删除的孤儿 map，在线不上报、设备数不计。加
  onlineMu 串行化（锁序 mu→onlineMu，alive 读取在锁外）；
  OldUserOnline 改 uid|IP 键（同 NAT 双用户互覆条目致重连
  误拒，且异 uid 旧条目曾短路设备检查）。
- **节点级 DeviceLimit 死配置接通**：LimitConfig.DeviceLimit
  （IPLimit）此前只解析钳制从不执行，现按节点/用户较小非零
  生效（同 SpeedLimit 语义）；ConnLimit 仍无执行路径，设置时
  启动打 Warn 明示忽略，不再假装有上限。生产配置未设
  LimitConfig，无行为变化。
- **动态限速 hy2 长连接**：UpdateDynamicSpeedLimit 删除缓存
  bucket，hy2 LogTraffic 缺 bucket 预检改查
  SpeedLimitApplies（含动态限速），动态-only 限速对长连接
  生效（此前永不重建 bucket）。
- **周期任务 panic 恢复**（common/task）：monitor/report/
  renew/speedchecker 任一 panic 此前崩全进程所有节点；现
  recover+记日志（堆栈 debug 级），下周期重试。
- **monitor 单飞 + 并行拉取**：nodeInfoMonitor 加 TryLock
  单飞（重启与慢拉取重叠时旧数据乱序应用/etag 互吃）；节点
  配置/用户/alive 三接口并发拉取，慢面板单周期最坏约
  30s→10s（过期用户更快下线）。应用失败日志（坏规则/坏
  证书/端口冲突每轮重试）改限频；pendingOnline 上限
  （每用户 4096 IP、总 20 万，面板长断不无界增长）；alive
  map 远超用户数时裁剪到已知 uid。
- **面板异常数据**：tls/security 非法值（如 3）拒绝同步
  （此前三核当明文，TLS/Reality 节点静默降级 cleartext）；
  routes 总数上限 20000、action_value 上限 4096、未知
  action 告警按类型聚合（此前每条一条日志刷屏）；
  sanitizeUsers 丢行告警限频。
- **xray 删用户墓碑**：LinkManager CloseAll 后保留墓碑条目，
  删用户前已过 limiter 检查的在途连接 AddLink 失败被拒，
  不能复活/泄漏；AddUsers 成功后 CAS 重置墓碑。dispatcher
  拒绝日志限频（limited/no-limiter/domain/protocol，同 sing
  hook）；AddUsers/GetUserManager/remove* nil 防护；面板 DNS
  注册移到 AddNode 成功后（失败不再残留共享 DNS 注册表）。
- **sing 类型断言防护**：AddUsers 先比对 inbound Type，
  DelUsers 类型不匹配只做本地清理，不再 panic。
- **selector 同 tag 并发 AddNode**：预留表 + 预留后复查，
  并发同 tag 恰一成功（此前 check-then-act 双注册）。
- **hy2 资源/日志**：masquerade TCP http.Server 加
  ReadHeader/Idle 超时与 MaxHeaderBytes（slow-loris 占
  fd/goroutine）；证书重载按文件 stamp 缓存（每握手解析
  X509 可被握手洪泛打 CPU/IO，损坏对也缓存 stamp 回退旧
  证书）；AddNode 旧节点关闭移出 h.mu（masq shutdown 秒级
  阻塞曾卡住所有 hy2 节点 AddUsers/流量）；LogTraffic/
  serverLogger limiter 错误日志限频；limitOutbound nil
  RequestInfo 防护。cmd 配置重载与信号关闭加互斥。
- 新增测试：limiter 并发 bucket 单例/在线排空竞态/节点
  DeviceLimit/NAT 双用户/动态限速、task panic 恢复与重启
  churn、monitor 并行拉取与单飞、alive 裁剪、pending 上限、
  用户集剧变 diff、selector 并发同 tag、LinkManager 墓碑与
  并发、hy2 证书 stamp 缓存与流追踪 churn、panel 非法
  security/routes 上限。CheckLimit 同 IP 快路径 162→179ns/op
  （onlineMu），可接受。
- 验证：全内核 tags 构建 v0.2.9-wei（ldflags 版本号 +
  strip）+ `go vet ./...` 干净 + 全包测试全过 + 定向 race
  （api/panel、node、limiter、core、core/hy2、core/sing、
  core/xray、dispatcher、common/task、counter、rate，全
  tags）全过；FuzzAuditRouteParsing 30s 无新崩溃。143 独立
  测试实例（节点 101-107 + 113-116，11 节点）十协议
  （xray VLESS/Trojan/SS/SS2022、hy2 专用核、sing VMess/
  Trojan/SS/VLESS Reality/Hy2）实连各下载 2MB 全通，5 用户
  并发各下载 3MB 全通，RSS 约 85MB，日志无 panic，测完已
  停实例，V2bX-test 未动。
- 生产香港.3 已换 v0.2.9-wei（2026-12-19 22:32:20 CST，
  2750 用户同步，监听 14452；v0.2.8 备份
  /usr/local/V2bX/V2bX.bak-v0.2.8-wei-20261219223219，失败
  可回滚）。2 测试用户并发实连各下载 2MB 全通
  （约 0.38/0.52s），22:33 流量/在线上报正常（2 用户），
  journal 无 error/panic，V2bX-test 未动。
  install.sh 指向 v0.2.9-wei，包
  V2bX-wei-linux-amd64.tar.gz SHA256
  e2f83a529356df84feed59ef6a50b4b0ea35f12ab8eb0f2b122fb9ca1112f6dd。

### 未发布（信号/时间/磁盘/IPv6/大用户量/极端配置，2026-12-19 晚）

- **信号/退出**：配置重载与关机改 lifecycleGate 闩锁，关机开始后
  排队的重载不再复活节点/内核与退出竞态；关机中第二个
  SIGINT/SIGTERM 强制退出（此前被 Notify 吞掉，只能等 systemd
  超时 SIGKILL）；Node.Close 改有界并行（8），多节点+面板已死时
  关机不再约 20 秒/节点串行；重载时应用 Log.Level（Output 变更
  打 Warn 需重启）；启动失败退出前关内核。
- **IPv6/地址**：ListenIP/SendIP 配置加载时规范化校验（去 []、
  空 ListenIP 回默认、主机名/拼写错误/zone 明确报错）——此前
  xray 把非 IP 的 ListenIP 当域名、IP 为 nil，静默监听全部网卡；
  未指定 SendIP（0.0.0.0/::，含默认值）规范化为未设置，不再把
  xray DNS 限制成仅 A 或仅 AAAA；sing/hy2 设置 SendIP 打 Warn
  明示忽略（此前假装钉出站）；hy2 formatAddress 改 JoinHostPort
  （[::1] 不再拼成 [[::1]]）；xray inbound 二次校验。
- **配置极端值**：扁平 per-core 选项（EnableDNS/EnableTFO/
  MultiplexConfig 等）在未写 Core 时终于真正解析（此前 selector
  重解析 RawOptions 时 Core 仍为空、什么都没解析，单核更是从不
  解析，配置被静默忽略），嵌套 XrayOptions/SingOptions 对象优先；
  EnableDNS + 默认 DNSType=AsIs 不再是空操作（隐含 UseIP）；
  sing Brutal Mbps 钳制；xray ConnectionConfig 超时/BufferSize
  钳制（int32 乘法溢出/每连接 GB 级缓冲）。
- **时间/时钟**：动态限速过期改单调时钟截止（NTP 跳变不再提前
  解除/长时间延长）；hy2 日志限频改单调 Sub（时钟回拨不再
  长时间吞错误日志）；common/task SetInterval 立即唤醒重算
  （缩短间隔不再等旧间隔走完），间隔上限 7 天；自签证书
  NotBefore 回拨 1 小时、随机序列号、IP（含 IPv6）域名写 IP SAN、
  空域名明确报错。
- **磁盘**：Log.Output 文件日志 100MiB 轮转+1 备份（此前无界
  增长直至磁盘满拖死证书/DNS/geo 写入），自动建父目录；geo
  下载超限明确报错（此前静默截断）、Sync/Close 错误检查（磁盘
  满不再把截断文件 rename 覆盖好库）、负 GeoUpdateInterval 不再
  每次重载重下；xray DNS 原子写改唯一临时名+fsync+失败清理。
- **大用户量**：mergeOnlineMaps 单源无重复/未超限时零拷贝返回
  （此前每上报周期每用户一个 seen map + 全量拷贝，10 万在线
  用户时纯 GC 压力；基准约 1.7ms/op），多源去重改单 map。
- 验证：全内核 tags 构建 + `go vet ./...`（含全 tags）干净 +
  全包测试全过 + 定向 race（node/limiter/cmd/common-task/
  core-hy2/core）全过；坏 ListenIP 配置实测退出码 1 并给出
  明确错误。未部署生产、未推 GitHub、未动 install.sh 版本号。
  注意行为变化：ListenIP 写主机名的旧配置将启动报错（改写 IP）；
  SendIP=0.0.0.0/:: 视为未设置。
- 已发布 v0.2.10-wei：生产香港.3 2026-12-19 23:17 CST 换版，
  2750 用户同步，实连出口正确、2MB 下载 200，journal 无
  error/panic；v0.2.9 备份在 143 可回滚。代码推 GitHub
  master 030b6d11，包 SHA256
  02ba925e100ae386321a12a97fc266dd85fb2389de2e4d2cc76b670ae0e8d7f0。

## v0.2.11-wei（2026-12-19 深夜）

攻此前记录的四项未修：

- **SIGHUP 语义**：此前 Go 默认动作直接终止进程（systemd reload/
  logrotate/运维习惯发 HUP 会断全部用户）。现在 SIGHUP 走与配置
  watcher 相同的串行 reloadFromDisk 路径：坏配置保留旧配置不
  重启，`--watch=false` 时同样生效，关机中忽略。
- **配置目录 watcher 重加**：此前 fsnotify 盯父目录 inode，整个
  /etc/V2bX 目录被 rename 替换后继续盯旧 inode、之后改配置再
  也不触发。现在每 2 秒核对目录身份（os.SameFile），消失/被
  替换时重加 watch 并补一次 reload；可选 DNS 目录不存在不再
  阻止启动，出现后自动加。含目录替换回归测试。
- **sing/hy2 SendIP 真钉出站**（此前仅 warn 忽略，出口静默走
  默认源地址）：sing 每节点动态 direct outbound
  （inet4/6_bind_address）+ fork 路由 per-inbound 钉选（只覆盖
  默认出站，显式 route 规则 reject/hijack/指定出站保持原义），
  DelNode 清理映射与 outbound，重复 AddNode 幂等、SendIP 变更
  替换；hy2 默认/自定义 direct outbound 绑源 IP 且强制地址族
  （防另一族泄漏），socks5/http 出站与 SendIP 组合、显式
  bindIPv4/6/bindDevice 与 SendIP 冲突均明确报错。
  `origin`/`srcip` 在 sing/hy2 明确拒绝（xray 保持原义）。
- **xray/sing 文件日志轮转**：轮转 writer 抽到 common/logrotate
  （100MiB + `.1`，按解析后路径去重+引用计数，access=error/
  多 core/顶层同路径共享一个 writer，符号链接轮转真实目标）；
  xray 注册 LogType_File creator（0600、时间戳前缀不变、路径
  不可写仍在 core 构造时报错、失败回退 stderr）；sing fork 加
  LogWriter 透传注入（文件模式格式不变：无颜色、时间戳语义
  不变），Close 时释放。
- 验证：全 tags 构建 + `go vet ./...` 干净 + 全包测试全过；
  143 独立实例（节点 101/102/106/107）实测：SIGHUP reload
  成功、坏配置 HUP 保留旧配置且节点不断、恢复配置 watcher
  自动 reload；sing VLESS(106,SendIP) 实连出口 143.20.156.133
  且日志确认走 v2bx-sendip outbound；hy2(102,SendIP) 本机
  客户端实连出口正确；顶层/sing/xray 三种文件日志均按预期
  创建写入（xray 0600）。测试实例已停并清理，V2bX-test 未动。
- 已发布 v0.2.11-wei：生产香港.3 2026-12-19 23:54 CST 换版，
  2750 用户同步，实连出口正确、2MB 下载 200，journal 无
  error/panic；v0.2.10 备份
  /usr/local/V2bX/V2bX.bak-v0.2.10-wei-20261219155424 可回滚。
  包 SHA256
  d30d78cc92a8a11448fcc8cadcd4cedd33621d6b33d6427cb8b4ab733db7566d。

## v0.2.12-wei（2026-12-20 00:02 CST）

SendIP 调研报告迟到后补的三个泄漏口（v0.2.11 的真钉仍有缝）：

- **sing 跨族泄漏**：只绑 inet4 时 IPv6 目的地仍从未钉源地址
  出去、双栈域名竞速 v6 腿可能胜出。fork 加程序化
  `InetBindStrict`（不暴露为配置字段、不改变 OriginalPath
  存量语义）：DefaultDialer 对异族目的地 fail-closed、
  DialParallel/ListenSerial 先过滤异族地址。实测 sing
  VLESS(106,SendIP v4)：v4 出口正确、v6 目的地明确失败。
- **hy2 ACL 内置 direct 泄漏**：ACL 引擎在无同名条目时注入
  未钉的 builtin direct；SendIP+ACL 时现在补一条钉好的
  direct 条目。
- **hy2 mode 冲突**：outbounds.direct mode=6 配 v4 SendIP
  （或反之）明确报错，auto/64/46 收紧为 SendIP 族。
- 验证：全包测试全过 + 独立实例实测（见上）+ 生产香港.3
  2026-12-20 00:02 CST 换版，2709 用户同步（此前测试用户
  超流量被正确剔除，用户数变化属正常），实连出口正确、
  2MB 下载 200，journal 无 error/panic；v0.2.11 备份
  /usr/local/V2bX/V2bX.bak-v0.2.11-wei-20261219160245。
  包 SHA256
  d4ae167714b50f5131b42ad9f2bf76da13fe23d7d6853674dc642479942117d2。

## v0.2.12.1-wei（2026-12-20 00:15 CST，安装包热修复）
- 修复：tar.gz 缺 config.json，菜单 15 生成配置报“未找到示例配置”。包根目录加入 example/config.json；install.sh 同时内嵌示例配置兜底，包内缺失也能生成。二进制与 v0.2.12 相同（版本串仍 v0.2.12-wei）。

## v0.2.12.2-wei（2026-12-20，菜单 15 交互引导）
- 菜单 15 改成交互引导生成配置：依次问面板地址 ApiHost、面板 token ApiKey、节点 ID、协议（数字选 vless/vmess/trojan/shadowsocks/hysteria2/tuic/anytls）、内核（数字选 xray/sing/hy2，默认按协议推荐：hysteria2→hy2、tuic/anytls→sing、其余 xray）、证书模式（none/self/http/dns/file，默认 none，hysteria2 默认 self 且选 none 自动改 self）。已有配置先备份，JSON 转义特殊字符，python3 校验后原子替换。二进制与 v0.2.12 相同。

## v0.2.12.3-wei（2026-12-20，菜单颜色区分）
- install.sh 菜单加 ANSI 颜色：青色边框标题、分组分隔线（安装管理/服务控制/开机自启/工具）、编号青色加粗、卸载红色、生成配置/放行端口黄色突出；状态运行中绿/未运行红/未安装黄，开机自启是绿/否黄；成功绿、错误红、警告黄、提示青、步骤蓝。非 tty、NO_COLOR 或 TERM=dumb 时自动关色。0-17 菜单与引导 15 功能不变。二进制与 v0.2.12 相同。
- 菜单 15 生成配置后自动启动：systemctl enable + restart，显示运行状态，失败提示选 8 看日志；未安装时只保存配置并提示先选 1。

## v0.2.13-wei（2026-12-20，Reality MLKEM 兼容）
- 问题：xray 26.11.9 的 Reality 硬拒绝不带 X25519MLKEM768 key share 的 ClientHello；mihomo/Clash Meta 默认剥掉 MLKEM（除非订阅写 support-x25519mlkem768: true），导致订阅原参数连不上，原版旧 xray 可用。
- 修复：vendor xtls/reality 到 reality/（go.mod 与 sing-box/go.mod 加 replace，一处 patch 两内核共用）：无 MLKEM 时若有普通 X25519 key share 就用它做 Reality 认证（原版语义）。认证强度不变（私钥 ECDH + sessionId AEAD + shortId 校验）。
- 验证：全包测试全过、vet 干净；独立实例（mock 面板 + xray 内核 Reality 节点）实测 mihomo v1.19.35 无字段/有字段、xray 26.11.9 客户端、sing-box 1.14.4 客户端均实连成功（http 301）。订阅无需改字段，各服务器一键更新即可。

## v0.2.14-wei（2026-12-24）

### 用户同步与重载

- JSON 用户列表要完整解析后才会更新本地用户和 ETag。保留完整空列表的正常清空语义。
- 增删用户部分失败时，下一轮按完整列表重建。重载前先检查规则与证书，新节点或用户添加失败时尝试恢复旧节点和限速器。删除失败保留内核映射供重试。
- 更新同一用户的限速不再清空在线设备数。获取在线列表失败时，重载沿用原有设备数。在线阈值只统计本周期新流量。
- 配置监听补充文件状态检查，修复替换目录后漏掉写入的情况。日志目录包含软链接时首次创建与后续打开共用轮转写入器。

### 流量结算

- Xray、sing 和 Hysteria2 在删除用户、重载或退出前单独提取待移除计数器的尾量。周期上报继续遵守阈值。
- 失败批次使用相同的 `Idempotency-Key` 和原始流量重试，新增流量单独上报。面板需要按节点与批次去重。旧面板在已入账但回执丢失时仍可能重复计量。
- 最终上报失败会返回错误。节点可选配 `TrafficStateDir`，启用后在本机保存未确认的流量批次，重启后补报。默认关闭，不存用户 UUID、面板令牌或 IP。

### 安装与升级

- 修复 Linux 的 `V2bX update`。升级前校验发布包 SHA-256、检查版本并备份程序和脚本，拒绝意外降级，重启失败时尝试回滚。通过菜单第 2 项升级前，旧版用户请先选第 14 项更新维护脚本，退出后重新打开菜单。
- 安装模板统一使用 `ReportMinTraffic`，兼容旧名 `MinReportTraffic`。同时设置时以新字段为准。示例超时改为实际生效的 10 秒。
- 发布包面向 Linux amd64。使用 `bash scripts/build-release.sh` 从干净的标签构建，包含三个内核和安装所需的示例配置。

本次验证使用本地模拟面板、计数器和模拟升级环境，未做真实代理连接、生产部署或实际证书签发。

## v0.2.15-wei（2026-12-26）

### 升级前请注意

- Linux amd64 用户请下载 `V2bX-wei-linux-amd64.tar.gz` 和同名的 `.sha256` 文件，在同一目录执行 `sha256sum -c V2bX-wei-linux-amd64.tar.gz.sha256`。升级前备份程序和配置，服务重启会中断现有连接。
- **VMess + TLS** 默认使用 Sing 内核。部分 sing-box 客户端在 TLS 下会把 `auto` 选成 `zero`，Xray 会拒绝此模式。这个限制在 v0.2.14-wei 和本版均可复现。使用 Xray 时，受影响的客户端可将 VMess 出站的 `security` 设为 `aes-128-gcm`，保留 TLS 和证书校验。隔离测试中，显式 AES-128-GCM 和 mihomo 的 `auto` 均通过。

### 用户同步和内存

- 优化 Sing 内核批量添加 VMess、VLESS 用户的处理，避免重复扫描列表。同步更新用户时，握手读取同一批身份和配置数据，修复并发读写竞态。
- 节点配置切换失败并恢复旧监听后，继续撤销已移除用户，更新仍有效用户的限制。新身份等待新配置生效后再接入。
- 大型在线设备表仅保留本节点需要的记录。用户列表未改变时，跳过重复的映射分配。
- 修复 VLESS Vision 读取 TLS 缓冲区时的指针运算问题，访问前检查字段布局。

### 流量上报和 Hysteria2

- 减少待上报流量的重复合并，避免异常负数或计数溢出抵消已有流量。失败批次保留原幂等键与明细。回执丢失时仍需面板按节点和批次去重。
- 修复 Hysteria2 长连接继续使用已到期限速的情况。等待限速结束后重新核对用户，再写入计数。
- 改善 Hysteria2 在同一进程内重载后的客户端重连。原连接仍可能断开，客户端可能需要重试。

### 验证范围

- 在 macOS arm64 上使用 Go 1.27、两个逻辑处理器运行五轮基准，取中位数。Sing 批量加载 2,750 名用户时，VMess 从 22.42 ms 降至 2.53 ms，VLESS 从 22.93 ms 降至 0.23 ms。完整用户列表无变化时，比较耗时从 225.49 μs 降至 5.35 μs。这些数据只衡量对应操作。
- 使用模拟面板、虚构用户和隔离客户端检查 Hysteria2、VMess、VLESS Vision 的同步、用户移除、流量重试及重载。未验证所有客户端组合、真实面板结算或公网 Reality 握手。
- 测试默认不再初始化真实 ACME 账户。
