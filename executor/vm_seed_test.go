package executor

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

func seedInput() vmSeedInput {
	return vmSeedInput{RunID: "12-34", GuestIPv4Prefix: "192.168.77.2/24", InterfaceMAC: "00:15:5d:01:02:03", FixtureSource: "#!/usr/bin/python3\nprint('trusted fixture')\n"}
}
func seedMap(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal(data, &m); err != nil {
		t.Fatal("invalid seed YAML")
	}
	return m
}
func TestVMSeedDestroyClearsBuffers(t *testing.T) {
	s, err := newVMSeed(seedInput())
	if err != nil {
		t.Fatal(err)
	}
	buffers := [][]byte{s.workerKey, s.userData, s.metaData, s.networkConfig}
	for _, buffer := range buffers {
		if len(buffer) == 0 {
			t.Fatal("empty test buffer")
		}
	}
	destroyer, ok := any(s).(interface{ destroy() })
	if !ok {
		t.Fatal("seed has no unified destroy")
	}
	destroyer.destroy()
	destroyer.destroy()
	for _, buffer := range buffers {
		if !bytes.Equal(buffer, make([]byte, len(buffer))) {
			t.Fatal("seed backing buffer not cleared")
		}
	}
	if s.sshClientConfig() != nil {
		t.Fatal("destroyed identity still usable")
	}
}

func TestVMSeedRoundTrip(t *testing.T) {
	in := seedInput()
	s, err := newVMSeed(in)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(s.userData, []byte("#cloud-config\n")) {
		t.Fatal("missing cloud-config header")
	}
	u := seedMap(t, s.userData)
	meta := seedMap(t, s.metaData)
	if u["hostname"] != "ctftutor-12-34" || meta["instance-id"] != "ctftutor-12-34" || meta["local-hostname"] != u["hostname"] {
		t.Fatal("run identity not bound")
	}
	if u["disable_root"] != true || u["ssh_pwauth"] != false || u["ssh_deletekeys"] != false {
		t.Fatal("unsafe SSH bootstrap")
	}
	if _, ok := u["ssh_genkeytypes"]; ok {
		t.Fatal("ssh_genkeytypes must be omitted: cloud-init 26.2 requires a nonempty array")
	}
	users := u["users"].([]any)
	worker := users[0].(map[string]any)
	if len(users) != 1 || worker["name"] != "worker" || worker["lock_passwd"] != true {
		t.Fatal("worker account not locked")
	}
	for _, key := range []string{"sudo", "passwd", "password", "groups"} {
		if _, ok := worker[key]; ok {
			t.Fatal("unexpected account privilege or credential")
		}
	}
	for _, key := range []string{"packages", "package_update", "package_upgrade", "device_token", "mcp", "prompt", "chpasswd"} {
		if _, ok := u[key]; ok {
			t.Fatal("unexpected seed field")
		}
	}
	keys := u["ssh_keys"].(map[string]any)
	host, err := ssh.ParsePrivateKey([]byte(keys["ed25519_private"].(string)))
	if err != nil {
		t.Fatal("invalid injected host key")
	}
	if keys["ed25519_public"] != strings.TrimSpace(string(ssh.MarshalAuthorizedKey(host.PublicKey()))) {
		t.Fatal("host public/private mismatch")
	}
	found := false
	sshConfig := false
	for _, v := range u["write_files"].([]any) {
		f := v.(map[string]any)
		if f["path"] == vmFixturePath {
			found = true
			if f["content"] != in.FixtureSource || f["owner"] != "root:root" || f["permissions"] != "0444" {
				t.Fatal("fixture not preserved or protected")
			}
		}
		if f["path"] == "/etc/ssh/sshd_config" {
			sshConfig = true
			c := f["content"].(string)
			if strings.Count(c, "HostKey ") != 1 || strings.Contains(c, "Include") || !strings.Contains(c, "HostKey /etc/ssh/ssh_host_ed25519_key\n") {
				t.Fatal("host key configuration not exclusive")
			}
		}
	}
	if !found || !sshConfig {
		t.Fatal("required files missing")
	}
	n := seedMap(t, s.networkConfig)
	eth := n["ethernets"].(map[string]any)["worker0"].(map[string]any)
	if n["version"] != 2 || eth["dhcp4"] != false || eth["dhcp6"] != false || eth["accept-ra"] != false || len(eth["link-local"].([]any)) != 0 || !reflect.DeepEqual(eth["addresses"], []any{in.GuestIPv4Prefix}) || eth["match"].(map[string]any)["macaddress"] != in.InterfaceMAC {
		t.Fatal("unexpected static network")
	}
	for _, key := range []string{"routes", "gateway4", "gateway6", "nameservers"} {
		if _, ok := eth[key]; ok {
			t.Fatal("unexpected route or DNS")
		}
	}
	if !reflect.DeepEqual(u["bootcmd"], []any{[]any{"systemctl", "mask", "--now", "sshkeys.service", "regenerate-ssh-host-keys.service"}}) {
		t.Fatal("host key regeneration services not masked")
	}
	cmds := u["runcmd"].([]any)
	last := cmds[len(cmds)-1].([]any)
	script := last[2].(string)
	if !strings.HasPrefix(script, "set -eu\n") || !strings.Contains(script, "sshd -t") || !strings.Contains(script, "12-34") || !strings.Contains(script, vmReadyPath) || strings.Index(script, "systemctl restart ssh") > strings.Index(script, vmReadyPath) {
		t.Fatal("ready marker not gated by initialization")
	}
}

