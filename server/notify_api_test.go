package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/notify"
)

// 漏洞投递引擎已拆除；渠道管理保留。这里只断言对外 DTO 的脱敏行为，
// 不连数据库。

func TestNotificationChannelRawConfigIsNotSerialized(t *testing.T) {
	body, err := json.Marshal(db.NotificationChannel{Config: json.RawMessage(`{"webhook":"fixture-only"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["config"]; present {
		t.Fatal("storage model must not serialize raw channel configuration")
	}
}

func TestNotifyChannelDTOMasksSecrets(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"webhook": "https://oapi.dingtalk.com/robot/send?access_token=real-secret-value",
		"secret":  "SEC-real-signing-key",
	})
	enabled := true
	dto := toNotifyChannelDTO(&db.NotificationChannel{
		ID:      7,
		Name:    "复习提醒群",
		Kind:    notify.KindDingTalk,
		Enabled: &enabled,
		Config:  raw,
	})

	if !dto.Enabled || dto.Name != "复习提醒群" || dto.ID != 7 {
		t.Fatalf("渠道基本字段未正确透出: %+v", dto)
	}
	if len(dto.SecretKeys) == 0 {
		t.Fatal("应上报钉钉的凭据字段")
	}
	body, _ := json.Marshal(dto.Config)
	if strings.Contains(string(body), "real-secret-value") || strings.Contains(string(body), "SEC-real-signing-key") {
		t.Fatalf("DTO 回显了明文凭据: %s", body)
	}
	for _, key := range dto.SecretKeys {
		v, _ := dto.Config[key].(string)
		if !notify.IsMasked(v) {
			t.Fatalf("凭据字段 %s 未掩码: %v", key, dto.Config[key])
		}
	}
}

func TestNotifyChannelDTOUnknownKindHidesConfig(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"webhook": "https://example.com/secret"})
	dto := toNotifyChannelDTO(&db.NotificationChannel{
		ID:     8,
		Name:   "未知类型",
		Kind:   "not-registered",
		Config: raw,
	})
	if len(dto.Config) != 0 {
		t.Fatalf("未知渠道类型不应回显配置: %v", dto.Config)
	}
	if len(dto.SecretKeys) != 0 {
		t.Fatalf("未知渠道类型不应上报凭据字段: %v", dto.SecretKeys)
	}
}

func TestNotifyTestMessageIsNotAFinding(t *testing.T) {
	msg := notifyTestMessage()
	if len(msg.Items) != 1 {
		t.Fatalf("测试消息应只有一条，得到 %d", len(msg.Items))
	}
	item := msg.Items[0]
	if item.FindingID != 0 {
		t.Fatalf("测试消息不应关联漏洞: %d", item.FindingID)
	}
	if !strings.Contains(item.Summary, "复习提醒") {
		t.Fatalf("测试消息应说明用途: %q", item.Summary)
	}
}
