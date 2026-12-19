#!/bin/bash
# V2bX 后端管理脚本（Wei 定制版 v0.2.12.2-wei）
# https://github.com/emperorkingdom/hello-world

DOWNLOAD_URL="https://github.com/emperorkingdom/hello-world/releases/download/v0.2.12.2-wei/V2bX-wei-linux-amd64.tar.gz"
SCRIPT_URL="https://raw.githubusercontent.com/emperorkingdom/hello-world/master/install.sh"
INSTALL_DIR="/usr/local/V2bX"
CONFIG_DIR="/etc/V2bX"
BIN="$INSTALL_DIR/V2bX"
SERVICE_FILE="/etc/systemd/system/V2bX.service"
MENU_BIN="/usr/local/bin/v2bx"

# ---------- 基础检查 ----------
check_root() {
    if [ "$(id -u)" != "0" ]; then
        echo "错误：请用 root 运行本脚本"
        return 1
    fi
}

check_arch() {
    local arch
    arch=$(uname -m)
    if [ "$arch" != "x86_64" ]; then
        echo "错误：本包仅支持 amd64 (x86_64)，当前架构为 $arch"
        return 1
    fi
}

is_installed() { [ -x "$BIN" ]; }

is_running() {
    command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet V2bX 2>/dev/null
}

is_enabled() {
    command -v systemctl >/dev/null 2>&1 && systemctl is-enabled --quiet V2bX 2>/dev/null
}

download() { # download <url> <output>
    if command -v wget >/dev/null 2>&1; then
        wget -O "$2" "$1"
    elif command -v curl >/dev/null 2>&1; then
        curl -L -o "$2" "$1"
    else
        echo "错误：需要 wget 或 curl"
        return 1
    fi
}

write_service() {
    cat > "$SERVICE_FILE" <<EOF
[Unit]
Description=V2bX node server (Wei fixed build)
After=network.target nss-lookup.target

[Service]
Type=simple
WorkingDirectory=$INSTALL_DIR
ExecStart=$BIN server -c $CONFIG_DIR/config.json
Restart=on-failure
RestartSec=5
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF
    systemctl daemon-reload
}

# 把管理脚本自身装到 /usr/local/bin/v2bx，以后输 v2bx 就弹菜单
install_menu_cmd() {
    if [ -f "$0" ] && [ "$0" != "$MENU_BIN" ]; then
        cp -f "$0" "$MENU_BIN" 2>/dev/null && chmod +x "$MENU_BIN"
    elif [ ! -f "$MENU_BIN" ]; then
        download "$SCRIPT_URL" "$MENU_BIN" >/dev/null 2>&1 && chmod +x "$MENU_BIN"
    fi
}

# 下载并解压二进制包（安装/更新共用）
fetch_and_extract() {
    local tmpdir
    tmpdir=$(mktemp -d) || return 1
    echo "==> 下载 V2bX 修复更新版..."
    if ! download "$DOWNLOAD_URL" "$tmpdir/V2bX.tar.gz"; then
        echo "下载失败"
        rm -rf "$tmpdir"
        return 1
    fi
    echo "==> 解压到 $INSTALL_DIR ..."
    mkdir -p "$INSTALL_DIR"
    if ! tar -xzf "$tmpdir/V2bX.tar.gz" -C "$INSTALL_DIR"; then
        echo "解压失败"
        rm -rf "$tmpdir"
        return 1
    fi
    chmod +x "$BIN"
    rm -rf "$tmpdir"
}


