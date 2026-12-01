package server

// 侧边栏填表副驾 P1 合同层：DTO、服务端权威表单注册表与纯校验函数。
// 本文件不注册路由、不读写数据库、不触发任何业务动作。
//
// 安全边界：
//   - 表单字段只认注册表白名单，未知字段一律拒绝；
//   - token / api_key / password / cookie / secret / private_key /
//     credential_ref / command / workdir / bypass_perms / role / is_admin
//     在提案（导出）与审核补丁（回填）两条路径上都显式拒绝；
//   - platform_adapter_spec 只接受声明的稳定字段路径，拒绝任意 JSON Pointer；
//     允许声明「所需凭据字段」的 schema，但具体凭据值不得进入 spec 提案。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/agent"
	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/executor"
)

// ---------- 合同 DTO ----------

type SidebarFormTarget struct {
	PageKey    string `json:"pageKey"`
	FormKey    string `json:"formKey"`
	InstanceID string `json:"instanceId"`
	RecordID   string `json:"recordId,omitempty"`
	Label      string `json:"label"`
	Route      string `json:"route"`
}

type SidebarFormField struct {
	FieldID  string `json:"fieldId"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Value    any    `json:"value"`
	Required bool   `json:"required"`
	Options  []any  `json:"options,omitempty"`
}

type SidebarProposedField struct {
	FieldID        string   `json:"fieldId"`
	OriginalValue  any      `json:"originalValue"`
	SuggestedValue any      `json:"suggestedValue"`
	SourceIDs      []string `json:"sourceIds"`
	Basis          string   `json:"basis"`
}

type SidebarFormProposal struct {
	ID           string                 `json:"id"`
	RunID        string                 `json:"runId"`
	Target       SidebarFormTarget      `json:"target"`
	BaseRevision string                 `json:"baseRevision"`
	Fields       []SidebarProposedField `json:"fields"`
	Status       string                 `json:"status"`
}

type SidebarPatchField struct {
	FieldID       string `json:"fieldId"`
	ExpectedValue any    `json:"expectedValue"`
	Value         any    `json:"value"`
}

type SidebarApprovedPatch struct {
	ProposalID       string              `json:"proposalId"`
	Target           SidebarFormTarget   `json:"target"`
	ExpectedRevision string              `json:"expectedRevision"`
	Fields           []SidebarPatchField `json:"fields"`
}

type SidebarEventEnvelope struct {
	EventID string          `json:"eventId"`
	Seq     int64           `json:"seq"`
	RunID   string          `json:"runId"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// ---------- 合同错误 ----------

var (
	ErrSidebarTargetInvalid     = errors.New("sidebar: invalid form target")
	ErrSidebarFormUnknown       = errors.New("sidebar: form not registered")
	ErrSidebarFieldUnknown      = errors.New("sidebar: field not registered")
	ErrSidebarFieldForbidden    = errors.New("sidebar: forbidden field")
	ErrSidebarFieldType         = errors.New("sidebar: field type mismatch")
	ErrSidebarFieldEnum         = errors.New("sidebar: field value not allowed")
	ErrSidebarFieldLength       = errors.New("sidebar: field value out of bounds")
	ErrSidebarFieldRequired     = errors.New("sidebar: field value required")
	ErrSidebarJSONPointer       = errors.New("sidebar: arbitrary json pointer rejected")
	ErrSidebarCredentialValue   = errors.New("sidebar: concrete credential value rejected")
	ErrSidebarCandidateUnknown  = errors.New("sidebar: candidate not in loaded snapshot")
	ErrSidebarCandidateSnapshot = errors.New("sidebar: candidate snapshot missing or malformed")
	ErrSidebarProposalInvalid   = errors.New("sidebar: invalid proposal")
	ErrSidebarPatchInvalid      = errors.New("sidebar: invalid approved patch")
	ErrSidebarEventInvalid      = errors.New("sidebar: invalid event envelope")
)

// proposal 状态、字段依据与事件类型都是冻结合同；后续阶段不得各自改名。
const (
	SidebarProposalPending   = "pending"
	SidebarProposalApplied   = "applied"
	SidebarProposalStale     = "stale"
	SidebarProposalDiscarded = "discarded"

	SidebarBasisExtracted   = "extracted"
	SidebarBasisTransformed = "transformed"
	SidebarBasisInferred    = "inferred"
	SidebarBasisUserEdited  = "user_edited"

	SidebarEventRunStarted   = "run_started"
	SidebarEventText         = "text"
	SidebarEventToolStarted  = "tool_started"
	SidebarEventToolFinished = "tool_finished"
	SidebarEventProposal     = "proposal"
	SidebarEventError        = "error"
	SidebarEventRunFinished  = "run_finished"
)

var (
	sidebarProposalStatuses = []string{SidebarProposalPending, SidebarProposalApplied, SidebarProposalStale, SidebarProposalDiscarded}
	sidebarProposalBases    = []string{SidebarBasisExtracted, SidebarBasisTransformed, SidebarBasisInferred, SidebarBasisUserEdited}
	sidebarEventTypes       = []string{
		SidebarEventRunStarted, SidebarEventText, SidebarEventToolStarted,
		SidebarEventToolFinished, SidebarEventProposal, SidebarEventError, SidebarEventRunFinished,
	}
	sidebarFieldTypeNames = []string{"string", "number", "boolean", "enum", "array", "object"}
)

// ---------- 表单注册表 ----------

type sidebarValueKind uint8

const (
	sidebarKindString sidebarValueKind = iota + 1
	sidebarKindNumber
	sidebarKindBool
	sidebarKindEnum
	sidebarKindArray
	sidebarKindObject
)

type sidebarFieldRule struct {
	kind     sidebarValueKind
	nonEmpty bool
	emptyOK  bool // 枚举允许空串（例如难度「可留空」）

	minRunes int
	maxRunes int

	maxItems    int
	stringItems bool

	enum []string

	stringMap bool // object 的键和值都必须是字符串

	bounded   bool
	minNumber float64
	maxNumber float64

	// scanSecrets 递归拒绝凭据键名和字面凭据值；用于 spec 的结构化请求字段。
	scanSecrets bool
	// scanLiteralSecrets 只拒绝字面凭据值，不拒绝 Authorization 之类的结构键；
	// 用于连接表单的 http-template，凭据以 {{credential}} 占位符出现。
	scanLiteralSecrets bool

	extra func(any) error
}

var sidebarFormRegistry = buildSidebarFormRegistry()

func buildSidebarFormRegistry() map[string]map[string]sidebarFieldRule {
	return map[string]map[string]sidebarFieldRule{
		"challenge_draft":           challengeDraftRules(),
		"agenthub_connection":       agenthubConnectionRules(),
		"platform_adapter_spec":     sidebarAdapterSpecRules(),
		"platform_challenge_filter": sidebarChallengeFilterRules(),
	}
}

func challengeDraftRules() map[string]sidebarFieldRule {
	return map[string]sidebarFieldRule{
		"name":            {kind: sidebarKindString, nonEmpty: true, maxRunes: 200},
		"description":     {kind: sidebarKindString, maxRunes: 8000},
		"goal":            {kind: sidebarKindString, maxRunes: 4000},
		"category":        {kind: sidebarKindString, maxRunes: 64},
		"difficulty":      {kind: sidebarKindEnum, enum: []string{"easy", "medium", "hard"}, emptyOK: true},
		"connection_info": {kind: sidebarKindString, maxRunes: 2000},
	}
}

func agenthubConnectionRules() map[string]sidebarFieldRule {
	return map[string]sidebarFieldRule{
		"label":       {kind: sidebarKindString, nonEmpty: true, maxRunes: 120},
		"adapterKind": {kind: sidebarKindEnum, enum: []string{"openai-chat", "anthropic", "http-template", "claude-cli", "pi-cli", "custom-cli"}},
		"baseUrl":     {kind: sidebarKindString, nonEmpty: true, maxRunes: 2048},
		"model":       {kind: sidebarKindString, maxRunes: 200},
		"template":    {kind: sidebarKindObject, maxItems: 64, scanLiteralSecrets: true},
	}
}

func sidebarChallengeFilterRules() map[string]sidebarFieldRule {
	return map[string]sidebarFieldRule{
		"search":        {kind: sidebarKindString, maxRunes: 200},
		"category":      {kind: sidebarKindString, maxRunes: 64},
		"difficulty":    {kind: sidebarKindEnum, enum: []string{"easy", "medium", "hard"}, emptyOK: true},
		"unsolvedOnly":  {kind: sidebarKindBool},
		"candidateKeys": {kind: sidebarKindArray, maxItems: 50, stringItems: true, maxRunes: 128},
	}
}

var (
	sidebarAdapterCapabilities   = []string{"list_collections", "list_challenges", "challenge_detail", "attachments", "submit_flag"}
	sidebarAdapterOpCapabilities = []string{"list_collections", "list_challenges", "challenge_detail", "submit_flag"}
	sidebarAdapterUnsupported    = []string{"list_collections", "list_challenges", "challenge_detail", "attachments", "submit_flag", "container_lifecycle", "scoreboard"}
)

func sidebarAdapterSpecRules() map[string]sidebarFieldRule {
	r := map[string]sidebarFieldRule{
		"spec_version": {kind: sidebarKindNumber, bounded: true, minNumber: 1, maxNumber: 1},
		"key":          {kind: sidebarKindString, nonEmpty: true, maxRunes: 41, extra: sidebarValidateAdapterKey},
		"label":        {kind: sidebarKindString, nonEmpty: true, maxRunes: 120},
		"provenance":   {kind: sidebarKindEnum, enum: []string{"official", "opensource", "reverse-engineered", "custom"}},
		"base_url":     {kind: sidebarKindString, maxRunes: 2048},

		"auth.mode":              {kind: sidebarKindEnum, enum: []string{"bearer", "token-prefix", "cookie-csrf", "signed-query", "custom-header", "none"}},
		"auth.header":            {kind: sidebarKindString, maxRunes: 120},
		"auth.prefix":            {kind: sidebarKindString, maxRunes: 64},
		"auth.credential_fields": {kind: sidebarKindArray, maxItems: 16, scanSecrets: true, extra: sidebarValidateCredentialDecls},
		"auth.sign.algo":         {kind: sidebarKindEnum, enum: []string{"sha256"}},
		"auth.sign.expr":         {kind: sidebarKindString, maxRunes: 512, scanSecrets: true},
		"auth.sign.params":       {kind: sidebarKindObject, stringMap: true, maxItems: 16, maxRunes: 32, scanSecrets: true},

		"unsupported": {kind: sidebarKindArray, maxItems: 7, stringItems: true, maxRunes: 64, extra: sidebarValidateUnsupported},
		"terms_note":  {kind: sidebarKindString, maxRunes: 1000},

		"pagination.mode":          {kind: sidebarKindEnum, enum: []string{"none", "page", "offset", "cursor"}},
		"pagination.page_size_key": {kind: sidebarKindString, maxRunes: 64},
		"pagination.cursor_path":   {kind: sidebarKindString, maxRunes: 256},
		"pagination.max_pages":     {kind: sidebarKindNumber, bounded: true, minNumber: 0, maxNumber: 100},

		"limits.min_interval_ms": {kind: sidebarKindNumber, bounded: true, minNumber: 0, maxNumber: 600000},
		"limits.max_page_size":   {kind: sidebarKindNumber, bounded: true, minNumber: 1, maxNumber: 500},

		"evidence": {kind: sidebarKindObject, stringMap: true, maxItems: 5, maxRunes: 2000, extra: sidebarValidateEvidence},
	}
	for _, cap := range sidebarAdapterOpCapabilities {
		sidebarAddAdapterOpRules(r, "capabilities."+cap)
	}
	r["capabilities.attachments.mode"] = sidebarFieldRule{kind: sidebarKindEnum, enum: []string{"signed_url", "direct_url"}}
	r["capabilities.attachments.auth"] = sidebarFieldRule{kind: sidebarKindEnum, enum: []string{"inherit", "none"}}
	sidebarAddAdapterOpRules(r, "capabilities.attachments.op")
	return r
}

// sidebarAddAdapterOpRules 只登记稳定叶子路径；父对象本身不可整体写入，
// 保证提案差异逐字段审核而不是一次替换整个能力块。
func sidebarAddAdapterOpRules(r map[string]sidebarFieldRule, prefix string) {
	r[prefix+".method"] = sidebarFieldRule{kind: sidebarKindEnum, enum: []string{"GET", "POST", "PUT", "DELETE"}}
	r[prefix+".url"] = sidebarFieldRule{kind: sidebarKindString, maxRunes: 2048, scanSecrets: true}
	r[prefix+".headers"] = sidebarFieldRule{kind: sidebarKindObject, stringMap: true, maxItems: 32, maxRunes: 512, scanSecrets: true}
	r[prefix+".query"] = sidebarFieldRule{kind: sidebarKindObject, stringMap: true, maxItems: 32, maxRunes: 256, scanSecrets: true}
	r[prefix+".body"] = sidebarFieldRule{kind: sidebarKindString, maxRunes: 8192, scanSecrets: true}
	r[prefix+".envelope.ok_path"] = sidebarFieldRule{kind: sidebarKindString, maxRunes: 256}
	r[prefix+".envelope.data_path"] = sidebarFieldRule{kind: sidebarKindString, maxRunes: 256}
	r[prefix+".extract"] = sidebarFieldRule{kind: sidebarKindObject, stringMap: true, maxItems: 32, maxRunes: 256, scanSecrets: true}
	r[prefix+".item_map"] = sidebarFieldRule{kind: sidebarKindObject, stringMap: true, maxItems: 32, maxRunes: 256, scanSecrets: true}
	r[prefix+".error_map"] = sidebarFieldRule{kind: sidebarKindObject, stringMap: true, maxItems: 32, maxRunes: 128, scanSecrets: true}
}

// SidebarFormRegistered 报告 formKey 是否是服务端注册的受控表单。
func SidebarFormRegistered(formKey string) bool {
	_, ok := sidebarFormRegistry[formKey]
	return ok
}

// SidebarFormKeys 返回注册表表单键的排序副本。
func SidebarFormKeys() []string {
	keys := make([]string, 0, len(sidebarFormRegistry))
	for k := range sidebarFormRegistry {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// SidebarFormFieldIDs 返回某表单允许的字段 ID 排序副本。
func SidebarFormFieldIDs(formKey string) []string {
	rules, ok := sidebarFormRegistry[formKey]
	if !ok {
		return nil
	}
	ids := make([]string, 0, len(rules))
	for id := range rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// ---------- 硬禁止字段 ----------

var sidebarForbiddenSuffixes = []string{
	"token", "apikey", "password", "passwd", "cookie", "secret",
	"privatekey", "credentialref", "credential", "command", "workdir",
	"bypassperms", "role",
}

// SidebarFieldForbidden 判定字段路径是否命中硬禁止集合（含 camelCase/snake_case
// 与嵌套路径的每一段）。该函数对导出（提案）与回填（审核补丁）共用。
func SidebarFieldForbidden(fieldID string) bool {
	for _, seg := range strings.FieldsFunc(fieldID, func(r rune) bool {
		return r == '.' || r == '/' || r == '\\'
	}) {
		norm := sidebarNormalizeToken(seg)
		if norm == "" {
			continue
		}
		if norm == "isadmin" || norm == "roles" {
			return true
		}
		for _, suffix := range sidebarForbiddenSuffixes {
			if norm == suffix || strings.HasSuffix(norm, suffix) {
				return true
			}
		}
	}
	return false
}

var sidebarCredentialValueKeys = []string{
	"token", "apikey", "password", "passwd", "cookie", "secret",
	"privatekey", "credentialref",
}

func sidebarCredentialValueKey(raw string) bool {
	norm := sidebarNormalizeToken(raw)
	if norm == "" {
		return false
	}
	if norm == "credential" || norm == "credentials" {
		return true
	}
	for _, key := range sidebarCredentialValueKeys {
		if norm == key || strings.HasSuffix(norm, key) {
			return true
		}
	}
	return false
}

func sidebarNormalizeToken(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ---------- 纯校验函数 ----------

// ValidateSidebarFormField 校验前端上报的字段快照形状（服务端不据此授权）。
func ValidateSidebarFormField(f SidebarFormField) error {
	if strings.TrimSpace(f.FieldID) == "" || f.FieldID != strings.TrimSpace(f.FieldID) {
		return sidebarError(ErrSidebarProposalInvalid, "fieldId 必填且不能含首尾空白")
	}
	if strings.TrimSpace(f.Label) == "" {
		return sidebarError(ErrSidebarProposalInvalid, "字段 %q 缺少 label", f.FieldID)
	}
	if !sidebarStringIn(sidebarFieldTypeNames, f.Type) {
		return sidebarError(ErrSidebarFieldType, "字段 %q 类型 %q 不在合同枚举内", f.FieldID, f.Type)
	}
	if len(f.Options) > 64 {
		return sidebarError(ErrSidebarFieldLength, "字段 %q 选项超过 64 项", f.FieldID)
	}
	return nil
}

// ValidateSidebarFormTarget 校验目标身份与注册表单白名单。
func ValidateSidebarFormTarget(t SidebarFormTarget) error {
	if !sidebarBoundedText(t.PageKey, 1, 64) {
		return sidebarError(ErrSidebarTargetInvalid, "pageKey 必填且不超过 64 字符")
	}
	if !sidebarBoundedText(t.FormKey, 1, 64) {
		return sidebarError(ErrSidebarTargetInvalid, "formKey 必填且不超过 64 字符")
	}
	if !SidebarFormRegistered(t.FormKey) {
		return sidebarError(ErrSidebarFormUnknown, "表单 %q 未注册", t.FormKey)
	}
	if !sidebarBoundedText(t.InstanceID, 1, 128) {
		return sidebarError(ErrSidebarTargetInvalid, "instanceId 必填且不超过 128 字符")
	}
	if t.RecordID != "" && utf8.RuneCountInString(t.RecordID) > 128 {
		return sidebarError(ErrSidebarTargetInvalid, "recordId 不超过 128 字符")
	}
	if !sidebarBoundedText(t.Label, 1, 120) {
		return sidebarError(ErrSidebarTargetInvalid, "label 必填且不超过 120 字符")
	}
	if !sidebarBoundedText(t.Route, 1, 512) || !strings.HasPrefix(t.Route, "/") {
		return sidebarError(ErrSidebarTargetInvalid, "route 必须是以 / 开头的页面路径")
	}
	return nil
}

// sidebarRegisteredFieldRule 校验稳定路径与硬禁止集合并返回注册规则；提案、补丁
// 与表单快照三处共用，保证 fieldID 白名单/路径/敏感字段判定完全一致。
func sidebarRegisteredFieldRule(formKey, fieldID string) (sidebarFieldRule, string, error) {
	rules, ok := sidebarFormRegistry[formKey]
	if !ok {
		return sidebarFieldRule{}, fieldID, sidebarError(ErrSidebarFormUnknown, "表单 %q 未注册", formKey)
	}
	fieldID = strings.TrimSpace(fieldID)
	if fieldID == "" {
		return sidebarFieldRule{}, fieldID, sidebarError(ErrSidebarFieldUnknown, "字段 ID 为空")
	}
	if !sidebarStablePath(fieldID) {
		return sidebarFieldRule{}, fieldID, sidebarError(ErrSidebarJSONPointer, "字段 %q 含非法路径字符", fieldID)
	}
	if SidebarFieldForbidden(fieldID) {
		return sidebarFieldRule{}, fieldID, sidebarError(ErrSidebarFieldForbidden, "字段 %q 属于禁止导出/回填的敏感字段", fieldID)
	}
	rule, ok := rules[fieldID]
	if !ok {
		return sidebarFieldRule{}, fieldID, sidebarError(ErrSidebarFieldUnknown, "表单 %q 不存在字段 %q", formKey, fieldID)
	}
	return rule, fieldID, nil
}

// ValidateSidebarFieldValue 校验某表单下一个字段的建议值；fieldID 必须命中注册表。
func ValidateSidebarFieldValue(formKey, fieldID string, value any) error {
	rule, trimmed, err := sidebarRegisteredFieldRule(formKey, fieldID)
	if err != nil {
		return err
	}
	if err := sidebarValidateRuleValue(rule, value); err != nil {
		return fmt.Errorf("字段 %q: %w", trimmed, err)
	}
	return nil
}

// validateSidebarSnapshotFieldValue 校验前端上报的表单当前值快照。快照是「现在是什么」，
// 必填字段可能暂为空，因此复用基线校验（不强制 nonEmpty），但路径/禁止字段/类型/枚举/
// 长度/秘密扫描全部保留。提案建议值仍走严格校验，二者不可混用。
func validateSidebarSnapshotFieldValue(formKey, fieldID string, value any) error {
	rule, trimmed, err := sidebarRegisteredFieldRule(formKey, fieldID)
	if err != nil {
		return err
	}
	if err := sidebarValidateBaselineValue(rule, value); err != nil {
		return fmt.Errorf("字段 %q: %w", trimmed, err)
	}
	return nil
}

// ValidateSidebarFormProposal 校验服务端构造提案前的模型建议：目标、字段白名单、
// 类型/枚举/长度、依据与来源形状。target 与 originalValue 的权威快照由调用方
// 在后续阶段从请求冻结，本函数只做合同与安全裁决。
func ValidateSidebarFormProposal(p SidebarFormProposal) error {
	if !sidebarBoundedText(p.ID, 1, 128) {
		return sidebarError(ErrSidebarProposalInvalid, "proposal id 必填且不超过 128 字符")
	}
	if !sidebarBoundedText(p.RunID, 1, 128) {
		return sidebarError(ErrSidebarProposalInvalid, "runId 必填且不超过 128 字符")
	}
	if err := ValidateSidebarFormTarget(p.Target); err != nil {
		return err
	}
	if !sidebarBoundedText(p.BaseRevision, 1, 128) {
		return sidebarError(ErrSidebarProposalInvalid, "baseRevision 必填且不超过 128 字符")
	}
	if !sidebarStringIn(sidebarProposalStatuses, p.Status) {
		return sidebarError(ErrSidebarProposalInvalid, "proposal status %q 不在合同枚举内", p.Status)
	}
	if len(p.Fields) == 0 {
		return sidebarError(ErrSidebarProposalInvalid, "提案至少包含一个字段")
	}
	if len(p.Fields) > 64 {
		return sidebarError(ErrSidebarFieldLength, "提案字段超过 64 个")
	}
	rules := sidebarFormRegistry[p.Target.FormKey]
	seen := make(map[string]bool, len(p.Fields))
	for _, f := range p.Fields {
		fieldID := strings.TrimSpace(f.FieldID)
		if fieldID == "" || fieldID != f.FieldID {
			return sidebarError(ErrSidebarProposalInvalid, "提案字段 ID 为空或含首尾空白")
		}
		if seen[fieldID] {
			return sidebarError(ErrSidebarProposalInvalid, "提案字段 %q 重复", fieldID)
		}
		seen[fieldID] = true
		if err := ValidateSidebarFieldValue(p.Target.FormKey, fieldID, f.SuggestedValue); err != nil {
			return err
		}
		rule := rules[fieldID]
		if f.SuggestedValue == nil && rule.nonEmpty {
			return sidebarError(ErrSidebarFieldRequired, "字段 %q 必须给出建议值", fieldID)
		}
		if f.OriginalValue != nil {
			if err := sidebarValidateBaselineValue(rule, f.OriginalValue); err != nil {
				return fmt.Errorf("字段 %q 原值: %w", fieldID, err)
			}
		}
		if !sidebarStringIn(sidebarProposalBases, f.Basis) {
			return sidebarError(ErrSidebarProposalInvalid, "字段 %q 依据 %q 不在合同枚举内", fieldID, f.Basis)
		}
		if err := sidebarValidateSourceIDs(fieldID, f.SourceIDs); err != nil {
			return err
		}
	}
	return nil
}

// sidebarCandidateSnapshot 是 platform_challenge_filter 的候选快照状态。
// provided 表示 context 至少出现了 candidates / candidateKeys 之一；
// malformed 表示出现了该键但不是数组——此时必须 fail-closed，不得退化为跳过校验。
type sidebarCandidateSnapshot struct {
	members   map[string]bool
	provided  bool
	malformed bool
}

// SidebarCandidateSnapshot 从运行上下文提取页面已主动加载的候选 ID 集合。
// 支持 context["candidates"]（元素为字符串，或含 id/key/remoteKey/remote_key 的对象）
// 与 context["candidateKeys"]（字符串数组）两种形态。本函数只读，不拉取题库。
func SidebarCandidateSnapshot(ctx map[string]any) sidebarCandidateSnapshot {
	snap := sidebarCandidateSnapshot{members: make(map[string]bool)}
	if ctx == nil {
		return snap
	}
	if raw, ok := ctx["candidates"]; ok {
		snap.provided = true
		items, array := sidebarSliceValue(raw)
		if !array {
			snap.malformed = true
			return snap
		}
		for _, item := range items {
			if s, ok := item.(string); ok {
				if s != "" {
					snap.members[s] = true
				}
				continue
			}
			obj, ok := sidebarStringMapValue(item)
			if !ok {
				continue
			}
			for _, key := range []string{"id", "key", "remoteKey", "remote_key"} {
				if s, ok := obj[key].(string); ok && s != "" {
					snap.members[s] = true
					break
				}
			}
		}
	}
	if raw, ok := ctx["candidateKeys"]; ok {
		snap.provided = true
		items, array := sidebarSliceValue(raw)
		if !array {
			snap.malformed = true
			return snap
		}
		for _, item := range items {
			if s, ok := item.(string); ok && s != "" {
				snap.members[s] = true
			}
		}
	}
	return snap
}

// ValidateSidebarChallengeCandidateMembership 要求候选选择里的每个 ID 都属于当前已加载
// 候选快照；只做集合成员判定，不改写、不导入、不预览。
func ValidateSidebarChallengeCandidateMembership(value any, members map[string]bool) error {
	items, ok := sidebarSliceValue(value)
	if !ok {
		return sidebarError(ErrSidebarFieldType, "candidateKeys 需要数组")
	}
	for _, item := range items {
		key, ok := item.(string)
		if !ok {
			return sidebarError(ErrSidebarFieldType, "candidateKeys 元素必须是字符串")
		}
		if !members[key] {
			return sidebarError(ErrSidebarCandidateUnknown, "候选 %q 不在当前已加载候选集合内", key)
		}
	}
	return nil
}

// ValidateSidebarFormProposalWithCandidates 在通用提案校验之上，对 platform_challenge_filter
// 的 candidateKeys 施加候选快照成员校验，且对快照缺失/畸形 fail-closed：
//   - 上下文未提供 candidates/candidateKeys 或提供的不是数组：拒绝提案；
//   - 快照为空数组：仅允许空选择，任何非空 candidateKeys 都被拒绝；
//   - 快照非空：每个候选都必须是快照成员。
//
// 提案不含 candidateKeys 字段时不依赖快照。
func ValidateSidebarFormProposalWithCandidates(p SidebarFormProposal, snap sidebarCandidateSnapshot) error {
	if err := ValidateSidebarFormProposal(p); err != nil {
		return err
	}
	if p.Target.FormKey != "platform_challenge_filter" {
		return nil
	}
	for _, f := range p.Fields {
		if strings.TrimSpace(f.FieldID) != "candidateKeys" {
			continue
		}
		if snap.malformed {
			return sidebarError(ErrSidebarCandidateSnapshot, "candidates/candidateKeys 不是合法数组")
		}
		if !snap.provided {
			return sidebarError(ErrSidebarCandidateSnapshot, "缺少已加载候选快照，无法校验 candidateKeys")
		}
		if err := ValidateSidebarChallengeCandidateMembership(f.SuggestedValue, snap.members); err != nil {
			return err
		}
	}
	return nil
}

// ValidateSidebarApprovedPatch 校验回填补丁：字段必须再次命中注册表，禁止字段
// 与未知字段都被拒绝；expectedValue 只做类型校验，冲突判定在前端原子操作里完成。
func ValidateSidebarApprovedPatch(p SidebarApprovedPatch) error {
	if !sidebarBoundedText(p.ProposalID, 1, 128) {
		return sidebarError(ErrSidebarPatchInvalid, "proposalId 必填且不超过 128 字符")
	}
	if err := ValidateSidebarFormTarget(p.Target); err != nil {
		return err
	}
	if !sidebarBoundedText(p.ExpectedRevision, 1, 128) {
		return sidebarError(ErrSidebarPatchInvalid, "expectedRevision 必填且不超过 128 字符")
	}
	if len(p.Fields) == 0 {
		return sidebarError(ErrSidebarPatchInvalid, "补丁至少包含一个字段")
	}
	if len(p.Fields) > 64 {
		return sidebarError(ErrSidebarFieldLength, "补丁字段超过 64 个")
	}
	rules := sidebarFormRegistry[p.Target.FormKey]
	seen := make(map[string]bool, len(p.Fields))
	for _, f := range p.Fields {
		fieldID := strings.TrimSpace(f.FieldID)
		if fieldID == "" || fieldID != f.FieldID {
			return sidebarError(ErrSidebarPatchInvalid, "补丁字段 ID 为空或含首尾空白")
		}
		if seen[fieldID] {
			return sidebarError(ErrSidebarPatchInvalid, "补丁字段 %q 重复", fieldID)
		}
		seen[fieldID] = true
		if err := ValidateSidebarFieldValue(p.Target.FormKey, fieldID, f.Value); err != nil {
			return err
		}
		rule := rules[fieldID]
		if f.ExpectedValue != nil {
			if err := sidebarValidateBaselineValue(rule, f.ExpectedValue); err != nil {
				return fmt.Errorf("字段 %q 审核基线: %w", fieldID, err)
			}
		}
	}
	return nil
}

// ValidateSidebarEventEnvelope 校验事件信封：序号从 1 开始，类型冻结，payload 必须是合法 JSON。
func ValidateSidebarEventEnvelope(e SidebarEventEnvelope) error {
	if !sidebarBoundedText(e.EventID, 1, 128) {
		return sidebarError(ErrSidebarEventInvalid, "eventId 必填且不超过 128 字符")
	}
	if e.Seq < 1 {
		return sidebarError(ErrSidebarEventInvalid, "seq 必须从 1 开始")
	}
	if !sidebarBoundedText(e.RunID, 1, 128) {
		return sidebarError(ErrSidebarEventInvalid, "runId 必填且不超过 128 字符")
	}
	if !sidebarStringIn(sidebarEventTypes, e.Type) {
		return sidebarError(ErrSidebarEventInvalid, "事件类型 %q 不在合同枚举内", e.Type)
	}
	if len(e.Payload) == 0 || !json.Valid(e.Payload) {
		return sidebarError(ErrSidebarEventInvalid, "payload 必须是合法 JSON")
	}
	return nil
}

// ---------- 校验辅助 ----------

// sidebarValidateBaselineValue 校验提案原值/补丁审核基线；基线允许为空，
// 因此不套用 nonEmpty 约束，其余类型/枚举/长度规则保持不变。
func sidebarValidateBaselineValue(rule sidebarFieldRule, value any) error {
	rule.nonEmpty = false
	return sidebarValidateRuleValue(rule, value)
}

func sidebarValidateRuleValue(rule sidebarFieldRule, value any) error {
	if value == nil {
		return nil
	}
	switch rule.kind {
	case sidebarKindString:
		s, ok := value.(string)
		if !ok {
			return sidebarError(ErrSidebarFieldType, "需要字符串")
		}
		if rule.nonEmpty && strings.TrimSpace(s) == "" {
			return sidebarError(ErrSidebarFieldRequired, "不能为空")
		}
		if !sidebarRuneBounds(s, rule.maxRunes) {
			return sidebarError(ErrSidebarFieldLength, "字符串超过 %d 字符", rule.maxRunes)
		}
	case sidebarKindEnum:
		s, ok := value.(string)
		if !ok {
			return sidebarError(ErrSidebarFieldType, "需要字符串枚举值")
		}
		if s == "" && rule.emptyOK {
			break
		}
		if !sidebarStringIn(rule.enum, s) {
			return sidebarError(ErrSidebarFieldEnum, "值 %q 不在允许集合内", s)
		}
	case sidebarKindNumber:
		n, ok := sidebarNumberValue(value)
		if !ok {
			return sidebarError(ErrSidebarFieldType, "需要数字")
		}
		if rule.bounded && (n < rule.minNumber || n > rule.maxNumber) {
			return sidebarError(ErrSidebarFieldLength, "数字 %.4g 超出 [%.4g, %.4g]", n, rule.minNumber, rule.maxNumber)
		}
	case sidebarKindBool:
		if _, ok := value.(bool); !ok {
			return sidebarError(ErrSidebarFieldType, "需要布尔值")
		}
	case sidebarKindArray:
		items, ok := sidebarSliceValue(value)
		if !ok {
			return sidebarError(ErrSidebarFieldType, "需要数组")
		}
		if rule.maxItems > 0 && len(items) > rule.maxItems {
			return sidebarError(ErrSidebarFieldLength, "数组超过 %d 项", rule.maxItems)
		}
		if rule.stringItems {
			for _, item := range items {
				s, ok := item.(string)
				if !ok {
					return sidebarError(ErrSidebarFieldType, "数组元素必须是字符串")
				}
				if !sidebarRuneBounds(s, rule.maxRunes) {
					return sidebarError(ErrSidebarFieldLength, "数组元素超过 %d 字符", rule.maxRunes)
				}
			}
		}
	case sidebarKindObject:
		m, ok := sidebarStringMapValue(value)
		if !ok {
			return sidebarError(ErrSidebarFieldType, "需要对象")
		}
		if rule.maxItems > 0 && len(m) > rule.maxItems {
			return sidebarError(ErrSidebarFieldLength, "对象超过 %d 个键", rule.maxItems)
		}
		if rule.stringMap {
			for k, v := range m {
				s, ok := v.(string)
				if !ok {
					return sidebarError(ErrSidebarFieldType, "对象键 %q 的值必须是字符串", k)
				}
				if utf8.RuneCountInString(k) > 128 || !sidebarRuneBounds(s, rule.maxRunes) {
					return sidebarError(ErrSidebarFieldLength, "对象键 %q 或值超长", k)
				}
			}
		}
	default:
		return sidebarError(ErrSidebarFieldType, "未知字段类型")
	}
	if rule.extra != nil {
		if err := rule.extra(value); err != nil {
			return err
		}
	}
	if rule.scanSecrets {
		if err := sidebarScanSecretValues(value, true); err != nil {
			return err
		}
	}
	if rule.scanLiteralSecrets {
		if err := sidebarScanSecretValues(value, false); err != nil {
			return err
		}
	}
	return nil
}

// sidebarScanSecretValues 递归检查字面凭据值；blockKeys 为真时同时拒绝
// token/api_key/... 之类的键名（credential_fields 里的 secret:true 布尔声明除外）。
func sidebarScanSecretValues(value any, blockKeys bool) error {
	return sidebarWalkSecrets(value, blockKeys, 0)
}

func sidebarWalkSecrets(value any, blockKeys bool, depth int) error {
	if value == nil {
		return nil
	}
	if depth > 16 {
		return sidebarError(ErrSidebarFieldLength, "对象嵌套过深")
	}
	if s, ok := value.(string); ok {
		if sidebarLooksLikeLiteralCredential(s) {
			return sidebarError(ErrSidebarCredentialValue, "疑似具体凭据值")
		}
		return nil
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Interface, reflect.Ptr:
		if rv.IsNil() {
			return nil
		}
		return sidebarWalkSecrets(rv.Elem().Interface(), blockKeys, depth+1)
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return nil
		}
		iter := rv.MapRange()
		for iter.Next() {
			key := iter.Key().String()
			child := iter.Value().Interface()
			if blockKeys && sidebarCredentialValueKey(key) {
				if sidebarNormalizeToken(key) == "secret" {
					if _, isBool := child.(bool); isBool {
						continue
					}
				}
				return sidebarError(ErrSidebarCredentialValue, "键 %q 疑似承载凭据", key)
			}
			if err := sidebarWalkSecrets(child, blockKeys, depth+1); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < rv.Len(); i++ {
			if err := sidebarWalkSecrets(rv.Index(i).Interface(), blockKeys, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func sidebarLooksLikeLiteralCredential(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	if lower == "" {
		return false
	}
	for _, prefix := range []string{"sk-", "ghp_", "gho_", "ghs_", "github_pat_", "xoxb-", "xoxp-", "xoxa-", "akia", "-----begin"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	for _, prefix := range []string{"bearer ", "basic ", "token "} {
		if strings.HasPrefix(lower, prefix) {
			rest := strings.TrimSpace(lower[len(prefix):])
			if rest != "" && !strings.Contains(rest, "{{") {
				return true
			}
		}
	}
	return false
}

func sidebarValidateAdapterKey(value any) error {
	s, ok := value.(string)
	if !ok {
		return sidebarError(ErrSidebarFieldType, "key 需要字符串")
	}
	if s == "" {
		return nil
	}
	if len(s) < 2 || len(s) > 41 {
		return sidebarError(ErrSidebarFieldLength, "key 长度必须在 2..41")
	}
	for i, r := range s {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || (r == '-' && i > 0) {
			continue
		}
		return sidebarError(ErrSidebarFieldEnum, "key 只允许小写字母、数字和连字符，且首字符为字母或数字")
	}
	return nil
}

// sidebarValidateCredentialDecls 只允许声明凭据字段 schema，不允许携带任何具体值。
func sidebarValidateCredentialDecls(value any) error {
	items, ok := sidebarSliceValue(value)
	if !ok {
		return sidebarError(ErrSidebarFieldType, "credential_fields 需要数组")
	}
	if len(items) > 16 {
		return sidebarError(ErrSidebarFieldLength, "credential_fields 超过 16 项")
	}
	for i, item := range items {
		decl, ok := sidebarStringMapValue(item)
		if !ok {
			return sidebarError(ErrSidebarFieldType, "credential_fields[%d] 需要对象", i)
		}
		name := ""
		for k, v := range decl {
			switch k {
			case "name":
				s, ok := v.(string)
				if !ok {
					return sidebarError(ErrSidebarFieldType, "credential_fields[%d].name 需要字符串", i)
				}
				name = strings.TrimSpace(s)
			case "label", "required_when":
				if _, ok := v.(string); !ok {
					return sidebarError(ErrSidebarFieldType, "credential_fields[%d].%s 需要字符串", i, k)
				}
			case "secret":
				if _, ok := v.(bool); !ok {
					return sidebarError(ErrSidebarFieldType, "credential_fields[%d].secret 需要布尔值", i)
				}
			default:
				return sidebarError(ErrSidebarCredentialValue, "credential_fields[%d] 含非声明键 %q", i, k)
			}
		}
		if name == "" {
			return sidebarError(ErrSidebarFieldRequired, "credential_fields[%d].name 必填", i)
		}
		if !sidebarRuneBounds(name, 64) {
			return sidebarError(ErrSidebarFieldLength, "credential_fields[%d].name 超过 64 字符", i)
		}
	}
	return nil
}

func sidebarValidateUnsupported(value any) error {
	items, ok := sidebarSliceValue(value)
	if !ok {
		return sidebarError(ErrSidebarFieldType, "unsupported 需要数组")
	}
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			return sidebarError(ErrSidebarFieldType, "unsupported 元素需要字符串")
		}
		if !sidebarStringIn(sidebarAdapterUnsupported, s) {
			return sidebarError(ErrSidebarFieldEnum, "unsupported 值 %q 未声明", s)
		}
	}
	return nil
}

func sidebarValidateEvidence(value any) error {
	m, ok := sidebarStringMapValue(value)
	if !ok {
		return sidebarError(ErrSidebarFieldType, "evidence 需要对象")
	}
	for k, v := range m {
		if !sidebarStringIn(sidebarAdapterCapabilities, k) {
			return sidebarError(ErrSidebarFieldEnum, "evidence 键 %q 不是已声明能力", k)
		}
		s, ok := v.(string)
		if !ok {
			return sidebarError(ErrSidebarFieldType, "evidence[%q] 需要字符串原文", k)
		}
		if !sidebarRuneBounds(s, 2000) {
			return sidebarError(ErrSidebarFieldLength, "evidence[%q] 超过 2000 字符", k)
		}
	}
	return nil
}

func sidebarValidateSourceIDs(fieldID string, ids []string) error {
	if len(ids) > 8 {
		return sidebarError(ErrSidebarProposalInvalid, "字段 %q 来源超过 8 个", fieldID)
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || utf8.RuneCountInString(id) > 128 {
			return sidebarError(ErrSidebarProposalInvalid, "字段 %q 来源 ID 非法", fieldID)
		}
		if seen[id] {
			return sidebarError(ErrSidebarProposalInvalid, "字段 %q 来源 ID 重复", fieldID)
		}
		seen[id] = true
	}
	return nil
}

// sidebarStablePath 只接受点分稳定路径；JSON Pointer、数组下标和通配符一律拒绝。
func sidebarStablePath(path string) bool {
	if path == "" || strings.ContainsAny(path, "/~[]*#\\ \t\r\n") {
		return false
	}
	for _, seg := range strings.Split(path, ".") {
		if seg == "" {
			return false
		}
	}
	return true
}

func sidebarNumberValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func sidebarSliceValue(v any) ([]any, bool) {
	if items, ok := v.([]any); ok {
		return items, true
	}
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, false
	}
	items := make([]any, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		items = append(items, rv.Index(i).Interface())
	}
	return items, true
}

func sidebarStringMapValue(v any) (map[string]any, bool) {
	if m, ok := v.(map[string]any); ok {
		if m == nil {
			return map[string]any{}, true
		}
		return m, true
	}
	rv := reflect.ValueOf(v)
	if !rv.IsValid() || rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	out := make(map[string]any, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		out[iter.Key().String()] = iter.Value().Interface()
	}
	return out, true
}

func sidebarRuneBounds(s string, max int) bool {
	if max <= 0 {
		return true
	}
	return utf8.RuneCountInString(s) <= max
}

func sidebarBoundedText(s string, min, max int) bool {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	return n >= min && (max <= 0 || n <= max)
}

func sidebarStringIn(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func sidebarError(sentinel error, format string, args ...any) error {
	return fmt.Errorf("%w: %s", sentinel, fmt.Sprintf(format, args...))
}

const (
	sidebarMessageTextMaxRunes = 4000
	sidebarContextMaxBytes     = 64 << 10
	sidebarFieldsMaxCount      = 64
	sidebarImagesMaxPerTurn    = 4
	sidebarEventsHeartbeat     = 15 * time.Second
	sidebarEventsPoll          = 250 * time.Millisecond
)

// sidebarProviderResolver 便于测试注入 fake provider；生产走现有全局/按 profile provider。
var sidebarProviderResolver = func(s *Server, profileID int64) (llm.Provider, string, bool) {
	if profileID > 0 {
		prov, cfg, ok := s.providerForProfile(profileID)
		return prov, cfg.Model, ok
	}
	prov, cfg, ok := s.globalProvider()
	return prov, cfg.Model, ok
}

// sidebarToolboxResolver 便于测试注入受限工具；生产使用独立出站与一次性沙箱。
// 搜索复用现有 web_search 后端配置；未启用时 Search 为 nil，工具明确报告不可用。
var sidebarToolboxResolver = func(s *Server) *agent.SidebarToolbox {
	budget := agent.DefaultSidebarToolBudget()
	tb := &agent.SidebarToolbox{
		Budget: budget,
		Fetch:  agent.NewSidebarFetcher(budget),
		Python: sidebarPythonSandbox{},
	}
	if s != nil && s.m != nil {
		if sp := agent.NewSidebarSearchProvider(s.m.WebSearchOpts()); sp != nil {
			tb.Search = sp
		}
	}
	return tb
}

// sidebarPythonSandbox 把 executor 的一次性无网络容器接到 agent 的受限工具接口。
// Docker 不可用时返回错误，由工具层报告 blocked，绝不退回宿主机。
type sidebarPythonSandbox struct{}

func (sidebarPythonSandbox) RunPython(ctx context.Context, code string) (agent.SidebarPythonResult, error) {
	res, err := executor.RunSidebarPython(ctx, code, executor.SidebarPythonOptions{})
	out := agent.SidebarPythonResult{
		Stdout: res.Stdout, Stderr: res.Stderr, ExitCode: res.ExitCode,
		Truncated: res.Truncated, TimedOut: res.TimedOut,
	}
	return out, mapSidebarPythonError(err)
}

// mapSidebarPythonError 把 executor 的可识别错误映射到 agent 合同哨兵：
// 清理失败必须保持致命语义，镜像缺失必须保持 blocked 语义。
func mapSidebarPythonError(err error) error {
	switch {
	case errors.Is(err, executor.ErrSidebarPythonCleanupFailed):
		return fmt.Errorf("%w: %v", agent.ErrSidebarPythonCleanupFailed, err)
	case errors.Is(err, executor.ErrSidebarPythonImageMissing):
		return fmt.Errorf("%w: %v", agent.ErrSidebarPythonImageMissing, err)
	default:
		return err
	}
}

var sidebarRecoveryOnce sync.Once

// sidebarStartupCleanup 可在测试中替换：启动恢复不得在单测里调用真实 Docker。
var sidebarStartupCleanup = executor.CleanupOrphanSidebarPythonContainers

// recoverSidebarAssistantState 是进程内首次注册路由时的启动恢复：先回收上次
// 崩溃遗留的一次性 Python 容器，再把遗留的 queued/running run 收敛为 failed/interrupted。
func (s *Server) recoverSidebarAssistantState() {
	if n, err := sidebarStartupCleanup(context.Background()); err != nil {
		log.Printf("[sidebar] 清理遗留 Python 容器失败: %v", err)
	} else if n > 0 {
		log.Printf("[sidebar] 启动清理：%d 个遗留 Python 容器已回收", n)
	}
	if s.m == nil || s.m.pg == nil {
		return
	}
	if n, err := s.m.pg.RecoverInterruptedSidebarRuns(); err != nil {
		log.Printf("[sidebar] 恢复未终结 run 失败: %v", err)
	} else if n > 0 {
		log.Printf("[sidebar] 启动恢复：%d 个未终结 run 已标记 failed/interrupted", n)
	}
}

// registerSidebarAssistantRoutes 挂载 /api/sidebar-assistant/* 并做一次启动恢复；
// 恢复不重跑任何 run。
func (s *Server) registerSidebarAssistantRoutes(mux *http.ServeMux) {
	sidebarRecoveryOnce.Do(s.recoverSidebarAssistantState)

	mux.HandleFunc("POST /api/sidebar-assistant/conversations", s.createSidebarConversation)
	mux.HandleFunc("GET /api/sidebar-assistant/conversations", s.listSidebarConversations)
	mux.HandleFunc("GET /api/sidebar-assistant/conversations/{id}", s.getSidebarConversation)
	mux.HandleFunc("DELETE /api/sidebar-assistant/conversations/{id}", s.deleteSidebarConversation)
	mux.HandleFunc("POST /api/sidebar-assistant/conversations/{id}/messages", s.createSidebarMessage)
	mux.HandleFunc("GET /api/sidebar-assistant/conversations/{id}/messages", s.listSidebarMessages)
	mux.HandleFunc("GET /api/sidebar-assistant/runs/{id}", s.getSidebarRun)
	mux.HandleFunc("GET /api/sidebar-assistant/runs/{id}/events", s.sidebarRunEvents)
	mux.HandleFunc("POST /api/sidebar-assistant/runs/{id}/cancel", s.cancelSidebarRun)
	mux.HandleFunc("POST /api/sidebar-assistant/conversations/{id}/images", s.uploadSidebarImage)
	mux.HandleFunc("GET /api/sidebar-assistant/conversations/{id}/images/{imageId}", s.getSidebarImage)
	mux.HandleFunc("DELETE /api/sidebar-assistant/conversations/{id}/images/{imageId}", s.deleteSidebarImage)
	mux.HandleFunc("PATCH /api/sidebar-assistant/proposals/{id}", s.patchSidebarProposal)
}

// writeSidebarStoreErr 把所有权/生命周期错误映射为统一 HTTP 状态。
func writeSidebarStoreErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeErr(w, http.StatusNotFound, "资源不存在")
	case errors.Is(err, db.ErrSidebarRunConflict):
		writeErr(w, http.StatusConflict, "当前会话已有运行中的请求，请等待或先取消")
	case errors.Is(err, db.ErrSidebarRunTerminal):
		writeErr(w, http.StatusConflict, "运行已结束")
	case errors.Is(err, db.ErrSidebarProposalNotPending):
		writeErr(w, http.StatusConflict, "提案已处理，不能再次变更")
	case errors.Is(err, db.ErrSidebarProposalRunNotCompleted):
		writeErr(w, http.StatusConflict, "运行未成功完成，提案不能标记为已应用")
	default:
		writeErr(w, http.StatusInternalServerError, "侧边栏数据读写失败: "+err.Error())
	}
}

func sidebarViewer(w http.ResponseWriter, r *http.Request) (viewer, bool) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "未登录")
		return viewer{}, false
	}
	return v, true
}

func decodeSidebarJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体解析失败: "+err.Error())
		return false
	}
	return true
}

func sidebarAppendEvent(pg *db.DB, runID, typ string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		raw = []byte(`{}`)
	}
	_, err = pg.AppendSidebarEvent(runID, typ, raw)
	return err
}

