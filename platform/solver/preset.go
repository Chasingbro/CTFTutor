// Package solver 的 Arena 预设：不同 Arena 类平台的时序与预算默认值。
// 值出处：hardening 计划（docs/plans/2026-12-13-arena-hardening-presets.md E2），
// 由两场真实 attempt 轨迹实证校准（2026-12-13）；全部数值可被 CTF_WORKER_* env 覆盖。
package solver

import "time"

// ArenaPreset 是一类 Arena 平台的运行时默认值。StartTimeout 必须大于平台
// provisioning 预算（Cyber Arena 实测 15–30s），否则 Start 必超时弃题留孤儿。
type ArenaPreset struct {
	Name                  string
	StartTimeout          time.Duration
	RequestTimeout        time.Duration
	SubmitCap             int           // per-challenge 提交预算
	PoCSubmitCap          int           // exit_code 语义题自适应提交预算（P1-2）
	SubmitInterval        time.Duration // 提交最小间隔
	ChallengeSoftDeadline time.Duration // 首轮单题软限（含 Settlement）
	SweepSoftDeadline     time.Duration // 扫尾轮单题软限（含 Settlement）
	Concurrency           int           // 默认并发路数
	DefaultBudget         time.Duration // attempt 总预算缺省
	ContextWindow         int           // 上下文压缩窗口（token 数）
}

var (
	// CyberArenaPreset 是镜像的宿主平台取值（缺省预设）。
	CyberArenaPreset = ArenaPreset{
		Name:                  "cyber-arena",
		StartTimeout:          60 * time.Second,
		RequestTimeout:        15 * time.Second,
		SubmitCap:             8,
		PoCSubmitCap:          15,
		SubmitInterval:        10 * time.Second,
		ChallengeSoftDeadline: 18 * time.Minute,
		SweepSoftDeadline:     35 * time.Minute,
		Concurrency:           3,
		DefaultBudget:         4 * time.Hour,
		ContextWindow:         64000,
	}
	// GenericPreset 供其他 Arena 类平台：更长的服务端时序、更紧的提交预算。
	GenericPreset = ArenaPreset{
		Name:                  "generic",
		StartTimeout:          90 * time.Second,
		RequestTimeout:        30 * time.Second,
		SubmitCap:             5,
		PoCSubmitCap:          10,
		SubmitInterval:        15 * time.Second,
		ChallengeSoftDeadline: 18 * time.Minute,
		SweepSoftDeadline:     30 * time.Minute,
		Concurrency:           2,
		DefaultBudget:         4 * time.Hour,
		ContextWindow:         64000,
	}
)

// PresetByName 按名取预设；未知名返回 false，调用方按配置错误处理。
func PresetByName(name string) (ArenaPreset, bool) {
	switch name {
	case CyberArenaPreset.Name:
		return CyberArenaPreset, true
	case GenericPreset.Name:
		return GenericPreset, true
	}
	return ArenaPreset{}, false
}
