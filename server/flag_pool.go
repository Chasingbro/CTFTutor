package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Chasingbro/ctftutor/db"
	"github.com/Chasingbro/ctftutor/engine"
)

// flagPoolEntry 表示全局 Flag 候选池中的单条候选记录。
// 所有 Agent（Worker / Planner / MainAgent / 外接 CLI）均可读取该共享文件，默认非堵塞。
type flagPoolEntry struct {
	Candidate string `json:"candidate"`
	ReviewID  int64  `json:"review_id,omitempty"`
	BranchID  string `json:"branch_id,omitempty"`
	SolverID  string `json:"solver_id,omitempty"`
	Status    string `json:"status"` // pending | accepted | kept | rejected
	Feedback  string `json:"feedback,omitempty"`
	Detail    string `json:"detail,omitempty"`
	FoundAt   string `json:"found_at"`
	DecidedAt string `json:"decided_at,omitempty"`
}

// flagPoolState 是任务级全局可读的 Flag 候选池与验证策略快照，落盘于 data/tasks/<taskID>/flag_candidates.json。
type flagPoolState struct {
	TaskID                 int64           `json:"task_id"`
	FlagMode               engine.FlagMode `json:"flag_mode"`                 // single | multi
	ExpectedFlagCount      int             `json:"expected_flag_count"`       // multi 模式目标数量，0=不限
	PostCandidateWindowSec int             `json:"post_candidate_window_sec"` // single 模式提出候选后继续探索窗口（秒）
	AcceptedCount          int             `json:"accepted_count"`
	AwaitingVerification   bool            `json:"awaiting_verification"`
	WindowExpiresAt        string          `json:"window_expires_at,omitempty"`
	WindowRefreshCount     int             `json:"window_refresh_count"`
	PoolPath               string          `json:"pool_path"`
	Candidates             []flagPoolEntry `json:"candidates"`
	UpdatedAt              string          `json:"updated_at"`
}

var flagPoolMu sync.Mutex

func (s *Server) flagPoolPath(taskID int64) string {
	base := "data"
	if s != nil && s.m != nil && strings.TrimSpace(s.m.dir) != "" {
		base = s.m.dir
	}
	return filepath.Join(base, "tasks", strconv.FormatInt(taskID, 10), "flag_candidates.json")
}

func normalizeFlagPolicy(p engine.FlagPolicy) engine.FlagPolicy {
	if p.Mode != engine.FlagModeMulti {
		p.Mode = engine.FlagModeSingle
	}
	if p.ExpectedCount < 0 {
		p.ExpectedCount = 0
	}
	if p.PostCandidateWindowSec <= 0 {
		p.PostCandidateWindowSec = 60
	}
	return p
}