// ---------- 会话 ----------

type sidebarConversationReq struct {
	Title string `json:"title"`
}

func (s *Server) createSidebarConversation(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req sidebarConversationReq
	if r.ContentLength != 0 && !decodeSidebarJSON(w, r, &req) {
		return
	}
	title := strings.TrimSpace(req.Title)
	if utf8.RuneCountInString(title) > 200 {
		writeErr(w, http.StatusBadRequest, "title 不能超过 200 字符")
		return
	}
	conv, err := pg.CreateSidebarConversation(v.ID, title)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"conversation": conv})
}

func (s *Server) listSidebarConversations(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 50)
	items, err := pg.ListSidebarConversations(v.ID, limit)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getSidebarConversation(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id := r.PathValue("id")
	conv, err := pg.SidebarConversationForOwner(id, v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	messages, err := pg.ListSidebarMessages(id, v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	images, err := pg.ListSidebarImages(id, v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conversation": conv,
		"messages":     messages,
		"images":       images,
	})
}

func (s *Server) deleteSidebarConversation(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id := r.PathValue("id")
	paths, err := pg.SidebarImageStoredPaths(id, v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	if err := pg.DeleteSidebarConversation(id, v.ID); err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	for _, rel := range paths {
		if full, rerr := resolveSidebarImagePath(s.dataDir, rel); rerr == nil {
			_ = os.Remove(full)
		}
	}
	_ = os.Remove(filepath.Join(sidebarImageBase(s.dataDir), id)) // 目录空了才成功，失败不影响正确性
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// ---------- 消息与 run ----------

type sidebarMessageReq struct {
	ClientMessageID string             `json:"clientMessageId"`
	Target          SidebarFormTarget  `json:"target"`
	BaseRevision    string             `json:"baseRevision"`
	Fields          []SidebarFormField `json:"fields"`
	Context         map[string]any     `json:"context"`
	Text            string             `json:"text"`
	ImageIDs        []string           `json:"imageIds"`
	LLMProfileID    int64              `json:"llm_profile_id"`
}

func (s *Server) createSidebarMessage(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req sidebarMessageReq
	if !decodeSidebarJSON(w, r, &req) {
		return
	}
	convID := r.PathValue("id")
	if _, err := pg.SidebarConversationForOwner(convID, v.ID); err != nil {
		writeSidebarStoreErr(w, err)
		return
	}

	clientID := strings.TrimSpace(req.ClientMessageID)
	if !sidebarBoundedText(clientID, 1, 128) || clientID != req.ClientMessageID {
		writeErr(w, http.StatusBadRequest, "clientMessageId 必填且不超过 128 字符")
		return
	}
	if err := ValidateSidebarFormTarget(req.Target); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !sidebarBoundedText(req.BaseRevision, 1, 128) {
		writeErr(w, http.StatusBadRequest, "baseRevision 必填且不超过 128 字符")
		return
	}
	if len(req.Fields) > sidebarFieldsMaxCount {
		writeErr(w, http.StatusBadRequest, "表单字段超过 64 个")
		return
	}
	seen := make(map[string]bool, len(req.Fields))
	for _, f := range req.Fields {
		if err := ValidateSidebarFormField(f); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if seen[f.FieldID] {
			writeErr(w, http.StatusBadRequest, "表单字段重复: "+f.FieldID)
			return
		}
		seen[f.FieldID] = true
		// 快照是当前表单状态，必填字段可能暂为空：用基线校验而非严格建议值校验。
		// 候选快照成员校验只在提案（建议值）阶段执行，不限制用户当前选择。
		if err := validateSidebarSnapshotFieldValue(req.Target.FormKey, f.FieldID, f.Value); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if len(req.Context) > 0 {
		raw, err := json.Marshal(req.Context)
		if err != nil || len(raw) > sidebarContextMaxBytes {
			writeErr(w, http.StatusBadRequest, "context 过大或不是合法 JSON")
			return
		}
		if err := sidebarScanSecretValues(req.Context, true); err != nil {
			writeErr(w, http.StatusBadRequest, "context 疑似包含凭据，未发送给模型")
			return
		}
	}
	imageIDs := sidebarUniqueStrings(req.ImageIDs)
	if len(imageIDs) > sidebarImagesMaxPerTurn {
		writeErr(w, http.StatusBadRequest, "一次最多 4 张图片")
		return
	}
	for _, id := range imageIDs {
		if !sidebarBoundedText(id, 1, 128) {
			writeErr(w, http.StatusBadRequest, "图片 ID 非法")
			return
		}
	}
	text := strings.TrimSpace(req.Text)
	if utf8.RuneCountInString(text) > sidebarMessageTextMaxRunes {
		writeErr(w, http.StatusBadRequest, "text 不能超过 4000 个字符")
		return
	}
	if text == "" && len(imageIDs) == 0 {
		writeErr(w, http.StatusBadRequest, "text 与图片不能同时为空")
		return
	}
	if text == "" {
		text = "请根据图片整理表单信息"
	}
	if req.LLMProfileID < 0 {
		writeErr(w, http.StatusBadRequest, "llm_profile_id 必须是非负整数")
		return
	}

	targetRaw, err := json.Marshal(req.Target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "target 序列化失败")
		return
	}
	fieldsRaw, err := json.Marshal(req.Fields)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "fields 序列化失败")
		return
	}
	contextRaw, err := json.Marshal(req.Context)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "context 序列化失败")
		return
	}

	msg, run, created, err := pg.CreateSidebarTurn(v.ID, convID, db.SidebarTurnRequest{
		ClientMessageID: clientID,
		Target:          targetRaw,
		BaseRevision:    req.BaseRevision,
		Fields:          fieldsRaw,
		Context:         contextRaw,
		Text:            text,
		ImageIDs:        imageIDs,
		LLMProfileID:    req.LLMProfileID,
	})
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	if !created {
		writeJSON(w, http.StatusOK, map[string]any{
			"messageId": msg.ID,
			"runId":     run.ID,
			"status":    run.Status,
			"replayed":  true,
		})
		return
	}
	go s.runSidebarRun(run)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"messageId": msg.ID,
		"runId":     run.ID,
		"status":    run.Status,
		"replayed":  false,
	})
}

