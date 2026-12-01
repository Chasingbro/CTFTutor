package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

func sidebarValidTarget(formKey string) SidebarFormTarget {
	return SidebarFormTarget{
		PageKey:    "ctf",
		FormKey:    formKey,
		InstanceID: "instance-1",
		Label:      "表单",
		Route:      "/ctf",
	}
}

func sidebarProposalWithField(formKey, fieldID string, value any) SidebarFormProposal {
	p := SidebarFormProposal{
		ID:           "proposal-1",
		RunID:        "run-1",
		Target:       sidebarValidTarget(formKey),
		BaseRevision: "rev-1",
		Status:       SidebarProposalPending,
	}
	p.Fields = []SidebarProposedField{{
		FieldID:        fieldID,
		SuggestedValue: value,
		SourceIDs:      []string{"source-1"},
		Basis:          SidebarBasisExtracted,
	}}
	return p
}

func sidebarPatchWithField(formKey, fieldID string, value any) SidebarApprovedPatch {
	return SidebarApprovedPatch{
		ProposalID:       "proposal-1",
		Target:           sidebarValidTarget(formKey),
		ExpectedRevision: "rev-1",
		Fields: []SidebarPatchField{{
			FieldID: fieldID,
			Value:   value,
		}},
	}
}

func sidebarRequireErrIs(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("错误链不匹配: got %v, want errors.Is(%v)", err, want)
	}
}

func sidebarRequireNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("预期通过，实际报错: %v", err)
	}
}

func sidebarContains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// TestSidebarFormRegistrySchema 锁定四类受控表单、字段白名单与「注册表不含禁止字段」。
func TestSidebarFormRegistrySchema(t *testing.T) {
	wantForms := []string{"agenthub_connection", "challenge_draft", "platform_adapter_spec", "platform_challenge_filter"}
	if got := SidebarFormKeys(); !reflect.DeepEqual(got, wantForms) {
		t.Fatalf("注册表单不匹配: got %v want %v", got, wantForms)
	}
	for _, unknown := range []string{"", "challenge", "platform_adapter", "CHALLENGE_DRAFT"} {
		if SidebarFormRegistered(unknown) {
			t.Fatalf("未注册表单 %q 不应通过", unknown)
		}
	}

	wantFields := map[string][]string{
		"challenge_draft":           {"name", "description", "goal", "category", "difficulty", "connection_info"},
		"agenthub_connection":       {"label", "adapterKind", "baseUrl", "model", "template"},
		"platform_adapter_spec":     {"spec_version", "key", "label", "provenance", "base_url", "auth.mode", "auth.credential_fields", "capabilities.list_challenges.url", "pagination.mode", "limits.max_page_size", "evidence"},
		"platform_challenge_filter": {"search", "category", "difficulty", "unsolvedOnly", "candidateKeys"},
	}
	for formKey, required := range wantFields {
		ids := SidebarFormFieldIDs(formKey)
		if len(ids) == 0 {
			t.Fatalf("表单 %q 没有注册字段", formKey)
		}
		for _, fieldID := range required {
			if !sidebarContains(ids, fieldID) {
				t.Fatalf("表单 %q 缺少字段 %q，实际 %v", formKey, fieldID, ids)
			}
		}
		for _, fieldID := range ids {
			if SidebarFieldForbidden(fieldID) {
				t.Fatalf("注册表字段 %q 命中硬禁止集合", fieldID)
			}
		}
	}
}

// TestSidebarTargetSchema 校验目标身份与表单白名单。
func TestSidebarTargetSchema(t *testing.T) {
	for _, formKey := range SidebarFormKeys() {
		sidebarRequireNoErr(t, ValidateSidebarFormTarget(sidebarValidTarget(formKey)))
	}

	badTargets := []SidebarFormTarget{
		{},
		{PageKey: "p", FormKey: "not_registered", InstanceID: "i", Label: "l", Route: "/p"},
		{PageKey: "", FormKey: "challenge_draft", InstanceID: "i", Label: "l", Route: "/p"},
		{PageKey: "p", FormKey: "challenge_draft", InstanceID: "", Label: "l", Route: "/p"},
		{PageKey: "p", FormKey: "challenge_draft", InstanceID: "i", Label: "", Route: "/p"},
		{PageKey: "p", FormKey: "challenge_draft", InstanceID: "i", Label: "l", Route: "ctf"},
		{PageKey: strings.Repeat("p", 65), FormKey: "challenge_draft", InstanceID: "i", Label: "l", Route: "/p"},
	}
	for i, target := range badTargets {
		err := ValidateSidebarFormTarget(target)
		if err == nil {
			t.Fatalf("非法目标 #%d 未被拒绝", i)
		}
		if target.FormKey == "not_registered" {
			sidebarRequireErrIs(t, err, ErrSidebarFormUnknown)
		} else {
			sidebarRequireErrIs(t, err, ErrSidebarTargetInvalid)
		}
	}
}

// TestSidebarForbiddenFieldsExportSchema 提案（导出）路径显式拒绝全部硬禁止字段。
func TestSidebarForbiddenFieldsExportSchema(t *testing.T) {
	forbidden := []string{
		"token", "api_key", "apiKey", "password", "cookie", "secret",
		"private_key", "credential_ref", "command", "workdir",
		"bypass_perms", "bypassPerms", "role", "is_admin",
		"auth.token", "connection.api_key", "run.command",
	}
	for _, fieldID := range forbidden {
		p := sidebarProposalWithField("platform_adapter_spec", fieldID, "x")
		err := ValidateSidebarFormProposal(p)
		if err == nil {
			t.Fatalf("禁止字段 %q 未被拒绝", fieldID)
		}
		sidebarRequireErrIs(t, err, ErrSidebarFieldForbidden)
	}
}

// TestSidebarForbiddenFieldsPatchSchema 审核补丁（回填）路径同样拒绝全部硬禁止字段。
func TestSidebarForbiddenFieldsPatchSchema(t *testing.T) {
	forbidden := []string{
		"token", "api_key", "password", "cookie", "secret", "private_key",
		"credential_ref", "command", "workdir", "bypass_perms", "role", "is_admin",
	}
	for _, fieldID := range forbidden {
		patch := sidebarPatchWithField("agenthub_connection", fieldID, "x")
		err := ValidateSidebarApprovedPatch(patch)
		if err == nil {
			t.Fatalf("补丁禁止字段 %q 未被拒绝", fieldID)
		}
		sidebarRequireErrIs(t, err, ErrSidebarFieldForbidden)
	}
}

// TestSidebarProposalSchema 校验字段白名单、类型、枚举、长度、依据与来源形状。
func TestSidebarProposalSchema(t *testing.T) {
	valid := sidebarProposalWithField("challenge_draft", "name", "回显题")
	valid.Fields[0].OriginalValue = ""
	sidebarRequireNoErr(t, ValidateSidebarFormProposal(valid))

	cases := []struct {
		name string
		mut  func(p *SidebarFormProposal)
		want error
	}{
		{"未知字段", func(p *SidebarFormProposal) { p.Fields[0].FieldID = "flag" }, ErrSidebarFieldUnknown},
		{"类型不符", func(p *SidebarFormProposal) { p.Fields[0].SuggestedValue = 42 }, ErrSidebarFieldType},
		{"枚举越界", func(p *SidebarFormProposal) {
			p.Fields[0].FieldID = "difficulty"
			p.Fields[0].SuggestedValue = "insane"
		}, ErrSidebarFieldEnum},
		{"超出长度", func(p *SidebarFormProposal) {
			p.Fields[0].FieldID = "description"
			p.Fields[0].SuggestedValue = strings.Repeat("x", 8001)
		}, ErrSidebarFieldLength},
		{"依据非法", func(p *SidebarFormProposal) { p.Fields[0].Basis = "guessed" }, ErrSidebarProposalInvalid},
		{"重复字段", func(p *SidebarFormProposal) {
			p.Fields = append(p.Fields, p.Fields[0])
		}, ErrSidebarProposalInvalid},
		{"空字段", func(p *SidebarFormProposal) { p.Fields = nil }, ErrSidebarProposalInvalid},
		{"状态非法", func(p *SidebarFormProposal) { p.Status = "done" }, ErrSidebarProposalInvalid},
		{"来源过多", func(p *SidebarFormProposal) {
			p.Fields[0].SourceIDs = []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}
		}, ErrSidebarProposalInvalid},
		{"来源重复", func(p *SidebarFormProposal) { p.Fields[0].SourceIDs = []string{"s", "s"} }, ErrSidebarProposalInvalid},
		{"必填字段空建议", func(p *SidebarFormProposal) { p.Fields[0].SuggestedValue = nil }, ErrSidebarFieldRequired},
		{"原值类型不符", func(p *SidebarFormProposal) { p.Fields[0].OriginalValue = 7 }, ErrSidebarFieldType},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := sidebarProposalWithField("challenge_draft", "name", "回显题")
			tc.mut(&p)
			err := ValidateSidebarFormProposal(p)
			if err == nil {
				t.Fatalf("预期拒绝，实际通过")
			}
			sidebarRequireErrIs(t, err, tc.want)
		})
	}
}

