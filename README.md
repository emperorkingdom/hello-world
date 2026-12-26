# V2bX

> 本仓库为维护更新版，基于原项目 [wyx2685/V2bX](https://github.com/wyx2685/V2bX)（保留出处），做了内核升级、依赖升级与大量 bug 修复。当前版本 **v0.2.15-wei**（2026-12-26）。逐版更新说明见 [UPDATE_NOTES.md](UPDATE_NOTES.md)。

[![](https://img.shields.io/badge/TgChat-UnOfficialV2Board%E4%BA%A4%E6%B5%81%E7%BE%A4-green)](https://t.me/unofficialV2board)
[![](https://img.shields.io/badge/TgChat-YuzukiProjects%E4%BA%A4%E6%B5%81%E7%BE%A4-blue)](https://t.me/YuzukiProjects)

A V2board node server based on multi core, modified from XrayR.  
一个基于多种内核的 V2board 节点服务端，修改自 XrayR，支持 VMess/VLESS、Trojan、Shadowsocks、Hysteria1/2、TUIC、AnyTLS 协议。

**注意：本项目需要搭配[修改版 V2board](https://github.com/wyx2685/v2board)（Xboard 同类面板亦可对接）。**

## 当前版本与内核（v0.2.15-wei）

| 内核 | 版本 | 说明 |
|---|---|---|
| sing-box | 上游 v1.14.10 | 原 fork 的动态用户管理 API（各协议 inbound 的 AddUsers/DelUsers、InboundManager.Remove）已移植到上游新版；源码随仓库放在 `sing-box/` 子目录，go.mod 以 `replace` 指向它。`sing-vmess/` 为 vendoring 的上游 sing-vmess（Vision/Reality 兼容修复） |
| xray-core | wyx2685 fork 20261210（含上游 v26.11.9） | go.mod 以 `replace` 指向该 fork |
| hysteria2 | v2.14.1 | 专用核心（core/hy2） |

注：go.mod 的 require 行里 sing-box / xray-core 显示的是旧版本号，实际构建以 `replace` 指向的源码为准（见上表）。

## 特点

* 永久开源且免费。
* 支持 VMess/VLESS、Trojan、Shadowsocks、Hysteria1/2、TUIC、AnyTLS 多种协议。
* 支持 VLESS 和 XTLS/Reality 等新特性。
* 支持单实例对接多节点，无需重复启动。
* 支持限制在线 IP（设备数）、限制 TCP 连接数。
* 支持节点端口级别、用户级别限速（含 UDP 限速），支持动态限速（默认关，配置开启）。
* 配置简单明了，修改配置自动重启实例。
* 支持多种内核，易扩展；支持条件编译，可仅编译需要的内核。
* 面板异常数据防护：响应体/用户数/审计规则上限、坏用户行清洗，面板返回畸形数据不会拖死进程。

## 协议与默认选核

节点配置未指定 `Core`/`CoreName` 时按协议确定性选核；显式指定则以配置为准（`Core` 只接受 `xray`、`sing`、`hysteria2`，写错启动即报错，不再静默回退）。

| NodeType | 可用内核 | 默认内核 |
|---|---|---|
| vmess | sing / xray | **sing** |
| vless / trojan / shadowsocks | xray / sing | xray |
| hysteria2 | hysteria2 专用核 / sing | hysteria2 专用核 |
| hysteria（Hysteria1）/ tuic / anytls | sing | sing |

**VMess + TLS 兼容性**　部分 sing-box 客户端在 TLS 下会将 `auto` 选成 `zero`，Xray 会拒绝此模式。若使用 Xray，可在受影响的客户端将 VMess 出站的 `security` 显式设为 `aes-128-gcm`，同时保持 TLS 和证书校验开启。详见 [更新说明](UPDATE_NOTES.md)。

## 功能介绍

| 功能 | xray | sing | hysteria2 专用核 |
|---|---|---|---|
| 自动申请 TLS 证书 | √ | √ | √ |
| 自动续签 TLS 证书（续期后自动重载新证书） | √ | √ | √ |
| 在线人数统计 | √ | √ | √ |
| 审计规则 | √ | √ | √ |
| 面板下发 DNS 路由 | √ | ✗（见已知限制） | √（解析失败自动回退默认解析） |
| 在线 IP 数限制（含 UDP） | √ | √ | √ |
| 连接数限制 `ConnLimit` | 暂不支持 | 暂不支持 | 暂不支持 |
| 跨节点 IP 数限制 | √ | √ | √ |
| 按用户限速（TCP+UDP） | √ | √ | √ |
| 动态限速（默认关） | √ | √ | √ |

## 软件安装

### 一键安装（amd64 / root / systemd）

```
wget -N https://raw.githubusercontent.com/emperorkingdom/hello-world/master/install.sh && bash install.sh
```

脚本打开 **0–17 管理菜单**：0 修改配置；1 安装、2 更新、3 卸载；4 启动、5 停止、6 重启、7 状态、8 日志；9/10 开机自启开关；11 一键 BBR；12 查看版本；13 生成 X25519 密钥；14 升级维护脚本；15 生成配置文件；16 放行所有端口；17 退出。

二进制从 GitHub Release `v0.2.15-wei` 下载（`V2bX-wei-linux-amd64.tar.gz`，仅 amd64）。安装后二进制在 `/usr/local/V2bX/V2bX`，配置在 `/etc/V2bX/config.json`，systemd 服务名 `V2bX`；菜单脚本同时装到 `/usr/local/bin/v2bx`，之后输 `v2bx` 即可打开菜单。

**从旧版升级**　先用菜单第 14 项升级脚本，退出并重新运行 `v2bx`，再选第 2 项。新版脚本会校验压缩包同名的 `.sha256` 文件，备份原程序和脚本，并在重启失败时尝试回滚。实际配置 `/etc/V2bX/config.json` 保持不变。

### 手动安装

[手动安装教程（原项目文档）](https://v2bx.v-50.me/v2bx/v2bx-xia-zai-he-an-zhuang/install/manual)

## 配置说明

完整示例见 [example/config.json](example/config.json)，详细教程见[原项目文档](https://v2bx.v-50.me/)。要点：

* 顶层 `Cores` 声明要启用的内核（`Type`: `xray` / `sing` / `hysteria2`，同名重复启动报错）；`Nodes` 每项对接一个面板节点：`ApiHost`、`ApiKey`、`NodeID`、`NodeType`（vmess/vless/trojan/shadowsocks/hysteria/hysteria2/tuic/anytls），可选 `Core`/`CoreName` 指定内核、`ListenIP`/`SendIP`、`LimitConfig`（设备数/限速/动态限速）。
* sing 内核可在 `Cores` 里配 `OriginalPath` 指向静态 sing-box 配置（自定义 DNS/路由走这里，见已知限制）。
* 证书 `CertConfig.CertMode`：`file` / `http` / `dns` / `self` / `none`。TLS 节点未配证书或显式 `none` 会打 Error/Warn 并以明文提供服务（CDN 回源等场景可加 `"AllowPlaintext": true` 消音）；hysteria2 节点不允许 `none`。`dns` 模式的 `DNSEnv` 按节点注入、互不串扰（exec provider 脚本需自带凭据）。
* 配置文件修改后自动热加载；坏配置不会把运行中的实例重载成空配置。

* `ReportMinTraffic` 的单位为 KiB。兼容旧名 `MinReportTraffic`，两者同时存在时以新字段为准。`DeviceOnlineMinTraffic` 按每单位 1000 字节计算，阈值为正时无流量记录的设备不计入在线。
* 节点级可选项 `"TrafficStateDir": "/var/lib/V2bX/pending"` 用于保存上报失败的批次。目录应位于本机可写的持久化存储中，每个节点只由一个实例管理。文件只含批次标识、数字用户 ID 和流量，权限为 0600。未配置时仅在内存重试。该功能无法找回崩溃前尚未取出的计数器。

## 已知限制

* **Reality 需要较新客户端**：新版 xray / sing-box 内核的 Reality 握手与旧客户端不兼容（实测 sing-box 1.14.4 客户端握手失败、1.14.10 正常）。升级服务端后，旧客户端连不上时先升级客户端。
* **sing 内核不支持面板下发 DNS**：sing 的 DNS 在 box 创建时固化、无运行时换规则 API，面板下发的 DNS 路由会被丢弃并打 Warn（不静默）；需要自定义 DNS 请用 sing `OriginalPath` 静态配置。xray 与 hysteria2 专用核支持面板 DNS（hy2 解析失败自动回退默认解析，不会因面板 DNS 写错把域名打死）。
* **面板断连时重启需等面板恢复**：无本地用户缓存，进程在面板不可达时重启无法拉取节点/用户，要等面板恢复后才能正常启动（既有行为）。运行中面板短暂断连不影响已同步用户连接，断连期的流量/在线数据会在恢复后合并补报；重试沿用原批次的 `Idempotency-Key`。面板需要在同一事务内按节点和批次去重并记账，忽略该请求头的旧面板在响应丢失时仍可能重复计量。
* 动态限速默认关闭，需在 `LimitConfig` 显式开启并配置阈值/限速/过期（任一 ≤0 视为禁用并打 Error）。

## 构建

发布包使用 Go 1.27、Python 3 和 sha256sum。从干净的版本标签构建 Linux amd64 压缩包及校验文件，默认输出到仓库外的 `../release` 目录。

```bash
bash scripts/build-release.sh
```

本地开发时可执行 `GOEXPERIMENT=jsonv2 go build -tags "xray sing hysteria2" -o build_assets/V2bX .`。

## TODO

- [ ] 完善使用文档
- [ ] sing 内核面板 DNS 真支持（需给 fork 加 DNS 热替换，敏感区，未排期）

## 免责声明

* 此项目用于本人自用，因此本人不能保证向后兼容性。
* 由于本人能力有限，不能保证所有功能的可用性，如果出现问题请在 Issues 反馈。
* 本人不对任何人使用本项目造成的任何后果承担责任。
* 本人比较多变，因此本项目可能会随想法或思路的变动随性更改项目结构或大规模重构代码，若不能接受请勿使用。

## Thanks

* [Project X](https://github.com/XTLS/)
* [V2Fly](https://github.com/v2fly)
* [VNet-V2ray](https://github.com/ProxyPanel/VNet-V2ray)
* [Air-Universe](https://github.com/crossfw/Air-Universe)
* [XrayR](https://github.com/XrayR/XrayR)
* [sing-box](https://github.com/SagerNet/sing-box)

## Stars 增长记录

[![Stargazers over time](https://starchart.cc/emperorkingdom/hello-world.svg)](https://starchart.cc/emperorkingdom/hello-world)