# 内嵌示例配置：包内 config.json 缺失时也能生成（与 example/config.json 一致）
write_example_config() { # write_example_config <目标路径>
    cat > "$1" <<'V2BX_EXAMPLE_EOF'
{
  "Log": {
    "Level": "info",
    "Output": ""
  },
  "Cores": [
    {
      "Type": "sing",
      "Log": {
        "Level": "info",
        "Timestamp": true
      },
      "NTP": {
        "Enable": false,
        "Server": "time.apple.com",
        "ServerPort": 0
      },
      "OriginalPath": "/etc/V2bX/sing_origin.json"
    }
  ],
  "Nodes": [
    {
      "Core": "sing",
      "ApiHost": "http://127.0.0.1",
      "ApiKey": "test",
      "NodeID": 33,
      "NodeType": "shadowsocks",
      "Timeout": 30,
      "ListenIP": "0.0.0.0",
      "SendIP": "0.0.0.0",
      "DeviceOnlineMinTraffic": 200,
      "MinReportTraffic": 0,
      "TCPFastOpen": false,
      "SniffEnabled": true,
      "CertConfig": {
        "CertMode": "self",
        "RejectUnknownSni": false,
        "CertDomain": "example.com",
        "CertFile": "/etc/V2bX/fullchain.cer",
        "KeyFile": "/etc/V2bX/cert.key",
        "Provider": "cloudflare",
        "DNSEnv": {
          "EnvName": "env1"
        }
      }
    }
  ]
}
V2BX_EXAMPLE_EOF
}

ensure_config() { # 配置不存在才放示例
    mkdir -p "$CONFIG_DIR"
    if [ ! -f "$CONFIG_DIR/config.json" ]; then
        if [ -f "$INSTALL_DIR/config.json" ]; then
            cp "$INSTALL_DIR/config.json" "$CONFIG_DIR/config.json"
            echo "已放入示例配置 $CONFIG_DIR/config.json，请修改后再启动"
        else
            write_example_config "$CONFIG_DIR/config.json"
            echo "已放入示例配置 $CONFIG_DIR/config.json，请修改后再启动"
        fi
    else
        echo "已有配置 $CONFIG_DIR/config.json，不覆盖"
    fi
}

# ---------- 菜单功能 ----------
do_install() {
    check_root || return
    check_arch || return
    fetch_and_extract || return
    echo "==> 准备配置目录 $CONFIG_DIR ..."
    ensure_config
    echo "==> 写入 systemd 服务..."
    write_service
    systemctl enable V2bX
    install_menu_cmd
    echo ""
    echo "安装完成。版本信息："
    "$BIN" version || true
    echo ""
    echo "下一步：选 15 按引导生成配置（填面板地址/token/节点ID/协议），再选 4 启动"
    echo "以后输 v2bx 就能打开本菜单"
}

do_update() {
    check_root || return
    check_arch || return
    fetch_and_extract || return
    install_menu_cmd
    echo "更新完成。版本信息："
    "$BIN" version || true
    if is_running; then
        echo "==> 重启 V2bX ..."
        systemctl restart V2bX
    fi
}

do_uninstall() {
    check_root || return
    local ans
    read -r -p "确定卸载 V2bX？(y/N) " ans
    case "$ans" in
        y|Y) ;;
        *) echo "已取消"; return ;;
    esac
    systemctl stop V2bX 2>/dev/null
    systemctl disable V2bX 2>/dev/null
    rm -f "$SERVICE_FILE"
    systemctl daemon-reload 2>/dev/null
    rm -rf "$INSTALL_DIR"
    read -r -p "是否同时删除配置目录 $CONFIG_DIR？(y/N) " ans
    case "$ans" in
        y|Y) rm -rf "$CONFIG_DIR"; echo "配置目录已删除" ;;
        *) echo "配置目录已保留：$CONFIG_DIR" ;;
    esac
    rm -f "$MENU_BIN"
    echo "卸载完成"
}

do_edit_config() {
    check_root || return
    if [ ! -f "$CONFIG_DIR/config.json" ]; then
        ensure_config
    fi
    if command -v nano >/dev/null 2>&1; then
        nano "$CONFIG_DIR/config.json"
    elif command -v vi >/dev/null 2>&1; then
        vi "$CONFIG_DIR/config.json"
    else
        echo "没有 nano/vi，请手动编辑 $CONFIG_DIR/config.json"
    fi
    echo "改完选 6 重启生效"
}

# JSON 字符串转义：反斜杠、引号、控制字符
json_escape() {
    local s="$1" out="" c i
    for ((i=0; i<${#s}; i++)); do
        c="${s:i:1}"
        case "$c" in
            '"') out+='\"' ;;
            '\') out+='\\' ;;
            $'\n') out+='\n' ;;
            $'\r') out+='\r' ;;
            $'\t') out+='\t' ;;
            *) out+="$c" ;;
        esac
    done
    printf '%s' "$out"
}