// TestSidebarApprovedPatchSchema 校验回填补丁的字段白名单与类型/枚举。
func TestSidebarApprovedPatchSchema(t *testing.T) {
	valid := sidebarPatchWithField("challenge_draft", "name", "新题名")
	valid.Fields[0].ExpectedValue = "旧题名"
	sidebarRequireNoErr(t, ValidateSidebarApprovedPatch(valid))

	cases := []struct {
		name string
		mut  func(p *SidebarApprovedPatch)
		want error
	}{
		{"补丁值类型不符", func(p *SidebarApprovedPatch) { p.Fields[0].Value = 42 }, ErrSidebarFieldType},
		{"基线枚举越界", func(p *SidebarApprovedPatch) {
			p.Fields[0].FieldID = "difficulty"
			p.Fields[0].Value = "easy"
			p.Fields[0].ExpectedValue = "insane"
		}, ErrSidebarFieldEnum},
		{"未知字段", func(p *SidebarApprovedPatch) { p.Fields[0].FieldID = "flag" }, ErrSidebarFieldUnknown},
		{"重复字段", func(p *SidebarApprovedPatch) {
			p.Fields = append(p.Fields, p.Fields[0])
		}, ErrSidebarPatchInvalid},
		{"空字段", func(p *SidebarApprovedPatch) { p.Fields = nil }, ErrSidebarPatchInvalid},
		{"空基线版本", func(p *SidebarApprovedPatch) { p.ExpectedRevision = "" }, ErrSidebarPatchInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := sidebarPatchWithField("challenge_draft", "name", "新题名")
			tc.mut(&p)
			err := ValidateSidebarApprovedPatch(p)
			if err == nil {
				t.Fatalf("预期拒绝，实际通过")
			}
			sidebarRequireErrIs(t, err, tc.want)
		})
	}

	pointerPatch := sidebarPatchWithField("platform_adapter_spec", "/capabilities/list_challenges/url", "{{base_url}}/x")
	sidebarRequireErrIs(t, ValidateSidebarApprovedPatch(pointerPatch), ErrSidebarJSONPointer)
}

// TestSidebarAdapterSpecSchemaStablePaths 只接受声明稳定路径，拒绝任意 JSON Pointer
// 与未声明的父对象路径。
func TestSidebarAdapterSpecSchemaStablePaths(t *testing.T) {
	accepted := map[string]any{
		"spec_version":                        float64(1),
		"key":                                 "my-platform",
		"provenance":                          "official",
		"auth.mode":                           "bearer",
		"capabilities.list_challenges.url":    "{{base_url}}/api/challenges",
		"capabilities.list_challenges.method": "GET",
		"limits.max_page_size":                float64(100),
		"pagination.mode":                     "page",
	}
	for fieldID, value := range accepted {
		sidebarRequireNoErr(t, ValidateSidebarFieldValue("platform_adapter_spec", fieldID, value))
	}

	unknown := []string{
		"auth.credentials",
		"capabilities.list_challenges",
		"capabilities.list_challenges.unknown",
		"capabilities.attachments.op",
		"pagination",
	}
	for _, fieldID := range unknown {
		err := ValidateSidebarFieldValue("platform_adapter_spec", fieldID, map[string]any{})
		if err == nil {
			t.Fatalf("未声明路径 %q 未被拒绝", fieldID)
		}
		sidebarRequireErrIs(t, err, ErrSidebarFieldUnknown)
	}

	pointers := []string{
		"/capabilities/list_challenges/url",
		"#/auth/mode",
		"capabilities/list_challenges/url",
		"capabilities.list_challenges.url[0]",
		"auth~1mode",
		"capabilities.*.url",
	}
	for _, fieldID := range pointers {
		err := ValidateSidebarFieldValue("platform_adapter_spec", fieldID, "x")
		if err == nil {
			t.Fatalf("JSON Pointer %q 未被拒绝", fieldID)
		}
		sidebarRequireErrIs(t, err, ErrSidebarJSONPointer)
	}

	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_adapter_spec", "spec_version", float64(2)), ErrSidebarFieldLength)
	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_adapter_spec", "auth.mode", "digest"), ErrSidebarFieldEnum)
	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_adapter_spec", "key", "Bad Key"), ErrSidebarFieldEnum)
}

// TestSidebarAdapterSpecCredentialSchema 允许声明凭据字段 schema，但具体凭据值
// 与凭据承载键不得进入 spec 提案。
func TestSidebarAdapterSpecCredentialSchema(t *testing.T) {
	decl := []any{
		map[string]any{"name": "api_token", "label": "API Token", "secret": true, "required_when": ""},
	}
	sidebarRequireNoErr(t, ValidateSidebarFieldValue("platform_adapter_spec", "auth.credential_fields", decl))

	badDecls := []struct {
		name  string
		value any
		want  error
	}{
		{"声明中夹带具体值", []any{
			map[string]any{"name": "api_token", "secret": true, "value": "sk-live-123"},
		}, ErrSidebarCredentialValue},
		{"secret 不是布尔声明", []any{
			map[string]any{"name": "api_token", "secret": "not-a-bool"},
		}, ErrSidebarFieldType},
		{"缺少 name", []any{
			map[string]any{"label": "API Token"},
		}, ErrSidebarFieldRequired},
	}
	for _, tc := range badDecls {
		t.Run(tc.name, func(t *testing.T) {
			sidebarRequireErrIs(t, ValidateSidebarFieldValue("platform_adapter_spec", "auth.credential_fields", tc.value), tc.want)
		})
	}

	tooMany := make([]any, 17)
	for i := range tooMany {
		tooMany[i] = map[string]any{"name": "f", "secret": true}
	}
	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_adapter_spec", "auth.credential_fields", tooMany), ErrSidebarFieldLength)

	templateHeader := map[string]any{"Authorization": "Bearer {{credential:api_token}}"}
	sidebarRequireNoErr(t, ValidateSidebarFieldValue("platform_adapter_spec", "capabilities.list_challenges.headers", templateHeader))

	literalHeader := map[string]any{"Authorization": "Bearer sk-live-123"}
	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_adapter_spec", "capabilities.list_challenges.headers", literalHeader), ErrSidebarCredentialValue)

	literalKey := map[string]any{"api_key": "{{credential:api_token}}"}
	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_adapter_spec", "capabilities.list_challenges.query", literalKey), ErrSidebarCredentialValue)

	// 连接表单模板允许结构化的 Authorization 键，凭据必须用占位符；字面值拒绝。
	sidebarRequireNoErr(t, ValidateSidebarFieldValue("agenthub_connection", "template",
		map[string]any{"headers": map[string]any{"Authorization": "Bearer {{credential}}"}}))
	sidebarRequireErrIs(t, ValidateSidebarFieldValue("agenthub_connection", "template",
		map[string]any{"headers": map[string]any{"Authorization": "Bearer sk-live-123"}}), ErrSidebarCredentialValue)

	// evidence 是文档原文摘录，示例里的 Authorization 文本不应被误判为具体凭据。
	sidebarRequireNoErr(t, ValidateSidebarFieldValue("platform_adapter_spec", "evidence",
		map[string]any{"list_challenges": "文档示例：Authorization: Bearer <token>，按此请求题库列表接口。"}))
}

