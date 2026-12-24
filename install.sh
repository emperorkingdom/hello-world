#!/bin/bash
# V2bX 后端管理脚本（Wei 定制版 v0.2.14-wei）
# https://github.com/emperorkingdom/hello-world

DOWNLOAD_URL="https://github.com/emperorkingdom/hello-world/releases/download/v0.2.14-wei/V2bX-wei-linux-amd64.tar.gz"
SCRIPT_URL="https://raw.githubusercontent.com/emperorkingdom/hello-world/master/install.sh"
INSTALL_DIR="/usr/local/V2bX"
CONFIG_DIR="/etc/V2bX"
BIN="$INSTALL_DIR/V2bX"
SERVICE_FILE="/etc/systemd/system/V2bX.service"
MENU_BIN="/usr/local/bin/v2bx"

# ---------- 颜色（非 tty / NO_COLOR / TERM=dumb 时自动关色）----------
if [ -t 1 ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-}" != "dumb" ]; then
    C_RESET=$'\033[0m'; C_BOLD=$'\033[1m'; C_DIM=$'\033[2m'
    C_RED=$'\033[31m'; C_GREEN=$'\033[32m'; C_YELLOW=$'\033[33m'
    C_BLUE=$'\033[34m'; C_MAGENTA=$'\033[35m'; C_CYAN=$'\033[36m'
    C_BRED=$'\033[1;31m'; C_BGREEN=$'\033[1;32m'; C_BYELLOW=$'\033[1;33m'
    C_BBLUE=$'\033[1;34m'; C_BMAGENTA=$'\033[1;35m'; C_BCYAN=$'\033[1;36m'
else
    C_RESET=""; C_BOLD=""; C_DIM=""
    C_RED=""; C_GREEN=""; C_YELLOW=""; C_BLUE=""; C_MAGENTA=""; C_CYAN=""
    C_BRED=""; C_BGREEN=""; C_BYELLOW=""; C_BBLUE=""; C_BMAGENTA=""; C_BCYAN=""
fi
# 带色输出助手：成功绿 / 错误红 / 警告黄 / 提示青 / 步骤蓝
msg_ok()   { printf '%s%s%s\n' "$C_BGREEN" "$*" "$C_RESET"; }
msg_err()  { printf '%s%s%s\n' "$C_BRED" "$*" "$C_RESET"; }
msg_warn() { printf '%s%s%s\n' "$C_BYELLOW" "$*" "$C_RESET"; }
msg_info() { printf '%s%s%s\n' "$C_CYAN" "$*" "$C_RESET"; }
msg_step() { printf '%s%s%s\n' "$C_BBLUE" "$*" "$C_RESET"; }

# ---------- 基础检查 ----------
check_root() {
    if [ "$(id -u)" != "0" ]; then
        msg_err "错误：请用 root 运行本脚本"
        return 1
    fi
}