# 交互引导生成配置：依次问面板地址/token/节点ID/协议/内核/证书模式
do_gen_config() {
    check_root || return
    mkdir -p "$CONFIG_DIR"
    echo "=== 生成 V2bX 配置（按提示输入，回车用默认值）==="
    local api_host api_key node_id proto_choice node_type core_choice core cert_choice cert_mode def_core def_cert
    while true; do
        read -r -p "1) 面板地址 ApiHost（如 http://1.2.3.4:15000）: " api_host
        [ -n "$api_host" ] && break
        echo "不能为空，请重新输入"
    done
    while true; do
        read -r -p "2) 面板 token ApiKey: " api_key
        [ -n "$api_key" ] && break
        echo "不能为空，请重新输入"
    done
    while true; do
        read -r -p "3) 节点 ID NodeID（数字）: " node_id
        case "$node_id" in
            ''|*[!0-9]*) echo "请输入纯数字" ;;
            *) break ;;
        esac
    done
    echo "4) 节点协议 NodeType，选数字："
    echo "   1. vless"
    echo "   2. vmess"
    echo "   3. trojan"
    echo "   4. shadowsocks"
    echo "   5. hysteria2"
    echo "   6. tuic"
    echo "   7. anytls"
    while true; do
        read -r -p "   输入数字 [1-7，默认 1 vless]: " proto_choice
        case "${proto_choice:-1}" in
            1) node_type="vless"; break ;;
            2) node_type="vmess"; break ;;
            3) node_type="trojan"; break ;;
            4) node_type="shadowsocks"; break ;;
            5) node_type="hysteria2"; break ;;
            6) node_type="tuic"; break ;;
            7) node_type="anytls"; break ;;
            *) echo "请输入 1-7" ;;
        esac
    done
    # 内核推荐：hysteria2/tuic/anytls -> sing 或 hy2；其余 xray
    case "$node_type" in
        hysteria2) def_core="hysteria2" ;;
        tuic|anytls) def_core="sing" ;;
        *) def_core="xray" ;;
    esac
    echo "5) 内核 Core，选数字（推荐 $def_core）："
    echo "   1. xray"
    echo "   2. sing"
    echo "   3. hy2 (hysteria2)"
    while true; do
        read -r -p "   输入数字 [1-3，回车用推荐 $def_core]: " core_choice
        if [ -z "$core_choice" ]; then core="$def_core"; break; fi
        case "$core_choice" in
            1) core="xray"; break ;;
            2) core="sing"; break ;;
            3) core="hysteria2"; break ;;
            *) echo "请输入 1-3 或直接回车" ;;
        esac
    done
    # hy2 不允许 CertMode none，默认 self
    if [ "$node_type" = "hysteria2" ]; then def_cert="self"; else def_cert="none"; fi
    echo "6) 证书模式 CertMode，选数字（默认 $def_cert）："
    echo "   1. none（无证书，Reality/明文场景）"
    echo "   2. self（自签证书）"
    echo "   3. http（HTTP 自动申请）"
    echo "   4. dns（DNS 自动申请，需再改 DNSEnv）"
    echo "   5. file（已有证书文件）"
    while true; do
        read -r -p "   输入数字 [1-5，回车用默认 $def_cert]: " cert_choice
        if [ -z "$cert_choice" ]; then cert_mode="$def_cert"; break; fi
        case "$cert_choice" in
            1) cert_mode="none"; break ;;
            2) cert_mode="self"; break ;;
            3) cert_mode="http"; break ;;
            4) cert_mode="dns"; break ;;
            5) cert_mode="file"; break ;;
            *) echo "请输入 1-5 或直接回车" ;;
        esac
    done
    if [ "$node_type" = "hysteria2" ] && [ "$cert_mode" = "none" ]; then
        echo "注意：hysteria2 不允许 CertMode none，已自动改为 self"
        cert_mode="self"
    fi
    # 内核声明块
    local core_block
    case "$core" in
        sing) core_block='{"Type": "sing", "Log": {"Level": "info", "Timestamp": true}, "OriginalPath": "/etc/V2bX/sing_origin.json"}' ;;
        hysteria2) core_block='{"Type": "hysteria2"}' ;;
        *) core_block='{"Type": "xray", "Log": {"Level": "info"}}' ;;
    esac
    if [ -f "$CONFIG_DIR/config.json" ]; then
        local bak="$CONFIG_DIR/config.json.bak-$(date +%Y%m%d%H%M%S)"
        cp "$CONFIG_DIR/config.json" "$bak"
        echo "已有配置已备份到 $bak"
    fi
    local tmp="$CONFIG_DIR/.config.json.tmp.$$"
    cat > "$tmp" <<EOF
{
  "Log": {"Level": "info", "Output": ""},
  "Cores": [
    $core_block
  ],
  "Nodes": [
    {
      "Core": "$core",
      "ApiHost": "$(json_escape "$api_host")",
      "ApiKey": "$(json_escape "$api_key")",
      "NodeID": $node_id,
      "NodeType": "$node_type",
      "Timeout": 30,
      "ListenIP": "0.0.0.0",
      "SendIP": "0.0.0.0",
      "DeviceOnlineMinTraffic": 200,
      "MinReportTraffic": 0,
      "TCPFastOpen": false,
      "SniffEnabled": true,
      "CertConfig": {
        "CertMode": "$cert_mode",
        "RejectUnknownSni": false,
        "CertDomain": "example.com",
        "CertFile": "/etc/V2bX/fullchain.cer",
        "KeyFile": "/etc/V2bX/cert.key",
        "Provider": "cloudflare",
        "DNSEnv": {"EnvName": "env1"}
      }
    }
  ]
}
EOF
    # 校验 JSON（有 python3 才校验，没有就靠生成逻辑本身）
    if command -v python3 >/dev/null 2>&1; then
        if ! python3 -m json.tool "$tmp" >/dev/null 2>&1; then
            echo "错误：生成的配置 JSON 不合法，已保留旧配置，未覆盖"
            rm -f "$tmp"
            return 1
        fi
    fi
    mv "$tmp" "$CONFIG_DIR/config.json"
    chmod 600 "$CONFIG_DIR/config.json"
    echo ""
    echo "配置已生成：$CONFIG_DIR/config.json"
    echo "  面板: $api_host  节点ID: $node_id  协议: $node_type  内核: $core  证书: $cert_mode"
    if [ "$cert_mode" = "dns" ] || [ "$cert_mode" = "http" ] || [ "$cert_mode" = "file" ] || [ "$cert_mode" = "self" ]; then
        echo "  提醒：证书模式 $cert_mode 需确认 CertDomain 等字段，选 0 可修改"
    fi
    echo "下一步：选 4 启动 V2bX，选 8 看日志确认对接成功"
}

