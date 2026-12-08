# VPN sidecar：每平台账号一个独立 netns 容器，承载 WireGuard/OpenVPN + SOCKS5 出口。
# 仅用于本机隔离靶场与显式登记的远程靶机；ScopeGuard 三道闸门在后端不变。
FROM alpine:3.20
RUN apk add --no-cache wireguard-tools openvpn iproute2 iptables bash dante-server
COPY entrypoint.sh /entrypoint.sh
RUN sed -i 's/\r$//' /entrypoint.sh && chmod +x /entrypoint.sh
EXPOSE 1080
ENTRYPOINT ["/entrypoint.sh"]