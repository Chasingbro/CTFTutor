package executor

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

const (
	vmFixturePath       = "/usr/local/lib/ctftutor/fixture.py"
	vmReadyPath         = "/run/ctftutor-worker-ready"
	vmClearResolverPath = "/usr/local/lib/ctftutor/clear-resolver.sh"

	// Unlink the inherited entry, never truncate through a symlink into another file.
	// This runs only inside the disposable guest, not against its read-only parent.
	vmClearResolverScript = `#!/bin/sh
set -eu
rm -f -- /etc/resolv.conf
tmp=$(mktemp /etc/resolv.conf.XXXXXX)
trap 'rm -f -- "$tmp"' EXIT
chown 0:0 "$tmp"
chmod 0644 "$tmp"
mv -fT -- "$tmp" /etc/resolv.conf
test -f /etc/resolv.conf
test ! -L /etc/resolv.conf
count=$(awk '/^[[:space:]]*nameserver[[:space:]]+[^[:space:]]+/ {n++} END {print n+0}' /etc/resolv.conf)
test "$count" -eq 0
`
)

type vmSeedInput struct {
	RunID           string
	GuestIPv4Prefix string
	InterfaceMAC    string
	// FixtureSource is trusted local file content, never RunStartPayload command text.
	FixtureSource string
	// ClientBundleDir 只给 VM 客户端路径预建 worker 可写的固定 bundle 目录；fixture
	// 运行的 guest 布局因此保持 U10 原样。
	ClientBundleDir bool
	// BuiltinWorker 表示 guest 镜像自带固定 worker：seed 不再投放 fixture，也不再
	// 接受 fixture 源码。
	BuiltinWorker bool
}

// vmSeedSensitive contains guest host private material and host-only worker private material.
type vmSeedSensitive struct {
	userData, metaData, networkConfig []byte
	workerKey                         ed25519.PrivateKey
	hostKey                           ssh.PublicKey
}

func (vmSeedSensitive) String() string     { return "vmSeedSensitive{redacted}" }
func (s vmSeedSensitive) GoString() string { return s.String() }

// destroy clears owned byte buffers best-effort, not all historical Go/library copies.
func (s *vmSeedSensitive) destroy() {
	if s == nil {
		return
	}
	clear(s.workerKey)
	clear(s.userData)
	clear(s.metaData)
	clear(s.networkConfig)
	s.workerKey, s.userData, s.metaData, s.networkConfig = nil, nil, nil, nil
	s.hostKey = nil
}