// TestSidebarChallengeFilterSchema 校验找题过滤条件与已加载候选选择。
func TestSidebarChallengeFilterSchema(t *testing.T) {
	valid := map[string]any{
		"search":        "web 入门",
		"category":      "web",
		"difficulty":    "",
		"unsolvedOnly":  true,
		"candidateKeys": []any{"ch-1", "ch-2"},
	}
	for fieldID, value := range valid {
		sidebarRequireNoErr(t, ValidateSidebarFieldValue("platform_challenge_filter", fieldID, value))
	}

	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_challenge_filter", "difficulty", "insane"), ErrSidebarFieldEnum)
	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_challenge_filter", "unsolvedOnly", "yes"), ErrSidebarFieldType)
	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_challenge_filter", "candidateKeys", []any{"ok", float64(1)}), ErrSidebarFieldType)

	tooMany := make([]any, 51)
	for i := range tooMany {
		tooMany[i] = "ch"
	}
	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_challenge_filter", "candidateKeys", tooMany), ErrSidebarFieldLength)
	sidebarRequireErrIs(t,
		ValidateSidebarFieldValue("platform_challenge_filter", "search", strings.Repeat("x", 201)), ErrSidebarFieldLength)
}

// TestSidebarChallengeCandidateSnapshotSchema 校验找题候选必须来自页面已加载的候选快照；
// 快照缺失或畸形时 fail-closed，空快照只允许空选择。
func TestSidebarChallengeCandidateSnapshotSchema(t *testing.T) {
	ctx := map[string]any{
		"candidates": []any{
			map[string]any{"id": "ch-1", "title": "Web 入门", "category": "web", "difficulty": "easy"},
			map[string]any{"key": "ch-2", "title": "Pwn 入门"},
			"ch-3",
		},
		"candidateKeys": []any{"ch-4"},
		"coverage":      map[string]any{"loaded": 4, "scope": "current-page"},
	}
	snap := SidebarCandidateSnapshot(ctx)
	if !snap.provided || snap.malformed {
		t.Fatalf("合法候选集合应视为已提供且未畸形: %+v", snap)
	}
	for _, key := range []string{"ch-1", "ch-2", "ch-3", "ch-4"} {
		if !snap.members[key] {
			t.Fatalf("候选 %q 应被提取为快照成员", key)
		}
	}

	sidebarRequireNoErr(t, ValidateSidebarChallengeCandidateMembership([]any{"ch-1", "ch-3"}, snap.members))
	sidebarRequireErrIs(t,
		ValidateSidebarChallengeCandidateMembership([]any{"ch-1", "ghost"}, snap.members), ErrSidebarCandidateUnknown)
	sidebarRequireErrIs(t,
		ValidateSidebarChallengeCandidateMembership([]any{"ch-1", float64(2)}, snap.members), ErrSidebarFieldType)

	// 提案建议值必须属于快照成员。
	ok := sidebarProposalWithField("platform_challenge_filter", "candidateKeys", []any{"ch-1", "ch-2"})
	sidebarRequireNoErr(t, ValidateSidebarFormProposalWithCandidates(ok, snap))
	bad := sidebarProposalWithField("platform_challenge_filter", "candidateKeys", []any{"ghost"})
	sidebarRequireErrIs(t, ValidateSidebarFormProposalWithCandidates(bad, snap), ErrSidebarCandidateUnknown)

	// 快照缺失：含 candidateKeys 的提案一律拒绝（不再跳过校验）。
	missing := SidebarCandidateSnapshot(map[string]any{"category": "web"})
	if missing.provided || missing.malformed {
		t.Fatalf("上下文没有候选集合时 provided/malformed 都应为 false: %+v", missing)
	}
	sidebarRequireErrIs(t, ValidateSidebarFormProposalWithCandidates(ok, missing), ErrSidebarCandidateSnapshot)

	// 快照畸形（提供的键不是数组）：即使选择为空也必须拒绝。
	for _, malformedCtx := range []map[string]any{
		{"candidates": "not-an-array"},
		{"candidates": map[string]any{"id": "ch-1"}},
		{"candidates": nil},
		{"candidateKeys": "ch-1"},
		{"candidateKeys": nil},
		{"candidates": []any{"ch-1"}, "candidateKeys": "ch-1"},
	} {
		malformed := SidebarCandidateSnapshot(malformedCtx)
		if !malformed.provided || !malformed.malformed {
			t.Fatalf("畸形快照 %v 应标记 provided+malformed: %+v", malformedCtx, malformed)
		}
		sidebarRequireErrIs(t, ValidateSidebarFormProposalWithCandidates(ok, malformed), ErrSidebarCandidateSnapshot)
		emptySelection := sidebarProposalWithField("platform_challenge_filter", "candidateKeys", []any{})
		sidebarRequireErrIs(t, ValidateSidebarFormProposalWithCandidates(emptySelection, malformed), ErrSidebarCandidateSnapshot)
	}

	// 空快照：只允许空选择；任何非空选择都因不在快照内被拒绝。
	empty := SidebarCandidateSnapshot(map[string]any{"candidates": []any{}})
	if !empty.provided || empty.malformed || len(empty.members) != 0 {
		t.Fatalf("空候选数组应视为已提供且成员为空: %+v", empty)
	}
	sidebarRequireNoErr(t,
		ValidateSidebarFormProposalWithCandidates(sidebarProposalWithField("platform_challenge_filter", "candidateKeys", []any{}), empty))
	sidebarRequireErrIs(t, ValidateSidebarFormProposalWithCandidates(ok, empty), ErrSidebarCandidateUnknown)

	// 不含 candidateKeys 的提案不依赖候选快照。
	sidebarRequireNoErr(t,
		ValidateSidebarFormProposalWithCandidates(sidebarProposalWithField("platform_challenge_filter", "search", "web"), missing))
}

// TestSidebarSnapshotFieldSchemaRelaxesRequired 快照允许必填字段暂空（表单「现在是什么」），
// 但类型/枚举/JSON Pointer/禁止字段/未知字段校验保持不变；提案建议值仍走严格校验。
func TestSidebarSnapshotFieldSchemaRelaxesRequired(t *testing.T) {
	sidebarRequireNoErr(t, validateSidebarSnapshotFieldValue("platform_adapter_spec", "key", ""))
	sidebarRequireNoErr(t, validateSidebarSnapshotFieldValue("platform_adapter_spec", "label", ""))
	sidebarRequireErrIs(t, ValidateSidebarFieldValue("platform_adapter_spec", "key", ""), ErrSidebarFieldRequired)

	sidebarRequireErrIs(t,
		validateSidebarSnapshotFieldValue("platform_adapter_spec", "auth.token", "x"), ErrSidebarFieldForbidden)
	sidebarRequireErrIs(t,
		validateSidebarSnapshotFieldValue("platform_adapter_spec", "/auth/mode", "bearer"), ErrSidebarJSONPointer)
	sidebarRequireErrIs(t,
		validateSidebarSnapshotFieldValue("platform_adapter_spec", "auth.mode", "digest"), ErrSidebarFieldEnum)
	sidebarRequireErrIs(t,
		validateSidebarSnapshotFieldValue("challenge_draft", "name", 42), ErrSidebarFieldType)
}

// TestSidebarPlatformSpecFrontendFieldAlignmentSchema 锁定前端 platform-spec-adapter 导出的
// 稳定路径都已在后端注册，且连接表单字段集与前端弹窗一致（字段集合改动须两侧同步）。
func TestSidebarPlatformSpecFrontendFieldAlignmentSchema(t *testing.T) {
	registered := SidebarFormFieldIDs("platform_adapter_spec")
	regSet := make(map[string]bool, len(registered))
	for _, id := range registered {
		regSet[id] = true
	}
	frontend := []string{
		"key", "label", "provenance", "base_url",
		"auth.mode", "auth.header", "auth.prefix", "auth.credential_fields",
		"capabilities.attachments.mode",
		"evidence",
	}
	for _, capability := range []string{"list_collections", "list_challenges", "challenge_detail", "submit_flag"} {
		frontend = append(frontend,
			"capabilities."+capability+".method",
			"capabilities."+capability+".url",
			"capabilities."+capability+".extract",
		)
	}
	for _, fieldID := range frontend {
		if !regSet[fieldID] {
			t.Fatalf("前端导出字段 %q 未在后端注册", fieldID)
		}
		if SidebarFieldForbidden(fieldID) {
			t.Fatalf("前端导出字段 %q 命中硬禁止集合", fieldID)
		}
	}

	conn := SidebarFormFieldIDs("agenthub_connection")
	wantConn := []string{"adapterKind", "baseUrl", "label", "model", "template"}
	if !reflect.DeepEqual(conn, wantConn) {
		t.Fatalf("agenthub_connection 字段集不一致: got %v want %v", conn, wantConn)
	}
}

