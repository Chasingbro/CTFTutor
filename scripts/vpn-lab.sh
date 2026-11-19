#!/usr/bin/env bash
# 本机 VPN 靶场验收（计划书 §8 P1-5）。全程本地 docker，不触真实平台/第三方资产。
# 证明：sidecar 经 WireGuard 出站，目标看到的源 IP ∈ 登记网段；出口围栏拒绝未登记网段；
# AllowedIPs 被强制覆盖为登记网段（不污染默认路由）；隧道在独立 netns。临时密钥/容器跑完即删。
#
# 拓扑：SRV（wg 服务端，10.99.0.1/24，sleep 保活）← TGT（共享 SRV netns，python 回显源 IP）
#       CLI（sidecar，10.99.0.3，SOCKS5 出口）；后端/ curl 经 SOCKS 访问 TGT。
# 用法：bash scripts/vpn-lab.sh
set -euo pipefail
cd "$(dirname "$0")/.."

IMAGE="${ARTEX_VPN_SIDECAR_IMAGE:-ctftutor-vpn-sidecar:latest}"
SUF="$(date +%s)"
SRV="vpnlab-wg-$SUF"; TGT="vpnlab-tgt-$SUF"; CLI="vpnlab-cli-$SUF"
NETSEG="10.99.0.0/24"; SRV_WG="10.99.0.1"; CLI_WG="10.99.0.3"
WORK="$(mktemp -d)"
export MSYS_NO_PATHCONV=1

# 宿主默认路由快照（sidecar 在独立 netns，宿主路由表必须零接触）。
route_default() { route print 2>/dev/null | grep -E '^[[:space:]]*0\.0\.0\.0[[:space:]]+0\.0\.0\.0' || true; }
ROUTE_BEFORE="$(route_default)"

cleanup() { docker rm -f "$SRV" "$TGT" "$CLI" >/dev/null 2>&1 || true; rm -rf "$WORK"; }
trap cleanup EXIT

wgkey() { docker run --rm -i --entrypoint wg "$IMAGE" "$@"; }
SRV_PRIV="$(wgkey genkey)"; SRV_PUB="$(printf '%s' "$SRV_PRIV" | wgkey pubkey)"
CLI_PRIV="$(wgkey genkey)"; CLI_PUB="$(printf '%s' "$CLI_PRIV" | wgkey pubkey)"

# --- wg 服务端（保活，提供 netns 给目标共享）---
docker run -d --name "$SRV" --cap-add NET_ADMIN --device /dev/net/tun \
  -e SRV_PRIV="$SRV_PRIV" -e CLI_PUB="$CLI_PUB" --entrypoint sh "$IMAGE" -c '
    set -e
    cat > /run/wg0.conf <<EOF
[Interface]
PrivateKey = $SRV_PRIV
Address = 10.99.0.1/24
ListenPort = 51820
[Peer]
PublicKey = $CLI_PUB
AllowedIPs = 10.99.0.3/32
EOF
    wg-quick up /run/wg0.conf
    exec sleep infinity
  ' >/dev/null
SRV_IP="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$SRV")"
echo "[lab] wg server underlay IP = $SRV_IP"

# --- 目标 HTTP（共享 SRV netns，回显 TCP 源 IP；python 镜像免运行时 apk）---
docker run -d --name "$TGT" --network "container:$SRV" --entrypoint python python:3.12-slim -c '
from http.server import BaseHTTPRequestHandler, HTTPServer
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        body = ("REMOTE_ADDR=%s\n" % self.client_address[0]).encode()
        self.send_response(200); self.send_header("Content-Type","text/plain")
        self.send_header("Content-Length",str(len(body))); self.end_headers()
        self.wfile.write(body)
    def log_message(self,*a): pass
HTTPServer(("10.99.0.1",8080),H).serve_forever()
' >/dev/null