func (s *Server) listSidebarMessages(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	items, err := pg.ListSidebarMessages(r.PathValue("id"), v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getSidebarRun(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	runID := r.PathValue("id")
	run, err := pg.SidebarRunForOwner(runID, v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	proposals, err := pg.ListSidebarProposalsForRun(runID, v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "proposals": proposals})
}

func (s *Server) cancelSidebarRun(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	runID := r.PathValue("id")
	run, terminalNow, err := pg.RequestSidebarCancel(runID, v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	if terminalNow {
		_ = sidebarAppendEvent(pg, runID, SidebarEventRunFinished, map[string]any{"status": db.SidebarRunCancelled})
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "cancelled": terminalNow})
}

// sidebarRunEvents 是有序事件回放：after=seq，断线重连不重跑；订阅结束不取消 run。
func (s *Server) sidebarRunEvents(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	runID := r.PathValue("id")
	if _, err := pg.SidebarRunForOwner(runID, v.ID); err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unavailable")
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	if _, err := w.Write([]byte(": connected\n\n")); err != nil {
		return
	}
	flusher.Flush()

	tick := time.NewTicker(sidebarEventsPoll)
	defer tick.Stop()
	heartbeat := time.NewTicker(sidebarEventsHeartbeat)
	defer heartbeat.Stop()
	terminalIdleTicks := 0
	for {
		events, err := pg.ListSidebarEvents(runID, v.ID, after)
		if err != nil {
			return
		}
		sawFinished := false
		for _, e := range events {
			envelope := map[string]any{
				"eventId": e.EventID,
				"seq":     e.Seq,
				"runId":   e.RunID,
				"type":    e.Type,
				"payload": json.RawMessage(e.Payload),
			}
			b, err := json.Marshal(envelope)
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, b); err != nil {
				return
			}
			after = e.Seq
			if e.Type == SidebarEventRunFinished {
				sawFinished = true
			}
		}
		if len(events) > 0 {
			flusher.Flush()
		}
		if sawFinished {
			return
		}
		run, err := pg.SidebarRunForOwner(runID, v.ID)
		if err != nil {
			return
		}
		if run.Status != db.SidebarRunQueued && run.Status != db.SidebarRunRunning {
			// 终态但 run_finished 尚未写入时给一点宽限，避免订阅提前关闭。
			if len(events) == 0 {
				terminalIdleTicks++
			}
			if terminalIdleTicks >= 8 {
				return
			}
		} else {
			terminalIdleTicks = 0
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case <-tick.C:
		case <-heartbeat.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// ---------- 后台运行 ----------

func (s *Server) runSidebarRun(queued db.SidebarRun) {
	pg := s.m.pg
	runID := queued.ID
	ownerID := queued.OwnerID
	convID := queued.ConversationID

	run, ok, err := pg.ClaimSidebarRun(runID)
	if err != nil || !ok {
		return // 已被取消/终态，不重跑
	}
	_ = sidebarAppendEvent(pg, runID, SidebarEventRunStarted, map[string]any{"status": db.SidebarRunRunning})

	finalize := func(status, message string) {
		effective, ferr := pg.FinishSidebarRun(runID, status, message, nil)
		if ferr != nil {
			log.Printf("[sidebar] 结束 run %s 失败: %v", runID, ferr)
			return
		}
		// 失败/取消后任何仍 pending 的提案都不可再回填。
		if effective != db.SidebarRunCompleted {
			if _, serr := pg.StaleSidebarProposalsForRun(runID, ownerID); serr != nil {
				log.Printf("[sidebar] 标记 run %s 提案失效失败: %v", runID, serr)
			}
		}
		if effective == db.SidebarRunFailed && message != "" {
			// message 与 error 是同一合同的两种字段名，前端兼容两者。
			_ = sidebarAppendEvent(pg, runID, SidebarEventError, map[string]any{"message": message, "error": message})
		}
		payload := map[string]any{"status": effective}
		if effective == db.SidebarRunFailed && message != "" {
			payload["error"] = message
		}
		_ = sidebarAppendEvent(pg, runID, SidebarEventRunFinished, payload)
	}

	var reqPayload struct {
		Fields       json.RawMessage `json:"fields"`
		Context      json.RawMessage `json:"context"`
		Text         string          `json:"text"`
		ImageIDs     []string        `json:"imageIds"`
		LLMProfileID int64           `json:"llmProfileId"`
	}
	if len(run.Request) > 0 {
		if err := json.Unmarshal(run.Request, &reqPayload); err != nil {
			finalize(db.SidebarRunFailed, "请求快照解析失败")
			return
		}
	}
	var target SidebarFormTarget
	if err := json.Unmarshal(run.Target, &target); err != nil {
		finalize(db.SidebarRunFailed, "目标快照解析失败")
		return
	}
	var fields []SidebarFormField
	if len(reqPayload.Fields) > 0 {
		if err := json.Unmarshal(reqPayload.Fields, &fields); err != nil {
			finalize(db.SidebarRunFailed, "表单快照解析失败")
			return
		}
	}
	var contextMap map[string]any
	if len(reqPayload.Context) > 0 {
		_ = json.Unmarshal(reqPayload.Context, &contextMap)
	}
	sourceIDs, err := pg.SidebarSourceIDs(convID, ownerID)
	if err != nil {
		finalize(db.SidebarRunFailed, "读取来源失败")
		return
	}

	prov, _, ready := sidebarProviderResolver(s, reqPayload.LLMProfileID)
	if !ready || prov == nil {
		finalize(db.SidebarRunFailed, "未配置可用的 LLM，无法生成提案")
		return
	}

	host := &sidebarRunHost{
		pg:                pg,
		ownerID:           ownerID,
		conversationID:    convID,
		target:            target,
		fields:            fields,
		sourceIDs:         sourceIDs,
		candidateSnapshot: SidebarCandidateSnapshot(contextMap),
	}
	runner := &agent.SidebarRunner{Provider: prov, MaxTokens: 1200, Host: host, Tools: sidebarToolboxResolver(s)}

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(sidebarEventsPoll)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
				if requested, err := pg.RunCancelRequested(runID); err == nil && requested {
					cancel()
					return
				}
				if cur, err := pg.SidebarRunForOwner(runID, ownerID); err == nil &&
					cur.Status != db.SidebarRunRunning {
					cancel()
					return
				}
			}
		}
	}()

	snap := agent.SidebarRunSnapshot{
		RunID:        runID,
		TargetLabel:  target.Label,
		TargetRoute:  target.Route,
		BaseRevision: run.BaseRevision,
		Context:      contextMap,
		Text:         reqPayload.Text,
		ImageCount:   len(reqPayload.ImageIDs),
	}
	for _, f := range fields {
		snap.Fields = append(snap.Fields, agent.SidebarSnapshotField{
			FieldID: f.FieldID, Label: f.Label, Type: f.Type, Value: f.Value, Required: f.Required,
		})
	}

	err = runner.Run(ctx, snap)
	switch {
	case err == nil:
		finalize(db.SidebarRunCompleted, "")
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil:
		finalize(db.SidebarRunCancelled, "")
	default:
		finalize(db.SidebarRunFailed, sidebarSafeError(err))
	}
}

// sidebarRunHost 实现 agent.SidebarRunnerHost：事件由 DB 追加，提案经 P1 裁决后落库。
type sidebarRunHost struct {
	pg             *db.DB
	ownerID        int64
	conversationID string
	target         SidebarFormTarget
	fields         []SidebarFormField
	sourceIDs      map[string]bool
	// 候选快照：仅 platform_challenge_filter 用到，来自本 run 的请求上下文。
	candidateSnapshot sidebarCandidateSnapshot
}

func (h *sidebarRunHost) AppendEvent(ctx context.Context, runID, eventType string, payload any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return sidebarAppendEvent(h.pg, runID, eventType, payload)
}

// RegisterSource 把工具实际返回的资料登记到本会话；返回的 ID 是本轮唯一可被
// proposal 引用的来源。URL 由工具层脱敏后传入。
func (h *sidebarRunHost) RegisterSource(ctx context.Context, runID string, src agent.SidebarSource) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	kind := src.Kind
	switch kind {
	case "web", "image", "python", "text":
	default:
		kind = "text"
	}
	row, err := h.pg.AddSidebarSource(
		h.ownerID, h.conversationID, &runID, kind,
		truncateRunes(strings.TrimSpace(src.Title), 200),
		truncateRunes(strings.TrimSpace(src.URL), 512),
		truncateRunes(strings.TrimSpace(src.Excerpt), 2000),
		truncateRunes(strings.TrimSpace(src.Location), 64),
	)
	if err != nil {
		return "", err
	}
	h.sourceIDs[row.ID] = true
	return row.ID, nil
}