check_arch() {
    local arch
    arch=$(uname -m)
    if [ "$arch" != "x86_64" ]; then
        msg_err "错误：本包仅支持 amd64 (x86_64)，当前架构为 $arch"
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
        curl -fL -o "$2" "$1"
    else
        msg_err "错误：需要 wget 或 curl"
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
# 在目标目录内暂存，校验通过后再原子替换。更新不写入 /etc。
release_version() {
    "$1" version | awk '$1 == "V2bX" && $2 ~ /^v[0-9]+(\.[0-9]+)+-wei$/ {print $2; exit}'
}

replace_file() {
    local src="$1" dst="$2" tmp
    tmp=$(mktemp "${dst}.new.XXXXXX") || return 1
    if install -m 755 "$src" "$tmp" && mv -f "$tmp" "$dst"; then
        return 0
    fi
    rm -f "$tmp"
    return 1
}

fetch_and_extract() (
    local url="${1:-$DOWNLOAD_URL}" target="${2:-}" stage archive expected actual current next backup
    local running=0
    archive="V2bX-wei-linux-amd64.tar.gz"
    stage=$(mktemp -d) || return 1
    trap 'rm -rf "$stage"' EXIT
    download "$url" "$stage/$archive" || return 1
    download "$url.sha256" "$stage/checksum" || return 1
    expected=$(awk 'NR==1 {print $1}' "$stage/checksum")
    actual=$(sha256sum "$stage/$archive" | awk '{print $1}')
    if [[ ! "$expected" =~ ^[0-9a-f]{64}$ ]] || [ "$actual" != "$expected" ]; then
        msg_err "校验失败，保留原版本"
        return 1
    fi
    tar -xzf "$stage/$archive" -C "$stage" V2bX install.sh config.json || return 1
    chmod 755 "$stage/V2bX" || return 1
    bash -n "$stage/install.sh" || return 1
    next=$(release_version "$stage/V2bX")
    if [ -z "$next" ] || { [ -n "$target" ] && [ "$target" != "$next" ]; }; then
        msg_err "无法确认发布包版本"
        return 1
    fi
    mkdir -p "$INSTALL_DIR" "$(dirname "$MENU_BIN")" || return 1
    if is_installed; then
        current=$(release_version "$BIN")
        if [ -z "$current" ] || [ "$(printf '%s\n' "${current%-wei}" "${next%-wei}" | sort -V | head -n1)" != "${current%-wei}" ]; then
            msg_err "无法识别当前版本或检测到降级，停止更新"
            return 1
        fi
        msg_step "$current → $next"
        is_running && running=1
    fi
    backup=$(mktemp -d "$INSTALL_DIR/backup.XXXXXXXX") || return 1
    for name in V2bX install.sh config.json; do
        if [ -f "$INSTALL_DIR/$name" ]; then cp -p "$INSTALL_DIR/$name" "$backup/$name" || return 1; fi
    done
    if [ -f "$MENU_BIN" ]; then cp -p "$MENU_BIN" "$backup/menu" || return 1; fi
    msg_step "回滚文件保存在 $backup"
    rollback_file() {
        if [ -f "$1" ]; then cp -p "$1" "$2.rollback" && mv -f "$2.rollback" "$2"
        else rm -f "$2"; fi
    }
    rollback() {
        local failed=0
        for name in V2bX install.sh config.json; do
            rollback_file "$backup/$name" "$INSTALL_DIR/$name" || failed=1
        done
        rollback_file "$backup/menu" "$MENU_BIN" || failed=1
        if [ "$running" = 1 ]; then systemctl restart V2bX || failed=1; fi
        if [ "$failed" = 0 ]; then msg_err "更新失败，已回滚"
        else msg_err "回滚未完成，请检查 $backup"; fi
    }
    if ! replace_file "$stage/V2bX" "$BIN" ||
       ! replace_file "$stage/install.sh" "$INSTALL_DIR/install.sh" ||
       ! replace_file "$stage/install.sh" "$MENU_BIN" ||
       ! install -m 644 "$stage/config.json" "$INSTALL_DIR/config.json"; then
        rollback
        return 1
    fi
    if [ "$running" = 1 ]; then
        if ! systemctl restart V2bX || ! sleep 3 || ! is_running; then
            rollback
            return 1
        fi
    fi
    msg_ok "已安装 $next"
)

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
      "Timeout": 10,
      "ListenIP": "0.0.0.0",
      "SendIP": "0.0.0.0",
      "DeviceOnlineMinTraffic": 200,
      "ReportMinTraffic": 0,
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
    msg_step "==> 准备配置目录 $CONFIG_DIR ..."
    ensure_config
    msg_step "==> 写入 systemd 服务..."
    write_service
    systemctl enable V2bX
    echo ""
    msg_ok "安装完成。版本信息："
    "$BIN" version || true
    echo ""
    msg_info "下一步：选 15 按引导生成配置（填面板地址/token/节点ID/协议），生成后自动启动"
    msg_info "以后输 v2bx 就能打开本菜单"
}

do_update() {
    check_root || return
    check_arch || return
    is_installed || { msg_err "请先安装 V2bX"; return 1; }
    local target="${1:-}" base="https://github.com/emperorkingdom/hello-world/releases"
    if [ -z "$target" ]; then
        base="$base/latest/download"
    elif [[ "$target" =~ ^v[0-9]+(\.[0-9]+)+-wei$ ]]; then
        base="$base/download/$target"
    else
        msg_err "无效的版本号"
        return 1
    fi
    fetch_and_extract "$base/V2bX-wei-linux-amd64.tar.gz" "$target"
}