// TestSidebarEventEnvelopeSchema 校验事件信封序号、类型枚举与 payload。
func TestSidebarEventEnvelopeSchema(t *testing.T) {
	payload := json.RawMessage(`{"text":"hi"}`)
	for _, eventType := range sidebarEventTypes {
		sidebarRequireNoErr(t, ValidateSidebarEventEnvelope(SidebarEventEnvelope{
			EventID: "event-1", Seq: 1, RunID: "run-1", Type: eventType, Payload: payload,
		}))
	}

	cases := []struct {
		name string
		env  SidebarEventEnvelope
	}{
		{"空事件 ID", SidebarEventEnvelope{Seq: 1, RunID: "r", Type: SidebarEventText, Payload: payload}},
		{"序号从零开始", SidebarEventEnvelope{EventID: "e", Seq: 0, RunID: "r", Type: SidebarEventText, Payload: payload}},
		{"空 run", SidebarEventEnvelope{EventID: "e", Seq: 1, Type: SidebarEventText, Payload: payload}},
		{"未知类型", SidebarEventEnvelope{EventID: "e", Seq: 1, RunID: "r", Type: "thinking", Payload: payload}},
		{"payload 缺失", SidebarEventEnvelope{EventID: "e", Seq: 1, RunID: "r", Type: SidebarEventText}},
		{"payload 非 JSON", SidebarEventEnvelope{EventID: "e", Seq: 1, RunID: "r", Type: SidebarEventText, Payload: json.RawMessage(`{`)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sidebarRequireErrIs(t, ValidateSidebarEventEnvelope(tc.env), ErrSidebarEventInvalid)
		})
	}
}

// TestSidebarFormFieldSnapshotSchema 校验前端字段快照形状（不构成后端授权依据）。
func TestSidebarFormFieldSnapshotSchema(t *testing.T) {
	sidebarRequireNoErr(t, ValidateSidebarFormField(SidebarFormField{
		FieldID: "name", Label: "题名", Type: "string", Value: "x", Required: true,
	}))
	sidebarRequireErrIs(t, ValidateSidebarFormField(SidebarFormField{
		FieldID: "name", Label: "题名", Type: "text",
	}), ErrSidebarFieldType)
	sidebarRequireErrIs(t, ValidateSidebarFormField(SidebarFormField{
		FieldID: "name", Type: "string",
	}), ErrSidebarProposalInvalid)
}

// ---------- P2 HTTP / SSE 集成（真实 PG，假 provider） ----------

type sidebarFakeProvider struct {
	calls   int32
	reply   string
	err     error
	gate    chan struct{}
	started chan struct{}
}

func (p *sidebarFakeProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func (p *sidebarFakeProvider) Complete(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	atomic.AddInt32(&p.calls, 1)
	if p.started != nil {
		select {
		case p.started <- struct{}{}:
		default:
		}
	}
	if p.gate != nil {
		select {
		case <-p.gate:
		case <-ctx.Done():
			return llm.Message{}, "", llm.Usage{}, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	if p.err != nil {
		return llm.Message{}, "", llm.Usage{}, p.err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(p.reply)}}, "end_turn", llm.Usage{}, nil
}

func useSidebarFakeProvider(t *testing.T, prov llm.Provider) {
	t.Helper()
	old := sidebarProviderResolver
	sidebarProviderResolver = func(*Server, int64) (llm.Provider, string, bool) {
		return prov, "fake", true
	}
	t.Cleanup(func() { sidebarProviderResolver = old })
}

func sidebarDo(t *testing.T, s *Server, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var r *http.Request
	if body != nil {
		b, _ := json.Marshal(body)
		r = httptest.NewRequest(method, path, bytes.NewReader(b))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func sidebarDoRaw(t *testing.T, s *Server, token, method, path string) (int, []byte) {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, r)
	return rec.Code, rec.Body.Bytes()
}

func sidebarNewConversation(t *testing.T, s *Server, token string) string {
	t.Helper()
	code, out := sidebarDo(t, s, token, "POST", "/api/sidebar-assistant/conversations", map[string]any{"title": "会话"})
	if code != http.StatusCreated {
		t.Fatalf("create conversation = %d %v", code, out)
	}
	conv, _ := out["conversation"].(map[string]any)
	id, _ := conv["id"].(string)
	if id == "" {
		t.Fatalf("create conversation missing id: %v", out)
	}
	return id
}

func sidebarTargetBody(formKey string) map[string]any {
	return map[string]any{
		"pageKey": "ctf", "formKey": formKey, "instanceId": "inst-1",
		"label": "题目表单", "route": "/ctf",
	}
}

func sidebarDraftFields() []any {
	return []any{
		map[string]any{"fieldId": "name", "label": "题名", "type": "string", "value": "旧题名", "required": true},
		map[string]any{"fieldId": "description", "label": "题面", "type": "string", "value": "", "required": false},
	}
}

func sidebarSendMessage(t *testing.T, s *Server, token, convID, clientID, formKey string, fields []any, text string) (int, map[string]any) {
	t.Helper()
	body := map[string]any{
		"clientMessageId": clientID,
		"target":          sidebarTargetBody(formKey),
		"baseRevision":    "rev-1",
		"fields":          fields,
		"context":         map[string]any{"category": "web"},
		"text":            text,
		"imageIds":        []any{},
		"llm_profile_id":  0,
	}
	return sidebarDo(t, s, token, "POST", "/api/sidebar-assistant/conversations/"+convID+"/messages", body)
}

func sidebarWaitRun(t *testing.T, s *Server, token, runID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, out := sidebarDo(t, s, token, "GET", "/api/sidebar-assistant/runs/"+runID, nil)
		if code != http.StatusOK {
			t.Fatalf("GET run = %d %v", code, out)
		}
		run, _ := out["run"].(map[string]any)
		switch run["status"] {
		case "completed", "failed", "cancelled":
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s 未终结: %v", runID, out)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sidebarEventsSSE(t *testing.T, s *Server, token, runID string, after int64) []map[string]any {
	t.Helper()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	url := fmt.Sprintf("%s/api/sidebar-assistant/runs/%s/events?after=%d", srv.URL, runID, after)
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := srv.Client()
	client.Timeout = 10 * time.Second
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("SSE connect: %v", err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type = %q", ct)
	}
	out := []map[string]any{}
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var env map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &env); err != nil {
			t.Fatalf("SSE data 解析失败: %v (%q)", err, line)
		}
		out = append(out, env)
		if env["type"] == SidebarEventRunFinished {
			break
		}
	}
	return out
}

func sidebarEventTypeList(events []map[string]any) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		s, _ := e["type"].(string)
		out = append(out, s)
	}
	return out
}

func sidebarUploadImageHTTP(t *testing.T, s *Server, token, convID string, data []byte, filename string) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/api/sidebar-assistant/conversations/"+convID+"/images", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestSidebarHTTPProposalSSEAndReceipt(t *testing.T) {
	s, _ := newCTFTestServer(t)
	prov := &sidebarFakeProvider{reply: `{"assistant_text":"已整理题名","proposal":{"fields":[{"fieldId":"name","suggestedValue":"新题名","sourceIds":[],"basis":"inferred"}]}}`}
	useSidebarFakeProvider(t, prov)
	token := draftOwnerToken(t, s)

	convID := sidebarNewConversation(t, s, token)
	code, out := sidebarSendMessage(t, s, token, convID, "msg-1", "challenge_draft", sidebarDraftFields(), "帮我填题名")
	if code != http.StatusAccepted {
		t.Fatalf("send message = %d %v", code, out)
	}
	runID, _ := out["runId"].(string)
	if runID == "" {
		t.Fatalf("send message missing runId: %v", out)
	}

	got := sidebarWaitRun(t, s, token, runID)
	run, _ := got["run"].(map[string]any)
	if run["status"] != "completed" {
		t.Fatalf("run = %v", run)
	}
	proposals, _ := got["proposals"].([]any)
	if len(proposals) != 1 {
		t.Fatalf("proposals = %v", got["proposals"])
	}
	proposal, _ := proposals[0].(map[string]any)
	if proposal["status"] != "pending" {
		t.Fatalf("proposal status = %v", proposal["status"])
	}
	target, _ := proposal["target"].(map[string]any)
	if target["instanceId"] != "inst-1" {
		t.Fatalf("proposal.target 不是服务端冻结快照: %v", target)
	}
	fields, _ := proposal["fields"].([]any)
	if len(fields) != 1 {
		t.Fatalf("proposal fields = %v", fields)
	}
	field, _ := fields[0].(map[string]any)
	if field["fieldId"] != "name" || field["originalValue"] != "旧题名" || field["suggestedValue"] != "新题名" {
		t.Fatalf("proposal field = %v", field)
	}

	events := sidebarEventsSSE(t, s, token, runID, 0)
	types := sidebarEventTypeList(events)
	want := []string{SidebarEventRunStarted, SidebarEventText, SidebarEventProposal, SidebarEventRunFinished}
	if !reflect.DeepEqual(types, want) {
		t.Fatalf("event types = %v, want %v", types, want)
	}
	for i := 1; i < len(events); i++ {
		prev, _ := events[i-1]["seq"].(float64)
		cur, _ := events[i]["seq"].(float64)
		if cur <= prev {
			t.Fatalf("seq 非单调: %v", events)
		}
	}
	replay := sidebarEventsSSE(t, s, token, runID, 2)
	if got := sidebarEventTypeList(replay); !reflect.DeepEqual(got, []string{SidebarEventProposal, SidebarEventRunFinished}) {
		t.Fatalf("after=2 replay = %v", got)
	}

	proposalID, _ := proposal["id"].(string)
	code, out = sidebarDo(t, s, token, "PATCH", "/api/sidebar-assistant/proposals/"+proposalID, map[string]any{"status": "applied"})
	if code != http.StatusOK {
		t.Fatalf("apply receipt = %d %v", code, out)
	}
	if p, _ := out["proposal"].(map[string]any); p["status"] != "applied" {
		t.Fatalf("apply receipt body = %v", out)
	}
	code, _ = sidebarDo(t, s, token, "PATCH", "/api/sidebar-assistant/proposals/"+proposalID, map[string]any{"status": "discarded"})
	if code != http.StatusConflict {
		t.Fatalf("applied→discarded = %d, want 409", code)
	}
}