func (h *sidebarRunHost) PublishProposal(ctx context.Context, runID string, reply agent.SidebarModelReply) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	run, err := h.pg.SidebarRunForOwner(runID, h.ownerID)
	if err != nil {
		return err
	}
	if run.Status != db.SidebarRunRunning || run.CancelRequested {
		return errors.New("sidebar: 运行已结束或已取消，不发布提案")
	}
	baseByID := make(map[string]SidebarFormField, len(h.fields))
	for _, f := range h.fields {
		baseByID[f.FieldID] = f
	}
	proposal := SidebarFormProposal{
		ID:           db.NewSidebarID(),
		RunID:        runID,
		Target:       h.target, // 服务端冻结的目标，不采纳模型改写
		BaseRevision: run.BaseRevision,
		Status:       SidebarProposalPending,
	}
	seen := make(map[string]bool, len(reply.Proposal))
	for _, mf := range reply.Proposal {
		base, ok := baseByID[mf.FieldID]
		if !ok {
			return fmt.Errorf("sidebar: 字段 %q 不在表单快照内", mf.FieldID)
		}
		if seen[mf.FieldID] {
			return fmt.Errorf("sidebar: 字段 %q 重复提议", mf.FieldID)
		}
		seen[mf.FieldID] = true
		for _, sid := range mf.SourceIDs {
			if !h.sourceIDs[sid] {
				return fmt.Errorf("sidebar: 来源 %q 不属于本会话", sid)
			}
		}
		proposal.Fields = append(proposal.Fields, SidebarProposedField{
			FieldID:        mf.FieldID,
			OriginalValue:  base.Value,
			SuggestedValue: mf.SuggestedValue,
			SourceIDs:      mf.SourceIDs,
			Basis:          mf.Basis,
		})
	}
	if err := ValidateSidebarFormProposalWithCandidates(proposal, h.candidateSnapshot); err != nil {
		return err
	}
	fieldsJSON, err := json.Marshal(proposal.Fields)
	if err != nil {
		return err
	}
	stored, err := h.pg.CreateSidebarProposal(h.ownerID, h.conversationID, runID, run.Target, run.BaseRevision, fieldsJSON)
	if err != nil {
		return err
	}
	proposal.ID = stored.ID
	sources, err := h.proposalSourceDetails(proposal.Fields)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"id":           proposal.ID,
		"runId":        proposal.RunID,
		"target":       proposal.Target,
		"baseRevision": proposal.BaseRevision,
		"fields":       proposal.Fields,
		"status":       proposal.Status,
		"sources":      sources,
	}
	return sidebarAppendEvent(h.pg, runID, SidebarEventProposal, payload)
}