do_uninstall() {
    check_root || return
    local ans
    read -r -p "确定卸载 V2bX？(y/N) " ans
    case "$ans" in
        y|Y) ;;
        *) msg_warn "已取消"; return ;;
    esac
    systemctl stop V2bX 2>/dev/null
    systemctl disable V2bX 2>/dev/null
    rm -f "$SERVICE_FILE"
    systemctl daemon-reload 2>/dev/null
    rm -rf "$INSTALL_DIR"
    read -r -p "是否同时删除配置目录 $CONFIG_DIR？(y/N) " ans
    case "$ans" in
        y|Y) rm -rf "$CONFIG_DIR"; msg_ok "配置目录已删除" ;;
        *) echo "配置目录已保留：$CONFIG_DIR" ;;
    esac
    rm -f "$MENU_BIN"
    msg_ok "卸载完成"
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
        msg_err "没有 nano/vi，请手动编辑 $CONFIG_DIR/config.json"
    fi
    msg_info "改完选 6 重启生效"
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
    printf '%s=== 生成 V2bX 配置（按提示输入，回车用默认值）===%s\n' "$C_BCYAN" "$C_RESET"
    local api_host api_key node_id proto_choice node_type core_choice core cert_choice cert_mode def_core def_cert
    while true; do
        read -r -p "1) 面板地址 ApiHost（如 http://1.2.3.4:15000）: " api_host
        [ -n "$api_host" ] && break
        msg_warn "不能为空，请重新输入"
    done
    while true; do
        read -r -p "2) 面板 token ApiKey: " api_key
        [ -n "$api_key" ] && break
        msg_warn "不能为空，请重新输入"
    done
    while true; do
        read -r -p "3) 节点 ID NodeID（数字）: " node_id
        case "$node_id" in
            ''|*[!0-9]*) msg_warn "请输入纯数字" ;;
            *) break ;;
        esac
    done
    msg_info "4) 节点协议 NodeType，选数字："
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
            *) msg_warn "请输入 1-7" ;;
        esac
    done
    # 内核推荐：hysteria2/tuic/anytls -> sing 或 hy2；其余 xray
    case "$node_type" in
        hysteria2) def_core="hysteria2" ;;
        tuic|anytls) def_core="sing" ;;
        *) def_core="xray" ;;
    esac
    msg_info "5) 内核 Core，选数字（推荐 $def_core）："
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
            *) msg_warn "请输入 1-3 或直接回车" ;;
        esac
    done
    # hy2 不允许 CertMode none，默认 self
    if [ "$node_type" = "hysteria2" ]; then def_cert="self"; else def_cert="none"; fi
    msg_info "6) 证书模式 CertMode，选数字（默认 $def_cert）："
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
            *) msg_warn "请输入 1-5 或直接回车" ;;
        esac
    done
    if [ "$node_type" = "hysteria2" ] && [ "$cert_mode" = "none" ]; then
        msg_warn "注意：hysteria2 不允许 CertMode none，已自动改为 self"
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
      "Timeout": 10,
      "ListenIP": "0.0.0.0",
      "SendIP": "0.0.0.0",
      "DeviceOnlineMinTraffic": 200,
      "ReportMinTraffic": 0,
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
            msg_err "错误：生成的配置 JSON 不合法，已保留旧配置，未覆盖"
            rm -f "$tmp"
            return 1
        fi
    fi
    mv "$tmp" "$CONFIG_DIR/config.json"
    chmod 600 "$CONFIG_DIR/config.json"
    echo ""
    msg_ok "配置已生成：$CONFIG_DIR/config.json"
    echo "  面板: $api_host  节点ID: $node_id  协议: $node_type  内核: $core  证书: $cert_mode"
    if [ "$cert_mode" = "dns" ] || [ "$cert_mode" = "http" ] || [ "$cert_mode" = "file" ] || [ "$cert_mode" = "self" ]; then
        echo "  提醒：证书模式 $cert_mode 需确认 CertDomain 等字段，选 0 可修改"
    fi
    # 生成后自动启动，不用返回菜单按 4
    if ! is_installed; then
        msg_warn "V2bX 尚未安装，配置已保存。选 1 安装后会自动按此配置启动"
        return 0
    fi
    if [ ! -f "$SERVICE_FILE" ]; then
        write_service
    fi
    msg_step "==> 自动启动 V2bX（开机自启 + 重启）..."
    systemctl enable V2bX >/dev/null 2>&1
    if systemctl restart V2bX 2>/dev/null; then
        sleep 2
        if is_running; then
            msg_ok "V2bX 已启动，状态: 运行中（开机自启: 是）"
            msg_info "选 8 看日志确认对接成功（应看到节点/用户同步）"
        else
            msg_err "V2bX 启动后未运行，请选 8 查看日志排查"
            systemctl status V2bX --no-pager -n 20 2>/dev/null || true
        fi
    else
        msg_err "V2bX 启动失败，请选 8 查看日志排查（journalctl -u V2bX -n 100）"
    fi
}

