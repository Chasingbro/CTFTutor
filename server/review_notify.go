package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Chasingbro/ctftutor/notify"
)

// settingNotifyEnabled 是复习提醒总开关。默认开：它用于维护期一键止血，
// 真正的启用条件仍是「有没有配渠道」。
const settingNotifyEnabled = "notify_enabled"

// reviewReminderMessage 复用 notify 渠道渲染一条「该复习了」消息（计划书 Q5 / D9）。
// 走通用 Channel.Send，不经过任何事件表或投递队列。
func reviewReminderMessage(items []reviewReminderItem) notify.Message {
	m := notify.Message{Items: make([]notify.Item, 0, len(items))}
	for _, it := range items {
		m.Items = append(m.Items, notify.Item{
			// FindingID 置 0：这条消息不对应任何漏洞详情页。
			Name:      "复习提醒：" + it.Name,
			VulnClass: "复习",
			Severity:  "low",
			Summary: fmt.Sprintf("知识节点 %s（%s）已到复习时间，间隔 %d 天。",
				it.NodeID, it.Category, it.IntervalDays),
		})
	}
	return m
}

type reviewReminderItem struct {
	NodeID       string
	Name         string
	Category     string
	IntervalDays int
}

// sendReviewReminders 把当前用户到期的复习节点经启用的通知渠道发出去。
// 返回成功投递的渠道数。没有启用渠道时不报错——提醒是可选增强。
func (s *Server) sendReviewReminders(ctx context.Context, userID int64) (int, error) {
	if !s.m.pg.GetBool(settingNotifyEnabled, true) {
		return 0, nil
	}
	due, err := s.m.pg.DueReviews(userID, time.Now(), 20)
	if err != nil {
		return 0, err
	}
	if len(due) == 0 {
		return 0, nil
	}
	items := make([]reviewReminderItem, 0, len(due))
	for _, row := range due {
		item := reviewReminderItem{NodeID: row.NodeID, IntervalDays: row.IntervalDays}
		if n, err := s.m.pg.GetKBNode(row.NodeID); err == nil && n != nil {
			item.Name = n.Name
			item.Category = n.Category
		}
		if item.Name == "" {
			item.Name = row.NodeID
		}
		items = append(items, item)
	}
	msg := reviewReminderMessage(items)

	channels, err := s.m.pg.ListNotificationChannels(ctx)
	if err != nil {
		return 0, err
	}
	sent := 0
	for _, ch := range channels {
		if ch.Enabled != nil && !*ch.Enabled {
			continue
		}
		c, ok := notify.Get(ch.Kind)
		if !ok {
			continue
		}
		var cfg map[string]any
		if len(ch.Config) > 0 {
			_ = json.Unmarshal(ch.Config, &cfg)
		}
		if cfg == nil {
			cfg = map[string]any{}
		}
		if _, err := c.Send(ctx, cfg, msg); err != nil {
			log.Printf("[review] 复习提醒投递失败 channel=%d kind=%s: %v", ch.ID, ch.Kind, err)
			continue
		}
		sent++
	}
	return sent, nil
}

// POST /api/review/remind — 立即把到期复习节点推给当前用户（D9）。
func (s *Server) remindDueReviews(w http.ResponseWriter, r *http.Request) {
	v, ok := viewerFrom(r)
	if !ok {
		writeErr(w, 401, "未授权")
		return
	}
	userID := v.ID
	if raw := r.URL.Query().Get("user_id"); raw != "" && v.isOwner() {
		if n, err := parsePositiveInt(raw); err == nil {
			userID = n
		}
	}
	sent, err := s.sendReviewReminders(r.Context(), userID)
	if err != nil {
		writeErr(w, 500, "发送复习提醒失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"channels_sent": sent})
}

// reviewSchedulerTick 是后台复习提醒的钩子。owner 视角下的「全部到期节点」
// 每个 tick 最多提醒一次；用 settings 记录上次提醒时间避免刷屏。
func (s *Server) reviewSchedulerTick(ctx context.Context) {
	if s.m == nil || s.m.pg == nil {
		return
	}
	last, ok, _ := s.m.pg.GetSetting("review_reminder_last_sent")
	if ok {
		if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(last)); err == nil {
			if time.Since(ts) < 6*time.Hour {
				return
			}
		}
	}
	users, err := s.m.pg.ListUsers()
	if err != nil {
		return
	}
	total := 0
	for _, u := range users {
		if u.Disabled {
			continue
		}
		n, err := s.sendReviewReminders(ctx, u.ID)
		if err != nil {
			log.Printf("[review] 用户 %d 提醒失败: %v", u.ID, err)
			continue
		}
		total += n
	}
	if total > 0 {
		_ = s.m.pg.SetSetting("review_reminder_last_sent", time.Now().UTC().Format(time.RFC3339))
	}
}

// reviewDueSummary 是前端仪表盘用的到期汇总（含节点名）。
func (s *Server) reviewDueSummary(userID int64) ([]map[string]any, error) {
	due, err := s.m.pg.DueReviews(userID, time.Now(), 50)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(due))
	for _, row := range due {
		item := map[string]any{
			"node_id": row.NodeID, "due_at": row.DueAt,
			"interval_days": row.IntervalDays, "ef": row.EF,
		}
		if n, err := s.m.pg.GetKBNode(row.NodeID); err == nil && n != nil {
			item["name"] = n.Name
			item["category"] = n.Category
		}
		out = append(out, item)
	}
	return out, nil
}

// reviewReminderInterval 是后台复习提醒的最小间隔。
const reviewReminderInterval = 30 * time.Minute

// runReviewReminderLoop 周期触发复习提醒，与 notifier 一样失败只记日志。
func (s *Server) runReviewReminderLoop(ctx context.Context) {
	s.selfCheck.Register(selfCheckSpec{Key: "review_reminder", Label: "复习提醒", Kind: selfCheckInterval, Interval: reviewReminderInterval})
	t := time.NewTicker(reviewReminderInterval)
	defer t.Stop()
	// 启动后先跑一次：进程可能停机很久，到期节点不该等下一个 tick。
	s.reviewSchedulerTick(ctx)
	s.selfCheck.Beat("review_reminder")
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.reviewSchedulerTick(ctx)
			s.selfCheck.Beat("review_reminder")
		}
	}
}
