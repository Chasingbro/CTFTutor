#!/bin/bash
# VPN sidecar 入口：在独立 netns 内拉起隧道（WireGuard 或 OpenVPN）+ SOCKS5 出口。
# 连接级白名单（VPN_ALLOWED_CIDRS）强制决定隧道承载网段，杜绝 0.0.0.0/0 / redirect-gateway
# 污染默认路由；出口围栏只放行登记网段 + 隧道封装端点 + 回环 + 已建立连接，其余 DROP。
# SOCKS 出站绑定隧道接口（wg0 / tun0），目标看到的源 IP 必落在登记网段内。
set -euo pipefail

KIND="${VPN_KIND:-wireguard}"
CFG_SRC="/vpn/${VPN_CONFIG_FILE:-wg0.conf}"
CIDRS="${VPN_ALLOWED_CIDRS:-}"

if [ ! -r "$CFG_SRC" ]; then echo "config not readable: $CFG_SRC" >&2; exit 1; fi
if [ -z "$CIDRS" ]; then echo "VPN_ALLOWED_CIDRS empty: refuse to start" >&2; exit 1; fi

IFS=',' read -ra ARR <<< "$CIDRS"

if [ "$KIND" = "openvpn" ]; then
  # OpenVPN：route-nopull 不拉取服务端推送路由（含默认路由）；再剥离配置里的
  # redirect-gateway / 裸 route 行，只由下面显式 ip route 把登记网段送进 tun0。
  RUN_CFG="/run/client.ovpn"
  # busybox sed 不支持地址命令的 I 标志，用 grep -viE 剥离（大小写不敏感）。
  grep -viE '^[[:space:]]*(redirect-gateway|route)[[:space:]]' "$CFG_SRC" > "$RUN_CFG" || true
  chmod 600 "$RUN_CFG"
  openvpn --config "$RUN_CFG" --route-nopull --dev tun0 --daemon --log /run/openvpn.log
  for _ in $(seq 1 60); do ip link show tun0 >/dev/null 2>&1 && break; sleep 1; done
  if ! ip link show tun0 >/dev/null 2>&1; then
    echo "tun0 not up" >&2; tail -n 20 /run/openvpn.log >&2; exit 1
  fi
  for c in "${ARR[@]}"; do
    c="$(echo "$c" | xargs)"
    if [ -n "$c" ]; then ip route replace "$c" dev tun0; fi
  done
  # 封装端点：remote <host> <port> [proto]，默认 udp。
  REMOTE_LINE="$(grep -iE '^[[:space:]]*remote[[:space:]]' "$RUN_CFG" | head -1 || true)"
  EP_HOST="$(echo "$REMOTE_LINE" | awk '{print $2}')"
  EP_PORT="$(echo "$REMOTE_LINE" | awk '{print $3}')"
  EP_PROTO="$(echo "$REMOTE_LINE" | awk '{print $4}')"
  [ -n "$EP_PROTO" ] || EP_PROTO="udp"
  case "$EP_HOST" in
    *[!0-9.]*) EP_HOST="$(getent hosts "$EP_HOST" | awk '{print $1}' | head -1)" ;;
  esac
  EXT_IF="tun0"
else
  # WireGuard：强制 AllowedIPs = 登记网段（忽略用户配置里的任何 AllowedIPs）。
  RUN_CFG="/run/wg0.conf"
  sed -E "s|^[[:space:]]*AllowedIPs[[:space:]]*=.*|AllowedIPs = ${CIDRS}|I" "$CFG_SRC" > "$RUN_CFG"
  if ! grep -qiE '^[[:space:]]*AllowedIPs' "$RUN_CFG"; then
    printf '\nAllowedIPs = %s\n' "$CIDRS" >> "$RUN_CFG"
  fi
  chmod 600 "$RUN_CFG"
  wg-quick up "$RUN_CFG"
  ENDPOINT="$(wg show wg0 endpoints | awk '{print $2}' | head -1)"
  EP_HOST="${ENDPOINT%:*}"
  EP_PORT="${ENDPOINT##*:}"
  EP_PROTO="udp"
  case "$EP_HOST" in
    *[!0-9.]*) EP_HOST="$(getent hosts "$EP_HOST" | awk '{print $1}' | head -1)" ;;
  esac
  EXT_IF="wg0"
fi

# 出口围栏：放行回环 + 封装端点 + 登记网段 + 已建立连接，其余 DROP。
iptables -A OUTPUT -o lo -j ACCEPT
if [ -n "$EP_HOST" ] && [ -n "$EP_PORT" ]; then
  iptables -A OUTPUT -d "$EP_HOST" -p "$EP_PROTO" --dport "$EP_PORT" -j ACCEPT
fi
for c in "${ARR[@]}"; do
  c="$(echo "$c" | xargs)"
  if [ -n "$c" ]; then iptables -A OUTPUT -d "$c" -j ACCEPT; fi
done
iptables -A OUTPUT -m state --state ESTABLISHED,RELATED -j ACCEPT
iptables -A OUTPUT -j DROP

# Dante SOCKS5：无认证（仅回环发布到宿主），出站绑定隧道接口。
# 注意：1.4.3 单行 socks 规则在 command 之后再接 log/socksmethod 会语法错；
# 认证由全局 socksmethod/clientmethod: none 覆盖，规则只留 from/to/command。
cat > /run/sockd.conf <<EOF
logoutput: stderr
internal: 0.0.0.0 port = 1080
external: ${EXT_IF}
socksmethod: none
clientmethod: none
user.privileged: root
user.unprivileged: nobody
client pass { from: 0.0.0.0/0 to: 0.0.0.0/0 }
socks pass { from: 0.0.0.0/0 to: 0.0.0.0/0 command: connect }
EOF
exec sockd -f /run/sockd.conf