// sidebarProposalSourceDetail 是 proposal 事件里来源的展示视图；不含位置等内部字段。
type sidebarProposalSourceDetail struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Excerpt string `json:"excerpt"`
}

// proposalSourceDetails 查出提案实际引用的来源详情，按字段引用顺序去重输出。
func (h *sidebarRunHost) proposalSourceDetails(fields []SidebarProposedField) ([]sidebarProposalSourceDetail, error) {
	out := []sidebarProposalSourceDetail{}
	var order []string
	seen := map[string]bool{}
	for _, f := range fields {
		for _, sid := range f.SourceIDs {
			if !seen[sid] {
				seen[sid] = true
				order = append(order, sid)
			}
		}
	}
	if len(order) == 0 {
		return out, nil
	}
	sources, err := h.pg.ListSidebarSources(h.conversationID, h.ownerID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]db.SidebarSource, len(sources))
	for _, s := range sources {
		byID[s.ID] = s
	}
	for _, id := range order {
		s, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("sidebar: 来源 %q 不在本会话", id)
		}
		out = append(out, sidebarProposalSourceDetail{
			ID: s.ID, Kind: s.Kind, Title: s.Title, URL: s.URL, Excerpt: s.Excerpt,
		})
	}
	return out, nil
}

func sidebarSafeError(err error) string {
	msg := strings.ReplaceAll(err.Error(), "\n", " ")
	msg = strings.TrimSpace(msg)
	if utf8.RuneCountInString(msg) > 300 {
		msg = string([]rune(msg)[:300])
	}
	if msg == "" {
		msg = "运行失败"
	}
	return msg
}