// newVMSeed only generates data; the caller must enforce host ACL before NIC attach/start.
func newVMSeed(in vmSeedInput) (*vmSeedSensitive, error) {
	if !runIDPattern.MatchString(in.RunID) {
		return nil, errors.New("VM seed: invalid run ID")
	}
	prefix, err := netip.ParsePrefix(in.GuestIPv4Prefix)
	if err != nil || !prefix.Addr().Is4() || !prefix.Addr().IsPrivate() || prefix.Addr().IsLoopback() || prefix.Addr().IsUnspecified() || prefix.Addr().IsMulticast() {
		return nil, errors.New("VM seed: invalid private IPv4 prefix")
	}
	// Both ends must be private: checking only the guest address permits public supernets.
	last := prefix.Masked().Addr().As4()
	for bit := prefix.Bits(); bit < 32; bit++ {
		last[bit/8] |= 1 << (7 - bit%8)
	}
	if prefix.Bits() == 0 || !prefix.Masked().Addr().IsPrivate() || !netip.AddrFrom4(last).IsPrivate() {
		return nil, errors.New("VM seed: invalid private IPv4 prefix")
	}
	mac, err := net.ParseMAC(in.InterfaceMAC)
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || bytes.Equal(mac, make([]byte, 6)) {
		return nil, errors.New("VM seed: invalid interface MAC")
	}
	userPub, userPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, errors.New("VM seed: worker identity generation failed")
	}
	seed := &vmSeedSensitive{workerKey: userPriv}
	success := false
	defer func() {
		if !success {
			seed.destroy()
		}
	}()
	hostPub, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	defer clear(hostPriv)
	if err != nil {
		return nil, errors.New("VM seed: guest identity generation failed")
	}
	userSSH, err := ssh.NewPublicKey(userPub)
	if err != nil {
		return nil, errors.New("VM seed: worker public key encoding failed")
	}
	hostSSH, err := ssh.NewPublicKey(hostPub)
	if err != nil {
		return nil, errors.New("VM seed: host public key encoding failed")
	}
	hostPEM, err := ssh.MarshalPrivateKey(hostPriv, "")
	if err != nil {
		return nil, errors.New("VM seed: host private key encoding failed")
	}
	defer clear(hostPEM.Bytes)
	hostEncoded := pem.EncodeToMemory(hostPEM)
	defer clear(hostEncoded)
	clear(hostPriv)
	clear(hostPEM.Bytes)
	identity := "ctftutor-" + in.RunID
	file := func(path, mode, content string) map[string]any {
		return map[string]any{"path": path, "owner": "root:root", "permissions": mode, "content": content}
	}
	// Replace the main config, not a drop-in: OpenSSH permits multiple additive HostKey entries.
	sshConfig := "HostKey /etc/ssh/ssh_host_ed25519_key\nPermitRootLogin no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitEmptyPasswords no\nPubkeyAuthentication yes\nAuthenticationMethods publickey\nAllowUsers worker\nAuthorizedKeysFile .ssh/authorized_keys\nUsePAM yes\n"
	setup := "set -eu\n/bin/sh " + vmClearResolverPath + "\n/usr/sbin/sshd -t\nsysctl -w net.ipv6.conf.worker0.disable_ipv6=1\nsystemctl restart ssh\numask 022\nprintf '%s\\n' '" + in.RunID + "' > " + vmReadyPath + "\nchmod 0444 " + vmReadyPath + "\n"
	written := []any{file(vmClearResolverPath, "0700", vmClearResolverScript), file("/etc/ssh/sshd_config", "0644", sshConfig), file("/etc/sysctl.d/99-ctftutor-ipv6.conf", "0644", "net.ipv6.conf.worker0.disable_ipv6 = 1\n")}
	if in.BuiltinWorker && in.FixtureSource != "" {
		return nil, errors.New("VM seed: builtin worker does not accept a fixture source")
	}
	if !in.BuiltinWorker {
		written = append([]any{file(vmFixturePath, "0444", in.FixtureSource)}, written...)
	}
	user := map[string]any{
		"hostname": identity, "preserve_hostname": false, "manage_etc_hosts": true,
		"disable_root": true, "ssh_pwauth": false, "ssh_deletekeys": false,
		"ssh_keys":    map[string]string{"ed25519_private": string(hostEncoded), "ed25519_public": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostSSH)))},
		"users":       []any{map[string]any{"name": "worker", "shell": "/bin/bash", "lock_passwd": true, "ssh_authorized_keys": []string{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(userSSH)))}}},
		"bootcmd":     [][]string{{"systemctl", "mask", "--now", "sshkeys.service", "regenerate-ssh-host-keys.service"}},
		"write_files": written,
		"runcmd":      [][]string{{"/bin/sh", "-c", setup}},
	}
	network := map[string]any{"version": 2, "ethernets": map[string]any{"worker0": map[string]any{"match": map[string]string{"macaddress": mac.String()}, "set-name": "worker0", "dhcp4": false, "dhcp6": false, "accept-ra": false, "link-local": []string{}, "addresses": []string{prefix.String()}}}}
	userData, err := yaml.Marshal(user)
	if err != nil {
		return nil, errors.New("VM seed: user-data encoding failed")
	}
	defer clear(userData)
	clear(hostEncoded)
	seed.userData = append([]byte("#cloud-config\n"), userData...)
	metaData, err := yaml.Marshal(map[string]string{"instance-id": identity, "local-hostname": identity})
	if err != nil {
		return nil, errors.New("VM seed: meta-data encoding failed")
	}
	seed.metaData = metaData
	networkConfig, err := yaml.Marshal(network)
	if err != nil {
		return nil, errors.New("VM seed: network-config encoding failed")
	}
	seed.networkConfig, seed.hostKey = networkConfig, hostSSH
	success = true
	return seed, nil
}

func (s vmSeedSensitive) sshClientConfig() *ssh.ClientConfig {
	if len(s.workerKey) != ed25519.PrivateKeySize {
		return nil
	}
	signer, err := ssh.NewSignerFromKey(s.workerKey)
	if err != nil {
		return nil
	}
	pin := append([]byte(nil), s.hostKey.Marshal()...)
	return &ssh.ClientConfig{User: "worker", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyAlgorithms: []string{ssh.KeyAlgoED25519}, Timeout: 10 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if key == nil || key.Type() != ssh.KeyAlgoED25519 || !bytes.Equal(key.Marshal(), pin) {
				return errors.New("VM SSH host key pin mismatch")
			}
			return nil
		}}
}
