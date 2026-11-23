package executor

import "testing"

// U1 合同测试：builtin_worker 运行类型与模型 capability 槽的协议边界。
func TestRunStartPayloadBuiltinWorkerAndModelCapability(t *testing.T) {
	p := fixtureRunStart()
	p.RuntimeKind = KindBuiltinWorker
	if err := p.Validate(); err != nil {
		t.Fatalf("builtin_worker kind must validate: %v", err)
	}

	// 合法模型 capability。
	p.Model = &RunModelCapability{EndpointID: MCPEndpointWorkerModel, Token: "model-token-notreal"}
	if err := p.Validate(); err != nil {
		t.Fatalf("valid model capability must validate: %v", err)
	}

	// 错误端点登记拒绝。
	bad := p
	bad.Model = &RunModelCapability{EndpointID: MCPEndpointSession, Token: "x"}
	if err := bad.Validate(); err == nil {
		t.Fatal("model capability with wrong endpoint must be rejected")
	}

	// 空令牌拒绝。
	empty := p
	empty.Model = &RunModelCapability{EndpointID: MCPEndpointWorkerModel, Token: "  "}
	if err := empty.Validate(); err == nil {
		t.Fatal("model capability with empty token must be rejected")
	}

	// 未知运行类型仍拒绝。
	unknown := p
	unknown.RuntimeKind = "bogus"
	unknown.Model = nil
	if err := unknown.Validate(); err == nil {
		t.Fatal("unknown runtime kind must be rejected")
	}
}

func TestValidStrategy(t *testing.T) {
	if !ValidStrategy(StrategyPlannerWorker) || !ValidStrategy(StrategyDirectCLI) {
		t.Fatal("known strategies must be valid")
	}
	if ValidStrategy("bogus") || ValidStrategy("") {
		t.Fatal("unknown/empty strategy must be invalid")
	}
}