// ---------- 图片 ----------

const (
	sidebarImageMaxPerConversation = 4
)

func sidebarImageBase(dataDir string) string {
	return filepath.Join(dataDir, "sidebar-assistant")
}

func resolveSidebarImagePath(dataDir, rel string) (string, error) {
	base := sidebarImageBase(dataDir)
	full := filepath.Join(base, rel)
	back, err := filepath.Rel(base, full)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) {
		return "", errors.New("图片路径越界")
	}
	return full, nil
}

func (s *Server) uploadSidebarImage(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	convID := r.PathValue("id")
	if _, err := pg.SidebarConversationForOwner(convID, v.ID); err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	existing, err := pg.ListSidebarImages(convID, v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	if len(existing) >= sidebarImageMaxPerConversation {
		writeErr(w, http.StatusConflict, "每个会话最多 4 张图片，请先删除不用的")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, draftImageMaxBytes+draftImageFormSlack)
	if err := r.ParseMultipartForm(draftImageMaxBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "图片不能超过 8MiB")
			return
		}
		writeErr(w, http.StatusBadRequest, "解析上传失败: "+err.Error())
		return
	}
	data, hdr, ok := readDraftImageFile(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "缺少上传文件（表单字段 file）")
		return
	}
	if hdr.Size > draftImageMaxBytes || int64(len(data)) > draftImageMaxBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "图片不能超过 8MiB")
		return
	}
	head := data
	if len(head) > 512 {
		head = head[:512]
	}
	mime, status, message := draftImageMime(head)
	if status != 0 {
		writeErr(w, status, message)
		return
	}
	width, height, err := decodeDraftImageDimensions(data, mime)
	if err != nil {
		writeErr(w, http.StatusUnsupportedMediaType, err.Error())
		return
	}
	if width <= 0 || height <= 0 || int64(width)*int64(height) > draftImageMaxPixels {
		writeErr(w, http.StatusBadRequest, "图片像素过大（上限 2000 万像素）")
		return
	}

	imageID := db.NewSidebarID()
	ext := ".png"
	if mime == "image/jpeg" {
		ext = ".jpg"
	}
	rel := filepath.Join(convID, imageID+ext)
	full, err := resolveSidebarImagePath(s.dataDir, rel)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "图片路径非法")
		return
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建图片目录失败")
		return
	}
	if err := writeDraftImageFile(full, data); err != nil {
		writeErr(w, http.StatusInternalServerError, "保存图片失败")
		return
	}
	rec := db.SidebarImage{
		ID: imageID, ConversationID: convID, OwnerID: v.ID, Mime: mime,
		SizeBytes: int64(len(data)), Width: width, Height: height, StoredPath: rel,
	}
	if err := pg.AddSidebarImage(v.ID, convID, rec); err != nil {
		_ = os.Remove(full)
		writeSidebarStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"image": map[string]any{
		"id": rec.ID, "mime": rec.Mime, "size_bytes": rec.SizeBytes,
		"width": rec.Width, "height": rec.Height,
	}})
}

