//go:build !windows

package connector

// 非 Windows 平台没有本机 Claude/pi 安装可发现；保留同名合同让连接器在
// Linux 上仍可编译，调用方必须把 ErrUnsupportedPlatform 当作「本平台不支持」，
// 不能当成「没有安装」。

func DefaultDiscoveryEnv() DiscoveryEnv { return DiscoveryEnv{} }

func DiscoverClients(env DiscoveryEnv) ([]DiscoveredInstall, error) {
	return nil, ErrUnsupportedPlatform
}