// TestSidebarHTTPProposalApplyRequiresCompletedRun 覆盖 SFA-P2-03 的 HTTP 映射：
// 关联 run 非 completed 时 PATCH applied 返回 409，且提案保持 pending。
func TestSidebarHTTPProposalApplyRequiresCompletedRun(t *testing.T) {
	const ownerID = int64(1) // draftOwnerToken 固定签给用户 1
	target := json.RawMessage(`{"pageKey":"ctf","formKey":"challenge_draft","instanceId":"inst-1","label":"表单","route":"/ctf"}`)
	fields := json.RawMessage(`[{"fieldId":"name","suggestedValue":"新题名","sourceIds":[],"basis":"inferred"}]`)

	cases := []struct {
		name   string
		finish func(t *testing.T, s *Server, runID string)
	}{
		{"failed", func(t *testing.T, s *Server, runID string) {
			if st, err := s.m.pg.FinishSidebarRun(runID, db.SidebarRunFailed, "boom", nil); err != nil || st != db.SidebarRunFailed {
				t.Fatalf("finish failed = %s err=%v", st, err)
			}
		}},
		{"cancelled", func(t *testing.T, s *Server, runID string) {
			if _, _, err := s.m.pg.RequestSidebarCancel(runID, ownerID); err != nil {
				t.Fatal(err)
			}
			if st, err := s.m.pg.FinishSidebarRun(runID, db.SidebarRunCancelled, "", nil); err != nil || st != db.SidebarRunCancelled {
				t.Fatalf("finish cancelled = %s err=%v", st, err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			token := draftOwnerToken(t, s)
			convID := sidebarNewConversation(t, s, token)
			_, run, created, err := s.m.pg.CreateSidebarTurn(ownerID, convID, db.SidebarTurnRequest{
				ClientMessageID: "m-1", Target: target, BaseRevision: "rev-1",
				Fields: json.RawMessage(`[]`), Context: json.RawMessage(`{}`), Text: "填",
			})
			if err != nil || !created {
				t.Fatalf("turn created=%v err=%v", created, err)
			}
			if _, ok, err := s.m.pg.ClaimSidebarRun(run.ID); err != nil || !ok {
				t.Fatalf("claim ok=%v err=%v", ok, err)
			}
			proposal, err := s.m.pg.CreateSidebarProposal(ownerID, convID, run.ID, target, "rev-1", fields)
			if err != nil {
				t.Fatalf("create proposal: %v", err)
			}
			tc.finish(t, s, run.ID)

			code, out := sidebarDo(t, s, token, "PATCH", "/api/sidebar-assistant/proposals/"+proposal.ID, map[string]any{"status": "applied"})
			if code != http.StatusConflict {
				t.Fatalf("apply on %s run = %d %v, want 409", tc.name, code, out)
			}
			cur, err := s.m.pg.SidebarProposalForOwner(proposal.ID, ownerID)
			if err != nil || cur.Status != "pending" {
				t.Fatalf("被拒后提案 = %+v err=%v, want pending", cur, err)
			}
		})
	}
}

func TestSidebarHTTPOwnerIsolation(t *testing.T) {
	s, _ := newCTFTestServer(t)
	prov := &sidebarFakeProvider{reply: `{"assistant_text":"ok","proposal":{"fields":[{"fieldId":"name","suggestedValue":"新题名","sourceIds":[],"basis":"inferred"}]}}`}
	useSidebarFakeProvider(t, prov)
	tokenA := draftOwnerToken(t, s)
	tokenB := newDraftOtherUserToken(t, s)

	convID := sidebarNewConversation(t, s, tokenA)
	code, out := sidebarSendMessage(t, s, tokenA, convID, "msg-1", "challenge_draft", sidebarDraftFields(), "填")
	if code != http.StatusAccepted {
		t.Fatalf("send = %d %v", code, out)
	}
	runID, _ := out["runId"].(string)
	got := sidebarWaitRun(t, s, tokenA, runID)
	proposals, _ := got["proposals"].([]any)
	if len(proposals) != 1 {
		t.Fatalf("proposals = %v", got["proposals"])
	}
	proposalID, _ := proposals[0].(map[string]any)["id"].(string)

	code, list := sidebarDo(t, s, tokenB, "GET", "/api/sidebar-assistant/conversations", nil)
	if code != http.StatusOK {
		t.Fatalf("B list = %d %v", code, list)
	}
	if items, _ := list["items"].([]any); len(items) != 0 {
		t.Fatalf("B 不应看到 A 的会话: %v", items)
	}

	checks := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/sidebar-assistant/conversations/" + convID, nil},
		{"GET", "/api/sidebar-assistant/conversations/" + convID + "/messages", nil},
		{"POST", "/api/sidebar-assistant/conversations/" + convID + "/messages", map[string]any{
			"clientMessageId": "b-1", "target": sidebarTargetBody("challenge_draft"),
			"baseRevision": "rev-1", "fields": sidebarDraftFields(), "text": "x",
		}},
		{"DELETE", "/api/sidebar-assistant/conversations/" + convID, nil},
		{"GET", "/api/sidebar-assistant/runs/" + runID, nil},
		{"GET", "/api/sidebar-assistant/runs/" + runID + "/events", nil},
		{"POST", "/api/sidebar-assistant/runs/" + runID + "/cancel", nil},
		{"PATCH", "/api/sidebar-assistant/proposals/" + proposalID, map[string]any{"status": "applied"}},
		{"GET", "/api/sidebar-assistant/conversations/" + convID + "/images/nope", nil},
		{"DELETE", "/api/sidebar-assistant/conversations/" + convID + "/images/nope", nil},
	}
	for _, c := range checks {
		code, _ := sidebarDo(t, s, tokenB, c.method, c.path, c.body)
		if code != http.StatusNotFound {
			t.Fatalf("B %s %s = %d, want 404", c.method, c.path, code)
		}
	}
	if code, _ := sidebarUploadImageHTTP(t, s, tokenB, convID, encodeTestPNG(t, 2, 2), "x.png"); code != http.StatusNotFound {
		t.Fatalf("B upload image = %d, want 404", code)
	}
	if code, _ := sidebarDo(t, s, tokenA, "GET", "/api/sidebar-assistant/conversations/"+convID, nil); code != http.StatusOK {
		t.Fatalf("A conversation 不应被 B 影响: %d", code)
	}
}

func TestSidebarHTTPIdempotencyAndConflict(t *testing.T) {
	s, _ := newCTFTestServer(t)
	prov := &sidebarFakeProvider{
		reply:   `{"assistant_text":"ok","proposal":{"fields":[]}}`,
		gate:    make(chan struct{}),
		started: make(chan struct{}, 2),
	}
	useSidebarFakeProvider(t, prov)
	token := draftOwnerToken(t, s)
	convID := sidebarNewConversation(t, s, token)

	code, out := sidebarSendMessage(t, s, token, convID, "msg-1", "challenge_draft", sidebarDraftFields(), "第一轮")
	if code != http.StatusAccepted {
		t.Fatalf("send = %d %v", code, out)
	}
	run1, _ := out["runId"].(string)
	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider 未被调用")
	}

	code, out = sidebarSendMessage(t, s, token, convID, "msg-1", "challenge_draft", sidebarDraftFields(), "第一轮")
	if code != http.StatusOK || out["replayed"] != true || out["runId"] != run1 {
		t.Fatalf("幂等重放 = %d %v", code, out)
	}
	if got := atomic.LoadInt32(&prov.calls); got != 1 {
		t.Fatalf("幂等重放不应再次调用 provider: calls=%d", got)
	}

	code, _ = sidebarSendMessage(t, s, token, convID, "msg-2", "challenge_draft", sidebarDraftFields(), "第二轮")
	if code != http.StatusConflict {
		t.Fatalf("并发第二轮 = %d, want 409", code)
	}

	close(prov.gate)
	sidebarWaitRun(t, s, token, run1)

	code, out = sidebarSendMessage(t, s, token, convID, "msg-2", "challenge_draft", sidebarDraftFields(), "第二轮")
	if code != http.StatusAccepted {
		t.Fatalf("终态后新消息 = %d %v", code, out)
	}
	if out["runId"] == run1 {
		t.Fatal("终态后应创建新 run")
	}
}