do_bbr() {
    check_root || return
    local cur
    cur=$(sysctl -n net.ipv4.tcp_congestion_control 2>/dev/null)
    if [ "$cur" = "bbr" ]; then
        msg_ok "BBR 已经开启，无需重复操作"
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
        msg_ok "BBR 开启成功"
    else
        msg_warn "BBR 未生效（当前：${cur:-未知}），可能是内核版本太低（需要 4.9+）或容器环境不支持"
    fi
}

do_upgrade_script() {
    check_root || return
    msg_step "==> 下载最新管理脚本..."
    local tmp
    tmp=$(mktemp)
    if download "$SCRIPT_URL" "$tmp"; then
        cp -f "$tmp" "$MENU_BIN" && chmod +x "$MENU_BIN"
        msg_ok "维护脚本已升级，以后输 v2bx 打开菜单"
    else
        msg_err "下载失败"
    fi
    rm -f "$tmp"
}

do_open_ports() {
    check_root || return
    local ans
    msg_warn "注意：这会放行 VPS 所有网络端口（关闭防火墙限制），确定吗？"
    read -r -p "输入 y 继续，其他取消: " ans
    case "$ans" in
        y|Y) ;;
        *) msg_warn "已取消"; return ;;
    esac
    local done_something=0
    if command -v ufw >/dev/null 2>&1; then
        ufw disable
        msg_ok "ufw 已关闭"
        done_something=1
    fi
    if command -v firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld 2>/dev/null; then
        systemctl stop firewalld
        systemctl disable firewalld
        msg_ok "firewalld 已停止并取消开机自启"
        done_something=1
    fi
    if command -v iptables >/dev/null 2>&1; then
        iptables -P INPUT ACCEPT
        iptables -P FORWARD ACCEPT
        iptables -P OUTPUT ACCEPT
        iptables -F
        msg_ok "iptables 规则已清空，默认策略 ACCEPT"
        done_something=1
    fi
    [ "$done_something" = "0" ] && msg_warn "未检测到 ufw/firewalld/iptables，无需操作（云厂商安全组请在控制台放行）"
    msg_info "完成。提醒：云厂商控制台的安全组也要放行节点端口"
}