// vmSeedShell runs only stdin scripts; the fixture creates its own disposable root.
func vmSeedShell(t *testing.T, script string, syntaxOnly bool) {
	t.Helper()
	args := []string{"-s"}
	if syntaxOnly {
		args = []string{"-n"}
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("wsl.exe", append([]string{"-d", "Ubuntu", "--exec", "sh"}, args...)...)
	} else {
		cmd = exec.Command("sh", args...)
	}
	cmd.Stdin = strings.NewReader(script)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shell fixture failed: %v\n%s", err, output)
	}
}

func TestVMSeedResolverBeforeReady(t *testing.T) {
	s, err := newVMSeed(seedInput())
	if err != nil {
		t.Fatal(err)
	}
	defer s.destroy()
	u := seedMap(t, s.userData)
	const cleanupPath = "/usr/local/lib/ctftutor/clear-resolver.sh"
	var cleanup string
	for _, v := range u["write_files"].([]any) {
		f := v.(map[string]any)
		if f["path"] == cleanupPath {
			if f["owner"] != "root:root" || f["permissions"] != "0700" {
				t.Fatal("resolver cleanup not root protected")
			}
			cleanup = f["content"].(string)
		}
	}
	if cleanup == "" {
		t.Fatal("missing inherited resolver cleanup script")
	}
	cmds := u["runcmd"].([]any)
	if len(cmds) != 1 {
		t.Fatal("bootstrap must gate readiness in one fail-fast shell")
	}
	setup := cmds[0].([]any)[2].(string)
	call := "/bin/sh " + cleanupPath + "\n"
	if !strings.HasPrefix(setup, "set -eu\n") || strings.Count(setup, call) != 1 || strings.Index(setup, call) > strings.Index(setup, vmReadyPath) {
		t.Fatal("resolver cleanup must complete before ready")
	}
	vmSeedShell(t, cleanup, true)
	vmSeedShell(t, setup, true)
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		t.Skip("resolver ownership fixture requires root; on Windows it uses WSL root in a disposable directory")
	}
	for _, scenario := range []string{"regular", "symlink", "missing", "directory", "write-failure", "verify-failure"} {
		t.Run(scenario, func(t *testing.T) {
			// Absolute guest paths are remapped only in this test, never in RunStartPayload.
			body := strings.ReplaceAll(cleanup, "/etc/resolv.conf", "./etc/resolv.conf")
			bootstrap := strings.ReplaceAll(setup, call, "./clear-resolver.sh\n")
			bootstrap = strings.ReplaceAll(bootstrap, "/usr/sbin/sshd -t", ":")
			bootstrap = strings.ReplaceAll(bootstrap, "sysctl -w net.ipv6.conf.worker0.disable_ipv6=1", ":")
			bootstrap = strings.ReplaceAll(bootstrap, "systemctl restart ssh", ":")
			bootstrap = strings.ReplaceAll(bootstrap, vmReadyPath, "./ready")
			fixture := `set -eu
root=$(mktemp -d)
trap 'rmdir "$root/etc/resolv.conf" 2>/dev/null || :; rm -f -- "$root/etc/resolv.conf" "$root"/etc/resolv.conf.* "$root/sentinel" "$root/clear-resolver.sh" "$root/bootstrap.sh" "$root/ready" "$root/bin/mktemp" "$root/bin/awk"; rmdir "$root/etc"; if test -d "$root/bin"; then rmdir "$root/bin"; fi; rmdir "$root"' EXIT
cd "$root"
mkdir etc
printf 'sentinel must stay unchanged\n' > sentinel
case SCENARIO in
regular) printf '# nameserver ignored\n nameserver 192.0.2.1\nnameserver 192.0.2.2\n' > etc/resolv.conf ;;
symlink) ln -s ../sentinel etc/resolv.conf ;;
missing) ;;
directory) mkdir etc/resolv.conf ;;
esac
cat > clear-resolver.sh <<'CLEANUP'
BODY
CLEANUP
chmod 0700 clear-resolver.sh
cat > bootstrap.sh <<'BOOTSTRAP'
SETUP
BOOTSTRAP
# Preserve real file operations, injecting only the failing boundary.
case SCENARIO in
write-failure)
  mkdir bin
  printf '#!/bin/sh\nexit 1\n' > bin/mktemp
  chmod 0700 bin/mktemp
  export PATH="$PWD/bin:$PATH"
  ;;
verify-failure)
  mkdir bin
  printf '#!/bin/sh\nprintf "1\\n"\n' > bin/awk
  chmod 0700 bin/awk
  export PATH="$PWD/bin:$PATH"
  ;;
esac
status=0
sh bootstrap.sh || status=$?
case SCENARIO in
directory|write-failure|verify-failure)
  test "$status" -ne 0
  test ! -e ready
  ;;
*)
  test "$status" -eq 0
  test -f ready
  test -f etc/resolv.conf
  test ! -L etc/resolv.conf
  test ! -s etc/resolv.conf
  test "$(awk '/^[[:space:]]*nameserver[[:space:]]+[^[:space:]]+/ {n++} END {print n+0}' etc/resolv.conf)" -eq 0
  test "$(stat -c %a etc/resolv.conf)" = 644
  test "$(stat -c %u:%g etc/resolv.conf)" = 0:0
  ;;
esac
test "$(cat sentinel)" = 'sentinel must stay unchanged'
`
			fixture = strings.ReplaceAll(fixture, "SCENARIO", scenario)
			fixture = strings.Replace(fixture, "BODY", body, 1)
			fixture = strings.Replace(fixture, "SETUP", bootstrap, 1)
			// Root is needed solely for the disposable file's ownership assertion.
			if runtime.GOOS == "windows" {
				cmd := exec.Command("wsl.exe", "-d", "Ubuntu", "-u", "root", "--exec", "sh", "-s")
				cmd.Stdin = strings.NewReader(fixture)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("resolver fixture failed: %v\n%s", err, output)
				}
			} else {
				vmSeedShell(t, fixture, false)
			}
		})
	}
}