func TestSidebarHTTPModelFailureKeepsUserMessage(t *testing.T) {
	s, _ := newCTFTestServer(t)
	useSidebarFakeProvider(t, &sidebarFakeProvider{err: errors.New("upstream 502")})
	token := draftOwnerToken(t, s)
	convID := sidebarNewConversation(t, s, token)

	code, out := sidebarSendMessage(t, s, token, convID, "msg-1", "challenge_draft", sidebarDraftFields(), "模型失败也要保留")
	if code != http.StatusAccepted {
		t.Fatalf("send = %d %v", code, out)
	}
	runID, _ := out["runId"].(string)
	got := sidebarWaitRun(t, s, token, runID)
	run, _ := got["run"].(map[string]any)
	if run["status"] != "failed" || run["error"] == "" {
		t.Fatalf("run = %v", run)
	}
	if proposals, _ := got["proposals"].([]any); len(proposals) != 0 {
		t.Fatalf("失败 run 不应有提案: %v", proposals)
	}

	code, list := sidebarDo(t, s, token, "GET", "/api/sidebar-assistant/conversations/"+convID+"/messages", nil)
	if code != http.StatusOK {
		t.Fatalf("messages = %d %v", code, list)
	}
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %v", items)
	}
	msg, _ := items[0].(map[string]any)
	if msg["role"] != "user" || msg["content"] != "模型失败也要保留" {
		t.Fatalf("user message = %v", msg)
	}

	events := sidebarEventsSSE(t, s, token, runID, 0)
	types := sidebarEventTypeList(events)
	want := []string{SidebarEventRunStarted, SidebarEventError, SidebarEventRunFinished}
	if !reflect.DeepEqual(types, want) {
		t.Fatalf("event types = %v, want %v", types, want)
	}
	var errPayload map[string]any
	for _, e := range events {
		if e["type"] == SidebarEventError {
			errPayload, _ = e["payload"].(map[string]any)
		}
	}
	if errPayload == nil || errPayload["message"] == "" || errPayload["error"] == "" {
		t.Fatalf("error 事件必须同时带 message 与 error: %v", errPayload)
	}
	if errPayload["message"] != errPayload["error"] {
		t.Fatalf("error 事件两字段应一致: %v", errPayload)
	}
}

