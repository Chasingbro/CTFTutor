package probe

// EvaluatePlatformSubmission 是 platform_submission 的纯函数判定：
// facts（sub_flag_id → 最新提交状态）由 server 层从 DB 取好传入；
// 只有 submitted 计通过，unknown/rejected 一律不通过（spec §7.5.6）。
func EvaluatePlatformSubmission(mode string, states map[string]string) bool {
	switch mode {
	case "single":
		return states[""] == "submitted"
	case "any":
		for _, st := range states {
			if st == "submitted" {
				return true
			}
		}
		return false
	case "all":
		if len(states) == 0 {
			return false
		}
		for _, st := range states {
			if st != "submitted" {
				return false
			}
		}
		return true
	default:
		return false
	}
}