# --- sidecar 客户端（AllowedIPs 故意写 0.0.0.0/0，验证 entrypoint 强制覆盖）---
mkdir -p "$WORK/cfg"
cat > "$WORK/cfg/wg0.conf" <<EOF
[Interface]
PrivateKey = $CLI_PRIV
Address = $CLI_WG/32
[Peer]
PublicKey = $SRV_PUB
Endpoint = $SRV_IP:51820
AllowedIPs = 0.0.0.0/0
EOF
# MSYS_NO_PATHCONV=1 保护 --device /dev/net/tun，但也会让 -v 的 /tmp 路径原样传给
# Docker（VM 挂不到）；挂载源显式转成 Windows 混合路径（C:/... 不被 MSYS 改写）。
CFG_MOUNT="$(cygpath -m "$WORK/cfg")"
docker run -d --name "$CLI" --cap-add NET_ADMIN --device /dev/net/tun \
  -p 127.0.0.1::1080 -v "$CFG_MOUNT:/vpn:ro" \
  -e VPN_KIND=wireguard -e VPN_CONFIG_FILE=wg0.conf -e VPN_ALLOWED_CIDRS="$NETSEG" \
  "$IMAGE" >/dev/null

# 等 SOCKS + 目标 + 握手就绪
SOCKS=""
for _ in $(seq 1 90); do
  P="$(docker port "$CLI" 1080 2>/dev/null | head -1 | sed 's/.*://' || true)"
  if [ -n "$P" ] && curl -s --max-time 2 --socks5 "127.0.0.1:$P" "http://$SRV_WG:8080/" >/dev/null 2>&1; then
    SOCKS="127.0.0.1:$P"; break
  fi
  sleep 1
done
if [ -z "$SOCKS" ]; then
  echo "[lab] FAIL: SOCKS/target never ready"
  echo "--- CLI logs ---"; docker logs "$CLI" 2>&1 | tail -20
  echo "--- TGT logs ---"; docker logs "$TGT" 2>&1 | tail -10
  exit 1
fi
echo "[lab] SOCKS = $SOCKS"

# --- 证据 1：经 VPN 出站，目标源 IP ∈ 登记网段 ---
BODY="$(curl -s --max-time 8 --socks5 "$SOCKS" "http://$SRV_WG:8080/")"
echo "[lab] target saw: $BODY"
case "$BODY" in
  *"REMOTE_ADDR=$CLI_WG"*) echo "[lab] PASS egress source IP = $CLI_WG (in $NETSEG)";;
  *) echo "[lab] FAIL: expected REMOTE_ADDR=$CLI_WG"; exit 1;;
esac

# --- 证据 2：AllowedIPs 被强制覆盖为登记网段 ---
AIPS="$(docker exec "$CLI" wg show wg0 allowed-ips | awk '{print $2}')"
echo "[lab] wg0 allowed-ips = $AIPS"
case "$AIPS" in
  *"$NETSEG"*) echo "[lab] PASS AllowedIPs enforced to $NETSEG";;
  *) echo "[lab] FAIL: AllowedIPs not enforced"; exit 1;;
esac

# --- 证据 3：出口围栏拒绝未登记网段 ---
if curl -s --max-time 6 --socks5 "$SOCKS" "http://10.88.0.1:8080/" >/dev/null 2>&1; then
  echo "[lab] FAIL: unregistered segment 10.88.0.1 reachable"; exit 1
else
  echo "[lab] PASS unregistered segment 10.88.0.1 rejected by egress fence"
fi

# --- 证据 4：wg 握手建立 ---
docker exec "$CLI" wg show wg0 latest-handshakes | awk '{print "[lab] handshake:", $0}'

# --- 证据 5：宿主默认路由前后不变（sidecar 独立 netns，零接触宿主路由表）---
ROUTE_AFTER="$(route_default)"
if [ "$ROUTE_BEFORE" = "$ROUTE_AFTER" ]; then
  echo "[lab] PASS host default route unchanged"
else
  echo "[lab] FAIL: host default route changed"; echo "before: $ROUTE_BEFORE"; echo "after: $ROUTE_AFTER"; exit 1
fi
echo "[lab] ALL PASS"