do_bbr() {
    check_root || return
    local cur
    cur=$(sysctl -n net.ipv4.tcp_congestion_control 2>/dev/null)
    if [ "$cur" = "bbr" ]; then
        echo "BBR 已经开启，无需重复操作"
        return
    fi
    echo "当前拥塞控制算法：${cur:-未知}，正在开启 BBR..."
    cat > /etc/sysctl.d/99-v2bx-bbr.conf <<EOF
net.core.default_qdisc=fq
net.ipv4.tcp_congestion_control=bbr
EOF
    sysctl --system >/dev/null 2>&1
    cur=$(sysctl -n net.ipv4.tcp_congestion_control 2>/dev/null)
    if [ "$cur" = "bbr" ]; then
        echo "BBR 开启成功"
    else
        echo "BBR 未生效（当前：${cur:-未知}），可能是内核版本太低（需要 4.9+）或容器环境不支持"
    fi
}

do_upgrade_script() {
    check_root || return
    echo "==> 下载最新管理脚本..."
    local tmp
    tmp=$(mktemp)
    if download "$SCRIPT_URL" "$tmp"; then
        cp -f "$tmp" "$MENU_BIN" && chmod +x "$MENU_BIN"
        echo "维护脚本已升级，以后输 v2bx 打开菜单"
    else
        echo "下载失败"
    fi
    rm -f "$tmp"
}