func TestVMSeedIdentityAndPin(t *testing.T) {
	a, err := newVMSeed(seedInput())
	if err != nil {
		t.Fatal(err)
	}
	in := seedInput()
	in.RunID = "12-35"
	b, err := newVMSeed(in)
	if err != nil {
		t.Fatal(err)
	}
	ah := seedMap(t, a.userData)["ssh_keys"].(map[string]any)
	bh := seedMap(t, b.userData)["ssh_keys"].(map[string]any)
	au := seedMap(t, a.userData)["users"].([]any)[0].(map[string]any)["ssh_authorized_keys"]
	bu := seedMap(t, b.userData)["users"].([]any)[0].(map[string]any)["ssh_authorized_keys"]
	if reflect.DeepEqual(au, bu) || ah["ed25519_public"] == bh["ed25519_public"] {
		t.Fatal("run keys reused")
	}
	workerSigner, err := ssh.NewSignerFromKey(a.workerKey)
	if err != nil || !reflect.DeepEqual(au, []any{strings.TrimSpace(string(ssh.MarshalAuthorizedKey(workerSigner.PublicKey())))}) {
		t.Fatal("worker auth key not bound to authorized key")
	}
	cfg := a.sshClientConfig()
	if cfg.User != "worker" || len(cfg.Auth) != 1 || !reflect.DeepEqual(cfg.HostKeyAlgorithms, []string{ssh.KeyAlgoED25519}) {
		t.Fatal("unexpected SSH auth")
	}
	signer, _ := ssh.ParsePrivateKey([]byte(ah["ed25519_private"].(string)))
	if err := cfg.HostKeyCallback("ignored", &net.TCPAddr{}, signer.PublicKey()); err != nil {
		t.Fatal("expected pin rejected")
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	other, _ := ssh.NewPublicKey(pub)
	if cfg.HostKeyCallback("ignored", &net.TCPAddr{}, other) == nil {
		t.Fatal("different key accepted")
	}
	if cfg.HostKeyCallback("ignored", &net.TCPAddr{}, nil) == nil {
		t.Fatal("nil key accepted")
	}
	for _, v := range []any{a, *a} {
		for _, format := range []string{"%v", "%+v", "%#v"} {
			text := fmt.Sprintf(format, v)
			if strings.Contains(text, "PRIVATE KEY") || strings.Contains(text, ah["ed25519_private"].(string)) {
				t.Fatal("secret formatting leak")
			}
		}
	}
	workerPEM, err := ssh.MarshalPrivateKey(a.workerKey, "")
	if err != nil {
		t.Fatal("invalid worker key")
	}
	for _, data := range [][]byte{a.userData, a.metaData, a.networkConfig} {
		if bytes.Contains(data, a.workerKey) || bytes.Contains(data, pem.EncodeToMemory(workerPEM)) || bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString(a.workerKey.Seed()))) {
			t.Fatal("worker private key in seed")
		}
	}
}
func TestVMSeedRejectDeployment(t *testing.T) {
	for _, id := range []string{"", "abc", "1-2\n", "1/2", "1-2;id", strings.Repeat("1", 21) + "-2"} {
		in := seedInput()
		in.RunID = id
		if _, err := newVMSeed(in); err == nil {
			t.Fatal("invalid run accepted")
		}
	}
	for _, addr := range []string{"", "192.168.1.2", "8.8.8.8/24", "127.0.0.1/8", "0.0.0.0/24", "224.0.0.1/24", "::1/128", "::ffff:192.168.1.2/120", "192.168.1.2/33", "192.168.1.2/24\nroutes: []"} {
		in := seedInput()
		in.GuestIPv4Prefix = addr
		if _, err := newVMSeed(in); err == nil {
			t.Fatal("invalid address accepted")
		}
	}
	for _, mac := range []string{"", "00:00:00:00:00:00", "ff:ff:ff:ff:ff:ff", "01:15:5d:01:02:03", "00:15:5d:01:02:03\n", "00:15:5d:01:02:03:04:05"} {
		in := seedInput()
		in.InterfaceMAC = mac
		if _, err := newVMSeed(in); err == nil {
			t.Fatal("invalid MAC accepted")
		}
	}
}
func TestVMSeedPrivatePrefixBoundary(t *testing.T) {
	for _, tc := range []struct {
		prefix string
		valid  bool
	}{
		{"192.168.77.2/0", false},
		{"192.168.77.2/1", false},
		{"10.20.30.40/1", false},
		{"10.20.30.40/7", false},
		{"172.20.30.40/11", false},
		{"192.168.77.2/15", false},
		{"10.20.30.40/8", true},
		{"172.20.30.40/12", true},
		{"192.168.77.2/16", true},
		{"10.20.30.40/24", true},
		{"172.31.255.254/31", true},
		{"192.168.77.2/32", true},
	} {
		t.Run(tc.prefix, func(t *testing.T) {
			in := seedInput()
			in.GuestIPv4Prefix = tc.prefix
			s, err := newVMSeed(in)
			if !tc.valid {
				if err == nil || s != nil {
					t.Fatal("prefix extending outside private address space accepted")
				}
				return
			}
			if err != nil {
				t.Fatal("valid private prefix rejected")
			}
			n := seedMap(t, s.networkConfig)
			eth := n["ethernets"].(map[string]any)["worker0"].(map[string]any)
			if !reflect.DeepEqual(eth["addresses"], []any{tc.prefix}) || eth["dhcp4"] != false || eth["dhcp6"] != false || eth["accept-ra"] != false {
				t.Fatal("private static address changed or dynamic routes enabled")
			}
			for _, key := range []string{"routes", "gateway4", "gateway6"} {
				if _, ok := eth[key]; ok {
					t.Fatal("unexpected explicit route or gateway")
				}
			}
		})
	}
}