# ---------- 菜单 ----------
show_menu() {
    clear 2>/dev/null || true
    printf '%s╔════════════════════════════════════════════════╗%s\n' "$C_BCYAN" "$C_RESET"
    printf '%s║%s  %sV2bX 后端管理脚本%s %s（不适用于 docker）%s         %s║%s\n' "$C_BCYAN" "$C_RESET" "$C_BOLD$C_BGREEN" "$C_RESET" "$C_DIM" "$C_RESET" "$C_BCYAN" "$C_RESET"
    printf '%s║%s  %shttps://github.com/emperorkingdom/hello-world%s %s║%s\n' "$C_BCYAN" "$C_RESET" "$C_BLUE" "$C_RESET" "$C_BCYAN" "$C_RESET"
    printf '%s╚════════════════════════════════════════════════╝%s\n' "$C_BCYAN" "$C_RESET"
    # 编号青色加粗，文字默认色；分组标题分隔线
    menu_item() { printf '  %s%2s.%s %s\n' "$C_BCYAN" "$1" "$C_RESET" "$2"; }
    menu_sep()  { printf '%s  ── %s ─────────────────────────%s\n' "$C_DIM$C_MAGENTA" "$1" "$C_RESET"; }
    menu_item 0 "修改配置"
    menu_sep "安装管理"
    menu_item 1 "安装 V2bX"
    menu_item 2 "更新 V2bX"
    printf '  %s%2s.%s %s%s%s\n' "$C_BRED" 3 "$C_RESET" "$C_RED" "卸载 V2bX" "$C_RESET"
    menu_sep "服务控制"
    menu_item 4 "启动 V2bX"
    menu_item 5 "停止 V2bX"
    menu_item 6 "重启 V2bX"
    menu_item 7 "查看 V2bX 状态"
    menu_item 8 "查看 V2bX 日志"
    menu_sep "开机自启"
    menu_item 9 "设置 V2bX 开机自启"
    menu_item 10 "取消 V2bX 开机自启"
    menu_sep "工具"
    menu_item 11 "一键安装 bbr（最新内核）"
    menu_item 12 "查看 V2bX 版本"
    menu_item 13 "生成 X25519 密钥"
    menu_item 14 "升级 V2bX 维护脚本"
    printf '  %s%2s.%s %s%s%s\n' "$C_BYELLOW" 15 "$C_RESET" "$C_BOLD$C_BYELLOW" "生成 V2bX 配置文件（引导式）" "$C_RESET"
    printf '  %s%2s.%s %s%s%s\n' "$C_BYELLOW" 16 "$C_RESET" "$C_YELLOW" "放行 VPS 的所有网络端口" "$C_RESET"
    menu_item 17 "退出脚本"
    echo ""
    if is_running; then
        printf '  %sV2bX状态:%s %s● 运行中%s\n' "$C_BOLD" "$C_RESET" "$C_BGREEN" "$C_RESET"
    elif is_installed; then
        printf '  %sV2bX状态:%s %s● 未运行%s\n' "$C_BOLD" "$C_RESET" "$C_BRED" "$C_RESET"
    else
        printf '  %sV2bX状态:%s %s● 未安装%s\n' "$C_BOLD" "$C_RESET" "$C_BYELLOW" "$C_RESET"
    fi
    if is_enabled; then
        printf '  %s是否开机自启:%s %s是%s\n' "$C_BOLD" "$C_RESET" "$C_GREEN" "$C_RESET"
    else
        printf '  %s是否开机自启:%s %s否%s\n' "$C_BOLD" "$C_RESET" "$C_YELLOW" "$C_RESET"
    fi
    echo ""
}

main() {
    if [ "${1:-}" = "--update" ]; then
        do_update "${2:-}"
        return $?
    fi
    # 非交互环境（管道/重定向）不要死等输入
    if [ ! -t 0 ]; then
        echo "V2bX 后端管理脚本需要交互终端运行。"
        echo "请在终端执行：bash install.sh，或安装后输 v2bx 打开菜单。"
        exit 0
    fi
    while true; do
        show_menu
        local choice
        read -r -p "${C_BCYAN}请输入选择 [0-17]: ${C_RESET}" choice
        case "$choice" in
            0) do_edit_config ;;
            1) do_install ;;
            2) do_update ;;
            3) do_uninstall ;;
            4) systemctl start V2bX && msg_ok "已启动" ;;
            5) systemctl stop V2bX && msg_warn "已停止" ;;
            6) systemctl restart V2bX && msg_ok "已重启" ;;
            7) systemctl status V2bX --no-pager ;;
            8) journalctl -u V2bX -n 100 --no-pager; echo "（实时日志：journalctl -u V2bX -f）" ;;
            9) systemctl enable V2bX && msg_ok "已设置开机自启" ;;
            10) systemctl disable V2bX && msg_warn "已取消开机自启" ;;
            11) do_bbr ;;
            12) if is_installed; then "$BIN" version; else msg_err "V2bX 未安装"; fi ;;
            13) if is_installed; then "$BIN" x25519; else msg_err "V2bX 未安装"; fi ;;
            14) do_upgrade_script ;;
            15) do_gen_config ;;
            16) do_open_ports ;;
            17) msg_info "退出"; exit 0 ;;
            *) msg_err "输入错误，请输入 0-17" ;;
        esac
        echo ""
        read -r -p "${C_DIM}按回车返回菜单...${C_RESET}" _
    done
}

main "$@"