do_open_ports() {
    check_root || return
    local ans
    echo "注意：这会放行 VPS 所有网络端口（关闭防火墙限制），确定吗？"
    read -r -p "输入 y 继续，其他取消: " ans
    case "$ans" in
        y|Y) ;;
        *) echo "已取消"; return ;;
    esac
    local done_something=0
    if command -v ufw >/dev/null 2>&1; then
        ufw disable
        echo "ufw 已关闭"
        done_something=1
    fi
    if command -v firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld 2>/dev/null; then
        systemctl stop firewalld
        systemctl disable firewalld
        echo "firewalld 已停止并取消开机自启"
        done_something=1
    fi
    if command -v iptables >/dev/null 2>&1; then
        iptables -P INPUT ACCEPT
        iptables -P FORWARD ACCEPT
        iptables -P OUTPUT ACCEPT
        iptables -F
        echo "iptables 规则已清空，默认策略 ACCEPT"
        done_something=1
    fi
    [ "$done_something" = "0" ] && echo "未检测到 ufw/firewalld/iptables，无需操作（云厂商安全组请在控制台放行）"
    echo "完成。提醒：云厂商控制台的安全组也要放行节点端口"
}

# ---------- 菜单 ----------
show_menu() {
    clear 2>/dev/null || true
    echo "V2bX 后端管理脚本，不适用于 docker"
    echo "--- https://github.com/emperorkingdom/hello-world ---"
    echo " 0. 修改配置"
    echo "————————————"
    echo " 1. 安装 V2bX"
    echo " 2. 更新 V2bX"
    echo " 3. 卸载 V2bX"
    echo "————————————"
    echo " 4. 启动 V2bX"
    echo " 5. 停止 V2bX"
    echo " 6. 重启 V2bX"
    echo " 7. 查看 V2bX 状态"
    echo " 8. 查看 V2bX 日志"
    echo "————————————"
    echo " 9. 设置 V2bX 开机自启"
    echo "10. 取消 V2bX 开机自启"
    echo "————————————"
    echo "11. 一键安装 bbr（最新内核）"
    echo "12. 查看 V2bX 版本"
    echo "13. 生成 X25519 密钥"
    echo "14. 升级 V2bX 维护脚本"
    echo "15. 生成 V2bX 配置文件"
    echo "16. 放行 VPS 的所有网络端口"
    echo "17. 退出脚本"
    echo ""
    if is_running; then
        echo "V2bX状态: 运行中"
    elif is_installed; then
        echo "V2bX状态: 未运行"
    else
        echo "V2bX状态: 未安装"
    fi
    if is_enabled; then
        echo "是否开机自启: 是"
    else
        echo "是否开机自启: 否"
    fi
    echo ""
}

main() {
    # 非交互环境（管道/重定向）不要死等输入
    if [ ! -t 0 ]; then
        echo "V2bX 后端管理脚本需要交互终端运行。"
        echo "请在终端执行：bash install.sh，或安装后输 v2bx 打开菜单。"
        exit 0
    fi
    while true; do
        show_menu
        local choice
        read -r -p "请输入选择 [0-17]: " choice
        case "$choice" in
            0) do_edit_config ;;
            1) do_install ;;
            2) do_update ;;
            3) do_uninstall ;;
            4) systemctl start V2bX && echo "已启动" ;;
            5) systemctl stop V2bX && echo "已停止" ;;
            6) systemctl restart V2bX && echo "已重启" ;;
            7) systemctl status V2bX --no-pager ;;
            8) journalctl -u V2bX -n 100 --no-pager; echo "（实时日志：journalctl -u V2bX -f）" ;;
            9) systemctl enable V2bX && echo "已设置开机自启" ;;
            10) systemctl disable V2bX && echo "已取消开机自启" ;;
            11) do_bbr ;;
            12) if is_installed; then "$BIN" version; else echo "V2bX 未安装"; fi ;;
            13) if is_installed; then "$BIN" x25519; else echo "V2bX 未安装"; fi ;;
            14) do_upgrade_script ;;
            15) do_gen_config ;;
            16) do_open_ports ;;
            17) echo "退出"; exit 0 ;;
            *) echo "输入错误，请输入 0-17" ;;
        esac
        echo ""
        read -r -p "按回车返回菜单..." _
    done
}

main "$@"