func TestVMSeedSSHClientConfigRejectsInvalidWorkerKey(t *testing.T) {
	s, err := newVMSeed(seedInput())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		key  ed25519.PrivateKey
	}{
		{"nil", nil},
		{"empty", ed25519.PrivateKey{}},
		{"short", make(ed25519.PrivateKey, ed25519.PrivateKeySize-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() != nil {
					t.Error("invalid worker key caused panic")
				}
			}()
			invalid := *s
			invalid.workerKey = tc.key
			if invalid.sshClientConfig() != nil {
				t.Fatal("invalid worker key accepted")
			}
		})
	}
	if s.sshClientConfig() == nil {
		t.Fatal("generated worker key rejected")
	}
}

func TestVMSeedSourceCannotInjectYAML(t *testing.T) {
	in := seedInput()
	in.FixtureSource = "\n---\n#cloud-config\nruncmd: [evil]\nssh_keys:\n  injected: true\n\x00"
	s, err := newVMSeed(in)
	if err != nil {
		t.Fatal(err)
	}
	u := seedMap(t, s.userData)
	for _, v := range u["write_files"].([]any) {
		f := v.(map[string]any)
		if f["path"] == vmFixturePath && f["content"] == in.FixtureSource {
			return
		}
	}
	t.Fatal("source round trip changed")
}