func (s *Server) loadFlagPoolLocked(taskID int64) *flagPoolState {
	p := s.flagPoolPath(taskID)
	def := engine.DefaultFlagPolicy()
	st := &flagPoolState{
		TaskID:                 taskID,
		FlagMode:               def.Mode,
		ExpectedFlagCount:      def.ExpectedCount,
		PostCandidateWindowSec: def.PostCandidateWindowSec,
		PoolPath:               p,
		Candidates:             []flagPoolEntry{},
		UpdatedAt:              time.Now().Format(time.RFC3339),
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(raw) == 0 {
		return st
	}
	if err := json.Unmarshal(raw, st); err != nil {
		return st
	}
	st.TaskID = taskID
	st.PoolPath = p
	pol := normalizeFlagPolicy(engine.FlagPolicy{
		Mode:                   st.FlagMode,
		ExpectedCount:          st.ExpectedFlagCount,
		PostCandidateWindowSec: st.PostCandidateWindowSec,
	})
	st.FlagMode = pol.Mode
	st.ExpectedFlagCount = pol.ExpectedCount
	st.PostCandidateWindowSec = pol.PostCandidateWindowSec
	if st.Candidates == nil {
		st.Candidates = []flagPoolEntry{}
	}
	return st
}

func (s *Server) saveFlagPoolLocked(st *flagPoolState) error {
	if st == nil || st.PoolPath == "" {
		return nil
	}
	st.UpdatedAt = time.Now().Format(time.RFC3339)
	accepted := 0
	for _, c := range st.Candidates {
		if c.Status == "accepted" {
			accepted++
		}
	}
	st.AcceptedCount = accepted

	if err := os.MkdirAll(filepath.Dir(st.PoolPath), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.PoolPath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, st.PoolPath)
}

func (s *Server) loadFlagPool(taskID int64) *flagPoolState {
	flagPoolMu.Lock()
	defer flagPoolMu.Unlock()
	return s.loadFlagPoolLocked(taskID)
}

func (s *Server) updateFlagPoolPolicy(taskID int64, pol engine.FlagPolicy) *flagPoolState {
	pol = normalizeFlagPolicy(pol)
	flagPoolMu.Lock()
	defer flagPoolMu.Unlock()
	st := s.loadFlagPoolLocked(taskID)
	st.FlagMode = pol.Mode
	st.ExpectedFlagCount = pol.ExpectedCount
	st.PostCandidateWindowSec = pol.PostCandidateWindowSec
	st.AwaitingVerification = false
	st.WindowExpiresAt = ""
	_ = s.saveFlagPoolLocked(st)
	return st
}

func (s *Server) upsertFlagPoolCandidate(taskID int64, entry flagPoolEntry) (bool, *flagPoolState) {
	entry.Candidate = strings.TrimSpace(entry.Candidate)
	if entry.Candidate == "" || isFusedPlaceholderFlag(entry.Candidate) {
		return false, s.loadFlagPool(taskID)
	}
	flagPoolMu.Lock()
	defer flagPoolMu.Unlock()
	st := s.loadFlagPoolLocked(taskID)
	for i := range st.Candidates {
		if st.Candidates[i].Candidate == entry.Candidate {
			if entry.ReviewID > 0 && st.Candidates[i].ReviewID == 0 {
				st.Candidates[i].ReviewID = entry.ReviewID
				_ = s.saveFlagPoolLocked(st)
			}
			return false, st
		}
	}
	if entry.Status == "" {
		entry.Status = "pending"
	}
	if entry.FoundAt == "" {
		entry.FoundAt = time.Now().Format(time.RFC3339)
	}
	st.Candidates = append(st.Candidates, entry)
	_ = s.saveFlagPoolLocked(st)
	return true, st
}

func (s *Server) setFlagPoolWindowState(taskID int64, awaiting bool, expiresAt string, refreshDelta int) *flagPoolState {
	flagPoolMu.Lock()
	defer flagPoolMu.Unlock()
	st := s.loadFlagPoolLocked(taskID)
	st.AwaitingVerification = awaiting
	st.WindowExpiresAt = expiresAt
	if refreshDelta > 0 {
		st.WindowRefreshCount += refreshDelta
	}
	_ = s.saveFlagPoolLocked(st)
	return st
}

func (s *Server) decideFlagPoolEntry(taskID int64, candidate, status, feedback string, refreshWindow bool) (*flagPoolEntry, *flagPoolState, bool) {
	candidate = strings.TrimSpace(candidate)
	flagPoolMu.Lock()
	defer flagPoolMu.Unlock()
	st := s.loadFlagPoolLocked(taskID)
	var hit *flagPoolEntry
	for i := range st.Candidates {
		if st.Candidates[i].Candidate == candidate {
			st.Candidates[i].Status = status
			st.Candidates[i].Feedback = strings.TrimSpace(feedback)
			st.Candidates[i].DecidedAt = time.Now().Format(time.RFC3339)
			cp := st.Candidates[i]
			hit = &cp
			break
		}
	}
	if hit == nil {
		return nil, st, false
	}
	if refreshWindow {
		st.WindowRefreshCount++
		st.AwaitingVerification = false
		st.WindowExpiresAt = ""
	}
	_ = s.saveFlagPoolLocked(st)
	return hit, st, true
}

// GET /api/tasks/{id}/flag-pool — 读取任务全局 Flag 候选池（含策略、倒计时与全部候选状态）。
func (s *Server) getTaskFlagPool(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的任务 ID")
		return
	}
	writeJSON(w, http.StatusOK, s.loadFlagPool(taskID))
}

// POST /api/tasks/{id}/flag-pool/config — 更新任务的单/多 Flag 策略与缓冲窗口。
func (s *Server) updateTaskFlagPoolConfig(w http.ResponseWriter, r *http.Request) {
	task, ok := s.taskForRequest(w, r)
	if !ok {
		return
	}
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "无效的任务 ID")
		return
	}
	var req struct {
		FlagMode               string `json:"flag_mode"`
		ExpectedFlagCount      int    `json:"expected_flag_count"`
		PostCandidateWindowSec int    `json:"post_candidate_window_sec"`
	}
	if r.Body == nil || json.NewDecoder(r.Body).Decode(&req) != nil {
		writeErr(w, http.StatusBadRequest, "请求体格式错误")
		return
	}
	st := s.updateFlagPoolPolicy(taskID, engine.FlagPolicy{
		Mode:                   engine.FlagMode(strings.TrimSpace(req.FlagMode)),
		ExpectedCount:          req.ExpectedFlagCount,
		PostCandidateWindowSec: req.PostCandidateWindowSec,
	})
	writeJSON(w, http.StatusOK, st)
}

// syncFlagPoolToReviewDB 在全局候选池人工裁决后同步回写 task_flag_reviews。
func (s *Server) syncFlagPoolToReviewDB(r *http.Request, task *Task, taskID, reviewID int64, decision, feedback string) {
	if s.m == nil || s.m.pg == nil || reviewID <= 0 {
		return
	}
	v, _ := viewerFrom(r)
	_, _ = s.m.pg.DecideTaskFlagReview(db.FlagReviewDecision{
		TaskID:   taskID,
		ReviewID: reviewID,
		ActorID:  v.ID,
		Decision: decision,
		Feedback: strings.TrimSpace(feedback),
	})
}