func TestSidebarHTTPInvalidProposalsRejected(t *testing.T) {
	cases := []struct {
		name    string
		formKey string
		fields  []any
		reply   string
	}{
		{
			name: "未知字段", formKey: "challenge_draft", fields: sidebarDraftFields(),
			reply: `{"assistant_text":"x","proposal":{"fields":[{"fieldId":"flag","suggestedValue":"flag{x}","sourceIds":[],"basis":"inferred"}]}}`,
		},
		{
			name: "禁止字段", formKey: "challenge_draft", fields: sidebarDraftFields(),
			reply: `{"assistant_text":"x","proposal":{"fields":[{"fieldId":"token","suggestedValue":"abc","sourceIds":[],"basis":"inferred"}]}}`,
		},
		{
			name: "虚构来源", formKey: "challenge_draft", fields: sidebarDraftFields(),
			reply: `{"assistant_text":"x","proposal":{"fields":[{"fieldId":"name","suggestedValue":"新题名","sourceIds":["src-fake"],"basis":"extracted"}]}}`,
		},
		{
			name: "具体凭据值", formKey: "platform_adapter_spec",
			fields: []any{
				map[string]any{"fieldId": "key", "label": "key", "type": "string", "value": "my-platform", "required": true},
				map[string]any{"fieldId": "auth.credential_fields", "label": "凭据声明", "type": "array", "value": []any{}, "required": false},
			},
			reply: `{"assistant_text":"x","proposal":{"fields":[{"fieldId":"auth.credential_fields","suggestedValue":[{"name":"api_token","secret":true,"value":"sk-live-abcdef"}],"sourceIds":[],"basis":"inferred"}]}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			useSidebarFakeProvider(t, &sidebarFakeProvider{reply: tc.reply})
			token := draftOwnerToken(t, s)
			convID := sidebarNewConversation(t, s, token)
			code, out := sidebarSendMessage(t, s, token, convID, "msg-1", tc.formKey, tc.fields, "整理")
			if code != http.StatusAccepted {
				t.Fatalf("send = %d %v", code, out)
			}
			runID, _ := out["runId"].(string)
			got := sidebarWaitRun(t, s, token, runID)
			if run, _ := got["run"].(map[string]any); run["status"] != "failed" {
				t.Fatalf("非法提案应使 run failed: %v", run)
			}
			if proposals, _ := got["proposals"].([]any); len(proposals) != 0 {
				t.Fatalf("非法提案不应落库: %v", proposals)
			}
			events := sidebarEventsSSE(t, s, token, runID, 0)
			if types := sidebarEventTypeList(events); !reflect.DeepEqual(types, []string{SidebarEventRunStarted, SidebarEventText, SidebarEventError, SidebarEventRunFinished}) {
				t.Fatalf("event types = %v", types)
			}
		})
	}
}

// TestSidebarHTTPChallengeCandidateSnapshotFailClosed 覆盖 SFA-P4-04 的发布链路：
// 含 candidateKeys 的提案在候选快照缺失/畸形/空快照下都必须被拒绝，且不落库。
func TestSidebarHTTPChallengeCandidateSnapshotFailClosed(t *testing.T) {
	fields := []any{
		map[string]any{"fieldId": "candidateKeys", "label": "候选", "type": "array", "value": []any{}, "required": false},
	}
	cases := []struct {
		name    string
		context map[string]any
	}{
		{"缺失快照", map[string]any{"category": "web"}},
		{"畸形快照非数组", map[string]any{"candidates": "not-an-array"}},
		{"畸形候选键非数组", map[string]any{"candidateKeys": map[string]any{"id": "ch-1"}}},
		{"空快照非空选择", map[string]any{"candidates": []any{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			useSidebarFakeProvider(t, &sidebarFakeProvider{
				reply: `{"assistant_text":"x","proposal":{"fields":[{"fieldId":"candidateKeys","suggestedValue":["ch-1"],"sourceIds":[],"basis":"inferred"}]}}`,
			})
			token := draftOwnerToken(t, s)
			convID := sidebarNewConversation(t, s, token)
			code, out := sidebarDo(t, s, token, "POST", "/api/sidebar-assistant/conversations/"+convID+"/messages", map[string]any{
				"clientMessageId": "msg-1",
				"target":          sidebarTargetBody("platform_challenge_filter"),
				"baseRevision":    "rev-1",
				"fields":          fields,
				"context":         tc.context,
				"text":            "筛题",
				"imageIds":        []any{},
				"llm_profile_id":  0,
			})
			if code != http.StatusAccepted {
				t.Fatalf("send = %d %v", code, out)
			}
			runID, _ := out["runId"].(string)
			got := sidebarWaitRun(t, s, token, runID)
			if run, _ := got["run"].(map[string]any); run["status"] != "failed" {
				t.Fatalf("快照不可用时提案应使 run failed: %v", run)
			}
			if proposals, _ := got["proposals"].([]any); len(proposals) != 0 {
				t.Fatalf("快照不可用时提案不应落库: %v", proposals)
			}
			events := sidebarEventsSSE(t, s, token, runID, 0)
			want := []string{SidebarEventRunStarted, SidebarEventText, SidebarEventError, SidebarEventRunFinished}
			if types := sidebarEventTypeList(events); !reflect.DeepEqual(types, want) {
				t.Fatalf("event types = %v, want %v", types, want)
			}
		})
	}
}

// TestSidebarHTTPChallengeCandidateSnapshotEmptySelection 空快照下空选择仍允许发布，
// 防止 fail-closed 过度收敛成「空快照一律拒绝」。
func TestSidebarHTTPChallengeCandidateSnapshotEmptySelection(t *testing.T) {
	s, _ := newCTFTestServer(t)
	useSidebarFakeProvider(t, &sidebarFakeProvider{
		reply: `{"assistant_text":"x","proposal":{"fields":[{"fieldId":"candidateKeys","suggestedValue":[],"sourceIds":[],"basis":"inferred"}]}}`,
	})
	token := draftOwnerToken(t, s)
	convID := sidebarNewConversation(t, s, token)
	code, out := sidebarDo(t, s, token, "POST", "/api/sidebar-assistant/conversations/"+convID+"/messages", map[string]any{
		"clientMessageId": "msg-1",
		"target":          sidebarTargetBody("platform_challenge_filter"),
		"baseRevision":    "rev-1",
		"fields": []any{
			map[string]any{"fieldId": "candidateKeys", "label": "候选", "type": "array", "value": []any{}, "required": false},
		},
		"context":        map[string]any{"candidates": []any{}},
		"text":           "清空选择",
		"imageIds":       []any{},
		"llm_profile_id": 0,
	})
	if code != http.StatusAccepted {
		t.Fatalf("send = %d %v", code, out)
	}
	runID, _ := out["runId"].(string)
	got := sidebarWaitRun(t, s, token, runID)
	if run, _ := got["run"].(map[string]any); run["status"] != "completed" {
		t.Fatalf("空快照 + 空选择应完成: %v", run)
	}
	if proposals, _ := got["proposals"].([]any); len(proposals) != 1 {
		t.Fatalf("空快照 + 空选择应发布 1 条提案: %v", proposals)
	}
}

func TestSidebarHTTPCancelNoProposal(t *testing.T) {
	s, _ := newCTFTestServer(t)
	prov := &sidebarFakeProvider{
		reply:   `{"assistant_text":"ok","proposal":{"fields":[{"fieldId":"name","suggestedValue":"新题名","sourceIds":[],"basis":"inferred"}]}}`,
		gate:    make(chan struct{}),
		started: make(chan struct{}, 1),
	}
	useSidebarFakeProvider(t, prov)
	t.Cleanup(func() { close(prov.gate) })
	token := draftOwnerToken(t, s)
	convID := sidebarNewConversation(t, s, token)

	code, out := sidebarSendMessage(t, s, token, convID, "msg-1", "challenge_draft", sidebarDraftFields(), "取消")
	if code != http.StatusAccepted {
		t.Fatalf("send = %d %v", code, out)
	}
	runID, _ := out["runId"].(string)
	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider 未被调用")
	}
	code, out = sidebarDo(t, s, token, "POST", "/api/sidebar-assistant/runs/"+runID+"/cancel", nil)
	if code != http.StatusOK {
		t.Fatalf("cancel = %d %v", code, out)
	}
	got := sidebarWaitRun(t, s, token, runID)
	if run, _ := got["run"].(map[string]any); run["status"] != "cancelled" {
		t.Fatalf("取消后 run = %v", run)
	}
	if proposals, _ := got["proposals"].([]any); len(proposals) != 0 {
		t.Fatalf("取消不应发布提案: %v", proposals)
	}
	events := sidebarEventsSSE(t, s, token, runID, 0)
	for _, typ := range sidebarEventTypeList(events) {
		if typ == SidebarEventProposal {
			t.Fatalf("取消路径出现 proposal 事件: %v", sidebarEventTypeList(events))
		}
	}
	if types := sidebarEventTypeList(events); !reflect.DeepEqual(types, []string{SidebarEventRunStarted, SidebarEventRunFinished}) {
		t.Fatalf("event types = %v", types)
	}
}

func TestSidebarHTTPImageOwnershipAndTypes(t *testing.T) {
	s, _ := newCTFTestServer(t)
	token := draftOwnerToken(t, s)
	tokenB := newDraftOtherUserToken(t, s)
	convA := sidebarNewConversation(t, s, token)
	convA2 := sidebarNewConversation(t, s, token)

	png := encodeTestPNG(t, 4, 4)
	code, out := sidebarUploadImageHTTP(t, s, token, convA, png, "a.png")
	if code != http.StatusOK {
		t.Fatalf("upload = %d %v", code, out)
	}
	image, _ := out["image"].(map[string]any)
	imageID, _ := image["id"].(string)
	if imageID == "" {
		t.Fatalf("upload missing id: %v", out)
	}

	code, body := sidebarDoRaw(t, s, token, "GET", "/api/sidebar-assistant/conversations/"+convA+"/images/"+imageID)
	if code != http.StatusOK || !bytes.Equal(body, png) {
		t.Fatalf("get image = %d len=%d", code, len(body))
	}
	if code, _ := sidebarDoRaw(t, s, token, "GET", "/api/sidebar-assistant/conversations/"+convA2+"/images/"+imageID); code != http.StatusNotFound {
		t.Fatalf("跨会话读图 = %d, want 404", code)
	}
	if code, _ := sidebarDoRaw(t, s, tokenB, "GET", "/api/sidebar-assistant/conversations/"+convA+"/images/"+imageID); code != http.StatusNotFound {
		t.Fatalf("跨 owner 读图 = %d, want 404", code)
	}
	if code, _ := sidebarDoRaw(t, s, tokenB, "DELETE", "/api/sidebar-assistant/conversations/"+convA+"/images/"+imageID); code != http.StatusNotFound {
		t.Fatalf("跨 owner 删图 = %d, want 404", code)
	}
	if code, _ := sidebarUploadImageHTTP(t, s, token, convA, []byte("not an image"), "x.txt"); code != http.StatusUnsupportedMediaType {
		t.Fatalf("非法类型 = %d, want 415", code)
	}
	if code, _ := sidebarDoRaw(t, s, token, "DELETE", "/api/sidebar-assistant/conversations/"+convA+"/images/"+imageID); code != http.StatusOK {
		t.Fatalf("delete image = %d", code)
	}
	if code, _ := sidebarDoRaw(t, s, token, "GET", "/api/sidebar-assistant/conversations/"+convA+"/images/"+imageID); code != http.StatusNotFound {
		t.Fatalf("删除后读图 = %d, want 404", code)
	}
}

// ---------- P3 受限工具接线 ----------

type sidebarScriptedProvider struct {
	calls int32
	next  func(ctx context.Context, call int, req llm.CompletionRequest) (llm.Message, error)
}

func (p *sidebarScriptedProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func (p *sidebarScriptedProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	call := int(atomic.AddInt32(&p.calls, 1))
	msg, err := p.next(ctx, call, req)
	if err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	return msg, "end_turn", llm.Usage{}, nil
}

type sidebarServerTestSearch struct {
	hits    []agent.SidebarSearchHit
	block   bool
	started chan struct{}
}

func (s *sidebarServerTestSearch) Search(ctx context.Context, _ string, limit int) ([]agent.SidebarSearchHit, error) {
	if s.started != nil {
		select {
		case s.started <- struct{}{}:
		default:
		}
	}
	if s.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	out := s.hits
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func sidebarUseTestToolbox(t *testing.T, tb *agent.SidebarToolbox) {
	t.Helper()
	old := sidebarToolboxResolver
	sidebarToolboxResolver = func(*Server) *agent.SidebarToolbox { return tb }
	t.Cleanup(func() { sidebarToolboxResolver = old })
}

// sidebarLastToolSourceID 从服务端回灌的 tool_result 文本里取出登记来源 ID。
func sidebarLastToolSourceID(req llm.CompletionRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		for _, b := range req.Messages[i].Content {
			if b.Type != llm.BlockToolResult {
				continue
			}
			for _, c := range b.Content {
				idx := strings.LastIndex(c.Text, "sourceIds: ")
				if idx < 0 {
					continue
				}
				line := strings.SplitN(c.Text[idx+len("sourceIds: "):], "\n", 2)[0]
				if id := strings.TrimSpace(strings.SplitN(line, ",", 2)[0]); id != "" {
					return id
				}
			}
		}
	}
	return ""
}

func TestSidebarHTTPToolEventsAndSources(t *testing.T) {
	s, _ := newCTFTestServer(t)
	sidebarUseTestToolbox(t, &agent.SidebarToolbox{
		Budget: agent.DefaultSidebarToolBudget(),
		Search: &sidebarServerTestSearch{hits: []agent.SidebarSearchHit{{
			Title: "例子", URL: "https://example.com/a?secret=1", Description: "公开摘要",
		}}},
	})
	prov := &sidebarScriptedProvider{next: func(_ context.Context, call int, req llm.CompletionRequest) (llm.Message, error) {
		if call == 1 {
			return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{
				Type: llm.BlockToolUse, ID: "u1", Name: "search_web", Input: json.RawMessage(`{"query":"公开检索词"}`),
			}}}, nil
		}
		id := sidebarLastToolSourceID(req)
		if id == "" {
			return llm.Message{}, fmt.Errorf("tool_result 未携带 sourceIds")
		}
		reply := fmt.Sprintf(`{"assistant_text":"整理完成","proposal":{"fields":[{"fieldId":"name","suggestedValue":"新题名","sourceIds":[%q],"basis":"extracted"}]}}`, id)
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(reply)}}, nil
	}}
	useSidebarFakeProvider(t, prov)
	token := draftOwnerToken(t, s)
	convID := sidebarNewConversation(t, s, token)

	code, out := sidebarSendMessage(t, s, token, convID, "msg-p3", "challenge_draft", sidebarDraftFields(), "查一下公开资料")
	if code != http.StatusAccepted {
		t.Fatalf("send message = %d %v", code, out)
	}
	runID, _ := out["runId"].(string)
	got := sidebarWaitRun(t, s, token, runID)
	run, _ := got["run"].(map[string]any)
	if run["status"] != "completed" {
		t.Fatalf("run = %v", run)
	}
	proposals, _ := got["proposals"].([]any)
	if len(proposals) != 1 {
		t.Fatalf("proposals = %v", got["proposals"])
	}
	proposal, _ := proposals[0].(map[string]any)
	fields, _ := proposal["fields"].([]any)
	if len(fields) != 1 {
		t.Fatalf("proposal fields = %v", proposal["fields"])
	}
	field, _ := fields[0].(map[string]any)
	sourceIDs, _ := field["sourceIds"].([]any)
	if len(sourceIDs) != 1 || sourceIDs[0] == "" {
		t.Fatalf("proposal sourceIds = %v", field["sourceIds"])
	}

	events := sidebarEventsSSE(t, s, token, runID, 0)
	types := sidebarEventTypeList(events)
	for _, want := range []string{SidebarEventToolStarted, SidebarEventToolFinished, SidebarEventProposal} {
		found := false
		for _, gotType := range types {
			if gotType == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("事件缺少 %s: %v", want, types)
		}
	}

	// proposal 事件必须携带被引用来源的真实详情，前端无需二次请求。
	var proposalPayload map[string]any
	for _, e := range events {
		if e["type"] == SidebarEventProposal {
			proposalPayload, _ = e["payload"].(map[string]any)
		}
	}
	if proposalPayload == nil {
		t.Fatalf("缺少 proposal 事件: %v", types)
	}
	proposalSources, _ := proposalPayload["sources"].([]any)
	if len(proposalSources) != 1 {
		t.Fatalf("proposal sources = %v", proposalPayload["sources"])
	}
	src, _ := proposalSources[0].(map[string]any)
	if src["id"] != sourceIDs[0] || src["kind"] != "web" || src["title"] != "例子" {
		t.Fatalf("proposal source 详情错误: %v", src)
	}
	if src["url"] == "" || strings.Contains(fmt.Sprint(src["url"]), "secret=1") {
		t.Fatalf("proposal source url 未脱敏: %v", src["url"])
	}
	if src["excerpt"] != "公开摘要" {
		t.Fatalf("proposal source excerpt = %v", src["excerpt"])
	}

	sources, err := s.m.pg.ListSidebarSources(convID, 1)
	if err != nil {
		t.Fatalf("ListSidebarSources: %v", err)
	}
	if len(sources) != 1 || sources[0].Kind != "web" {
		t.Fatalf("来源未登记: %+v", sources)
	}
	if strings.Contains(sources[0].URL, "secret=1") {
		t.Fatalf("来源 URL 未脱敏: %s", sources[0].URL)
	}
}

func TestSidebarHTTPCancelAbortsRunningTool(t *testing.T) {
	s, _ := newCTFTestServer(t)
	started := make(chan struct{}, 1)
	sidebarUseTestToolbox(t, &agent.SidebarToolbox{
		Budget: agent.DefaultSidebarToolBudget(),
		Search: &sidebarServerTestSearch{block: true, started: started},
	})
	prov := &sidebarScriptedProvider{next: func(context.Context, int, llm.CompletionRequest) (llm.Message, error) {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{
			Type: llm.BlockToolUse, ID: "u1", Name: "search_web", Input: json.RawMessage(`{"query":"q"}`),
		}}}, nil
	}}
	useSidebarFakeProvider(t, prov)
	token := draftOwnerToken(t, s)
	convID := sidebarNewConversation(t, s, token)

	code, out := sidebarSendMessage(t, s, token, convID, "msg-cancel", "challenge_draft", sidebarDraftFields(), "查资料")
	if code != http.StatusAccepted {
		t.Fatalf("send message = %d %v", code, out)
	}
	runID, _ := out["runId"].(string)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("工具未开始执行")
	}
	cancelCode, cancelOut := sidebarDo(t, s, token, "POST", "/api/sidebar-assistant/runs/"+runID+"/cancel", nil)
	if cancelCode != http.StatusOK {
		t.Fatalf("cancel = %d %v", cancelCode, cancelOut)
	}
	got := sidebarWaitRun(t, s, token, runID)
	run, _ := got["run"].(map[string]any)
	if run["status"] != db.SidebarRunCancelled {
		t.Fatalf("run = %v", run)
	}
	if proposals, _ := got["proposals"].([]any); len(proposals) != 0 {
		t.Fatalf("取消后不应有可应用提案: %v", proposals)
	}
}

// ---------- 启动恢复与沙箱错误映射 ----------

// TestSidebarStartupRecoveryInvokesOrphanCleanup 锁定启动钩子确实调用孤儿容器回收。
func TestSidebarStartupRecoveryInvokesOrphanCleanup(t *testing.T) {
	old := sidebarStartupCleanup
	t.Cleanup(func() { sidebarStartupCleanup = old })
	calls := 0
	sidebarStartupCleanup = func(context.Context) (int, error) {
		calls++
		return 2, nil
	}
	s := &Server{}
	s.recoverSidebarAssistantState()
	if calls != 1 {
		t.Fatalf("启动恢复必须调用一次孤儿容器回收，got %d", calls)
	}
}

// TestSidebarPythonErrorMapping 锁定 executor → agent 的致命/blocked 语义映射。
func TestSidebarPythonErrorMapping(t *testing.T) {
	if err := mapSidebarPythonError(nil); err != nil {
		t.Fatalf("nil 应保持 nil: %v", err)
	}
	cleanup := fmt.Errorf("%w: rm failed", executor.ErrSidebarPythonCleanupFailed)
	if err := mapSidebarPythonError(cleanup); !errors.Is(err, agent.ErrSidebarPythonCleanupFailed) {
		t.Fatalf("清理失败应映射为 agent 致命哨兵: %v", err)
	}
	missing := fmt.Errorf("%w: no such image", executor.ErrSidebarPythonImageMissing)
	if err := mapSidebarPythonError(missing); !errors.Is(err, agent.ErrSidebarPythonImageMissing) {
		t.Fatalf("镜像缺失应映射为 agent blocked 哨兵: %v", err)
	}
	plain := errors.New("plain")
	if got := mapSidebarPythonError(plain); !errors.Is(got, plain) {
		t.Fatalf("普通错误应原样返回: %v", got)
	}
}
