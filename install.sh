#!/bin/bash
# V2bX 修复更新版一键安装脚本（Wei 定制版 v0.1.0-wei）
set -e

DOWNLOAD_URL="https://github.com/emperorkingdom/hello-world/releases/download/v0.1.0-wei/V2bX-wei-linux-amd64.tar.gz"
INSTALL_DIR="/usr/local/V2bX"
CONFIG_DIR="/etc/V2bX"

# 检测架构
ARCH=$(uname -m)
if [ "$ARCH" != "x86_64" ]; then
    echo "错误：本包仅支持 amd64 (x86_64)，当前架构为 $ARCH"
    exit 1
fi

# 需要 root
if [ "$(id -u)" != "0" ]; then
    echo "错误：请用 root 运行本脚本"
    exit 1
fi

echo "==> 下载 V2bX 修复更新版..."
TMPDIR=$(mktemp -d)
cd "$TMPDIR"
if command -v wget >/dev/null 2>&1; then
    wget -O V2bX.tar.gz "$DOWNLOAD_URL"
elif command -v curl >/dev/null 2>&1; then
    curl -L -o V2bX.tar.gz "$DOWNLOAD_URL"
else
    echo "错误：需要 wget 或 curl"
    exit 1
fi

echo "==> 解压到 $INSTALL_DIR ..."
mkdir -p "$INSTALL_DIR"
tar -xzf V2bX.tar.gz -C "$INSTALL_DIR"
chmod +x "$INSTALL_DIR/V2bX"

echo "==> 准备配置目录 $CONFIG_DIR ..."
mkdir -p "$CONFIG_DIR"
if [ ! -f "$CONFIG_DIR/config.json" ]; then
    cp "$INSTALL_DIR/config.json" "$CONFIG_DIR/config.json"
    echo "已放入示例配置 $CONFIG_DIR/config.json，请修改后再启动"
else
    echo "已有配置 $CONFIG_DIR/config.json，不覆盖"
fi

echo "==> 写入 systemd 服务..."
cat > /etc/systemd/system/V2bX.service <<EOF
[Unit]
Description=V2bX node server (Wei fixed build)
After=network.target nss-lookup.target

[Service]
Type=simple
WorkingDirectory=$INSTALL_DIR
ExecStart=$INSTALL_DIR/V2bX server -c $CONFIG_DIR/config.json
Restart=on-failure
RestartSec=5
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable V2bX

cd /
rm -rf "$TMPDIR"

echo ""
echo "安装完成。版本信息："
"$INSTALL_DIR/V2bX" version || true
echo ""
echo "下一步：编辑 $CONFIG_DIR/config.json，改这三项："
echo "  ApiHost  - 你的 V2board 面板地址"
echo "  ApiKey   - 面板通讯密钥"
echo "  NodeID   - 面板里建的节点 ID"
echo "改完执行：systemctl restart V2bX"
echo "看日志：journalctl -u V2bX -f"