func (s *Server) getSidebarImage(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	img, err := pg.SidebarImageForOwner(r.PathValue("id"), r.PathValue("imageId"), v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	full, err := resolveSidebarImagePath(s.dataDir, img.StoredPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "图片路径非法")
		return
	}
	data, err := os.ReadFile(full)
	if err != nil {
		writeErr(w, http.StatusNotFound, "图片文件不存在")
		return
	}
	w.Header().Set("Content-Type", img.Mime)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) deleteSidebarImage(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	stored, err := pg.DeleteSidebarImage(r.PathValue("id"), r.PathValue("imageId"), v.ID)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	if full, rerr := resolveSidebarImagePath(s.dataDir, stored); rerr == nil {
		_ = os.Remove(full)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// ---------- 提案回执 ----------

type sidebarProposalPatchReq struct {
	Status string `json:"status"`
}

func (s *Server) patchSidebarProposal(w http.ResponseWriter, r *http.Request) {
	v, ok := sidebarViewer(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req sidebarProposalPatchReq
	if !decodeSidebarJSON(w, r, &req) {
		return
	}
	if req.Status != SidebarProposalApplied && req.Status != SidebarProposalDiscarded {
		writeErr(w, http.StatusBadRequest, "status 只能是 applied 或 discarded")
		return
	}
	p, err := pg.UpdateSidebarProposalStatus(r.PathValue("id"), v.ID, req.Status)
	if err != nil {
		writeSidebarStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"proposal": p})
}

func sidebarUniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
