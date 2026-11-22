package server

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/Chasingbro/ctftutor/db"
	"golang.org/x/crypto/bcrypt"
)

// errLastOwner 阻止把最后一个启用的 owner 降级或禁用——否则系统再没人能管理。
var errLastOwner = errors.New("系统必须保留至少一个启用的 owner")

// bcryptHash 是密码哈希的唯一入口，避免各处 cost 不一致。
func bcryptHash(pw string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

// scopeOwnerIDs 返回当前调用者能看到的任务归属范围（计划书 §12.2）。
// 返回 nil 表示「不按 owner 过滤」（owner 视角）。trainee 得到自己，
// coach 得到被指派学员 + 自己，其他角色一律空集——空集必须被上层当成
// 「什么都看不到」，绝不能退化成「看到全部」。
func (s *Server) scopeOwnerIDs(r *http.Request) (ids []int64, unrestricted bool) {
	v, ok := viewerFrom(r)
	if !ok {
		// 未鉴权路径（仅测试/内部调用）按 owner 处理；生产路径在
		// requireAuth 后一定带 viewer。
		return nil, true
	}
	if v.isOwner() {
		return nil, true
	}
	if v.Role == db.RoleCoach {
		trainees, err := s.m.pg.ListCoachTrainees(v.ID)
		if err != nil {
			log.Printf("[scope] 读取 coach 指派失败: %v", err)
			return []int64{}, false
		}
		return append(trainees, v.ID), false
	}
	return []int64{v.ID}, false
}

// canAccessTask 判定当前调用者是否可见/可操作某任务。owner 全通；其余角色
// 必须命中归属范围或 coach 指派。找不到任务或无权访问一律返回 false，
// 调用方据此回 404——用 404 而不是 403，避免探测任务是否存在。
func (s *Server) canAccessTask(r *http.Request, taskID int64) bool {
	v, ok := viewerFrom(r)
	if !ok || v.isOwner() {
		return true
	}
	task, err := s.m.pg.GetTask(taskID)
	if err != nil || task == nil {
		return false
	}
	card, _, ownerID, err := s.m.pg.TaskChallengeMeta(taskID)
	_ = card
	if err != nil {
		return false
	}
	owner := int64(1)
	if ownerID != nil && *ownerID > 0 {
		owner = *ownerID
	}
	if v.ID == owner {
		return true
	}
	if v.Role == db.RoleCoach {
		trainees, err := s.m.pg.ListCoachTrainees(v.ID)
		if err != nil {
			return false
		}
		for _, id := range trainees {
			if id == owner {
				return true
			}
		}
	}
	return false
}

// errTaskNotFound 是任务不可见时的统一回复（越权与不存在不区分）。
func errTaskNotFound(w http.ResponseWriter) {
	writeErr(w, 404, "任务不存在")
}

// ---------- 用户管理 API ----------

// GET /api/users
func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, _ := viewerFrom(r)
	list, err := pg.ListUsers()
	if err != nil {
		writeErr(w, 500, "读取用户失败: "+err.Error())
		return
	}
	// 非 owner 只能看到自己与被指派对象；coach 需要这份清单来渲染学员列表。
	if !v.isOwner() {
		allowed := map[int64]bool{v.ID: true}
		if v.Role == db.RoleCoach {
			if trainees, err := pg.ListCoachTrainees(v.ID); err == nil {
				for _, id := range trainees {
					allowed[id] = true
				}
			}
		}
		filtered := list[:0]
		for _, u := range list {
			if allowed[u.ID] {
				filtered = append(filtered, u)
			}
		}
		list = filtered
	}
	writeJSON(w, 200, map[string]any{"users": list})
}

type userReq struct {
	Username       string `json:"username"`
	DisplayName    string `json:"display_name"`
	Password       string `json:"password"`
	OldPassword    string `json:"old_password"`
	Role           string `json:"role"`
	Level          string `json:"level"`
	PreferredMode  string `json:"preferred_mode"`
	HintBudgetPref int    `json:"hint_budget_pref"`
	Disabled       *bool  `json:"disabled"`
}

// POST /api/users — owner 建号。
func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, _ := viewerFrom(r)
	if !v.isOwner() {
		writeErr(w, 403, "仅 owner 可创建用户")
		return
	}
	var req userReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" {
		writeErr(w, 400, "用户名不能为空")
		return
	}
	if req.Role == "" {
		req.Role = db.RoleTrainee
	}
	if !db.ValidRole(req.Role) {
		writeErr(w, 400, "角色无效")
		return
	}
	if req.Level == "" {
		req.Level = db.LevelBeginner
	}
	if !db.ValidLevel(req.Level) {
		writeErr(w, 400, "等级无效")
		return
	}
	if msg := validatePassword(req.Password); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	hash, err := bcryptHash(req.Password)
	if err != nil {
		writeErr(w, 500, "密码加密失败")
		return
	}
	display := req.DisplayName
	if strings.TrimSpace(display) == "" {
		display = req.Username
	}
	u, err := pg.CreateUser(db.User{
		Username: req.Username, DisplayName: display, PassHash: hash, Role: req.Role,
		Level: req.Level, PreferredMode: req.PreferredMode, HintBudgetPref: req.HintBudgetPref,
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"user": u})
}

// PATCH /api/users/{id}
func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, _ := viewerFrom(r)
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "用户 id 无效")
		return
	}
	// 非 owner 只能改自己的密码/显示名，不能改角色与等级。
	if !v.isOwner() && v.ID != id {
		writeErr(w, 403, "无权修改其他用户")
		return
	}
	var req userReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	patch := db.UserPatch{}
	if dn := strings.TrimSpace(req.DisplayName); dn != "" {
		patch.DisplayName = &dn
	}
	if pm := strings.TrimSpace(req.PreferredMode); pm != "" {
		patch.PreferredMode = &pm
	}
	if req.HintBudgetPref > 0 {
		patch.HintBudgetPref = &req.HintBudgetPref
	}
	if v.isOwner() {
		if req.Role != "" {
			if !db.ValidRole(req.Role) {
				writeErr(w, 400, "角色无效")
				return
			}
			// 最后一个启用的 owner 不允许降级，否则没人能再管理系统。
			if req.Role != db.RoleOwner {
				if err := s.guardLastOwner(id); err != nil {
					writeErr(w, 409, err.Error())
					return
				}
			}
			patch.Role = &req.Role
		}
		if req.Level != "" {
			if !db.ValidLevel(req.Level) {
				writeErr(w, 400, "等级无效")
				return
			}
			patch.Level = &req.Level
		}
		if req.Disabled != nil {
			if *req.Disabled {
				if err := s.guardLastOwner(id); err != nil {
					writeErr(w, 409, err.Error())
					return
				}
			}
			patch.Disabled = req.Disabled
		}
	}
	if req.Password != "" {
		// owner 重置他人密码无需旧密码；任何人修改自身密码必须验旧密码。
		if v.ID == id {
			if req.OldPassword == "" {
				writeErr(w, 403, "修改密码需要提供当前密码")
				return
			}
			target, err := pg.GetUser(id)
			if err != nil || target == nil || bcrypt.CompareHashAndPassword([]byte(target.PassHash), []byte(req.OldPassword)) != nil {
				writeErr(w, 403, "当前密码错误")
				return
			}
		} else if !v.isOwner() {
			writeErr(w, 403, "无权修改其他用户")
			return
		}
		if msg := validatePassword(req.Password); msg != "" {
			writeErr(w, 400, msg)
			return
		}
		hash, err := bcryptHash(req.Password)
		if err != nil {
			writeErr(w, 500, "密码加密失败")
			return
		}
		patch.PassHash = &hash
	}
	u, err := pg.UpdateUser(id, patch)
	if err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	if u == nil {
		writeErr(w, 404, "用户不存在")
		return
	}
	writeJSON(w, 200, map[string]any{"user": u})
}

// guardLastOwner 只阻止移除最后一个启用的 owner，其他目标不受 owner 数量限制。
func (s *Server) guardLastOwner(id int64) error {
	u, err := s.m.pg.GetUser(id)
	if err != nil {
		return err
	}
	if u == nil || u.Role != db.RoleOwner || u.Disabled {
		return nil
	}
	n, err := s.m.pg.CountOwners()
	if err != nil {
		return err
	}
	if n <= 1 {
		return errLastOwner
	}
	return nil
}

// ---------- coach 指派 API ----------

// GET /api/coach/assignments — coach 看自己的学员，owner 看全部。
func (s *Server) listCoachAssignments(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, _ := viewerFrom(r)
	out := []map[string]any{}
	var coaches []int64
	if v.isOwner() {
		users, err := pg.ListUsers()
		if err != nil {
			writeErr(w, 500, "读取用户失败: "+err.Error())
			return
		}
		for _, u := range users {
			if u.Role == db.RoleCoach {
				coaches = append(coaches, u.ID)
			}
		}
	} else if v.Role == db.RoleCoach {
		coaches = []int64{v.ID}
	}
	for _, cid := range coaches {
		trainees, err := pg.ListCoachTrainees(cid)
		if err != nil {
			writeErr(w, 500, "读取指派失败: "+err.Error())
			return
		}
		for _, tid := range trainees {
			out = append(out, map[string]any{"coach_id": cid, "trainee_id": tid})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return toInt64(out[i]["coach_id"]) < toInt64(out[j]["coach_id"])
	})
	writeJSON(w, 200, map[string]any{"assignments": out})
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	}
	return 0
}

// POST /api/coach/assignments — owner 指派 coach → trainee。
func (s *Server) createCoachAssignment(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, _ := viewerFrom(r)
	if !v.isOwner() {
		writeErr(w, 403, "仅 owner 可指派")
		return
	}
	var req struct {
		CoachID   int64 `json:"coach_id"`
		TraineeID int64 `json:"trainee_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	coach, err := pg.GetUser(req.CoachID)
	if err != nil || coach == nil {
		writeErr(w, 400, "教练不存在")
		return
	}
	if coach.Role != db.RoleCoach && coach.Role != db.RoleOwner {
		writeErr(w, 400, "该用户不是教练角色")
		return
	}
	trainee, err := pg.GetUser(req.TraineeID)
	if err != nil || trainee == nil {
		writeErr(w, 400, "学员不存在")
		return
	}
	if err := pg.AssignCoach(req.CoachID, req.TraineeID); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 201, map[string]any{"ok": true})
}

// DELETE /api/coach/assignments/{coach}/{trainee}
func (s *Server) deleteCoachAssignment(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	v, _ := viewerFrom(r)
	if !v.isOwner() {
		writeErr(w, 403, "仅 owner 可解除指派")
		return
	}
	coachID, ok1 := strconv.ParseInt(r.PathValue("coach"), 10, 64)
	traineeID, ok2 := strconv.ParseInt(r.PathValue("trainee"), 10, 64)
	if ok1 != nil || ok2 != nil {
		writeErr(w, 400, "id 无效")
		return
	}
	if err := pg.UnassignCoach(coachID, traineeID); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// registerCTFRoutes 注册 CTF 教学相关路由（计划书 §4 新增接口）。
func (s *Server) registerCTFRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth/me", s.authMe)

	mux.HandleFunc("GET /api/users", s.listUsers)
	mux.HandleFunc("POST /api/users", s.createUser)
	mux.HandleFunc("PATCH /api/users/{id}", s.updateUser)

	mux.HandleFunc("GET /api/coach/assignments", s.listCoachAssignments)
	mux.HandleFunc("POST /api/coach/assignments", s.createCoachAssignment)
	mux.HandleFunc("DELETE /api/coach/assignments/{coach}/{trainee}", s.deleteCoachAssignment)

	// 题目派发（容器网址 + 模式选择 + 引擎启动）。
	mux.HandleFunc("POST /api/tasks/{id}/start", s.startTask)

	// 题目元数据与 checkpoint（计划书 §7.1 / §5.3）。
	mux.HandleFunc("GET /api/tasks/{id}/checkpoints", s.listCheckpoints)
	mux.HandleFunc("POST /api/tasks/{id}/checkpoints", s.replaceCheckpoints)
	mux.HandleFunc("DELETE /api/tasks/{id}/checkpoints/{cp}", s.deleteCheckpoint)

	// 探针执行与历史（计划书 §7.3）。
	mux.HandleFunc("POST /api/tasks/{id}/probes/{probe}/run", s.runProbe)
	mux.HandleFunc("GET /api/tasks/{id}/probes", s.listProbeResults)

	// 附件管理（计划书 §7.2）。
	mux.HandleFunc("POST /api/tasks/{id}/files", s.uploadChallengeFile)
	mux.HandleFunc("GET /api/tasks/{id}/files", s.listChallengeFiles)
	mux.HandleFunc("GET /api/tasks/{id}/files/{fid}/download", s.downloadChallengeFile)
	mux.HandleFunc("DELETE /api/tasks/{id}/files/{fid}", s.deleteChallengeFile)

	// hint ladder 闸门（计划书 §6.2）。
	mux.HandleFunc("GET /api/tasks/{id}/hint-gate", s.getHintGate)
	mux.HandleFunc("POST /api/tasks/{id}/hint-gate/request", s.requestHint)
	mux.HandleFunc("POST /api/tasks/{id}/hints/generate", s.generateHint)

	// 评分与诊断（计划书 §7.4 / §7.5）。
	mux.HandleFunc("GET /api/tasks/{id}/score", s.taskScore)
	mux.HandleFunc("GET /api/tasks/{id}/diagnosis", s.taskDiagnosis)
	mux.HandleFunc("POST /api/tasks/{id}/diagnosis/review", s.taskDiagnosisReview)

	// writeup / 复盘报告 / 最短路径推导（计划书 §7.7 / D10）。
	mux.HandleFunc("GET /api/tasks/{id}/writeup", s.taskWriteup)
	mux.HandleFunc("GET /api/tasks/{id}/review-report", s.taskReviewReport)
	mux.HandleFunc("POST /api/tasks/{id}/shortest-path/derive", s.deriveShortestPath)

	// 题库导入与手工填表（计划书 §12.3 / E1）。
	mux.HandleFunc("POST /api/challenges/import/preview", s.previewChallengeImport)
	mux.HandleFunc("POST /api/challenges/import/commit", s.commitChallengeImport)
	mux.HandleFunc("GET /api/tasks/{id}/challenge-card", s.getChallengeCard)
	mux.HandleFunc("POST /api/tasks/{id}/challenge-card", s.setChallengeCard)

	// 知识节点与复习调度（计划书 §7.6）。
	mux.HandleFunc("GET /api/kb/nodes", s.listKBNodes)
	mux.HandleFunc("POST /api/kb/nodes", s.upsertKBNode)
	mux.HandleFunc("POST /api/kb/prereq", s.setKBPrereq)

	// 知识包提取、审阅与学习端读取（教学模式计划 §11）。
	mux.HandleFunc("POST /api/kb/packs/generate", s.generateKBPack)
	mux.HandleFunc("GET /api/kb/packs", s.listKBPacks)
	mux.HandleFunc("GET /api/kb/packs/{pack}", s.getKBPack)
	mux.HandleFunc("POST /api/kb/packs/{pack}/review", s.reviewKBPack)
	mux.HandleFunc("PATCH /api/kb/packs/{pack}", s.patchKBPack)
	mux.HandleFunc("GET /api/kb/graph", s.kbGraph)
	mux.HandleFunc("GET /api/kb/nodes/{id}", s.kbNodeDetail)
	mux.HandleFunc("GET /api/kb/search", s.kbSearch)
	mux.HandleFunc("POST /api/kb/export", s.exportKBPacks)
	mux.HandleFunc("GET /api/kb/export/zip", s.downloadKBExportZip)

	mux.HandleFunc("GET /api/review/due", s.listDueReviews)
	mux.HandleFunc("POST /api/review/{node}/result", s.submitReviewResult)
	mux.HandleFunc("GET /api/review/weakness", s.weaknessTop)

	// 选手进度与批量导出（计划书 E2 / E4）。
	mux.HandleFunc("GET /api/users/overview", s.usersOverview)
	mux.HandleFunc("GET /api/users/{id}/progress", s.userProgress)
	mux.HandleFunc("GET /api/tasks/{id}/review-report/export", s.exportReviewReport)
	mux.HandleFunc("POST /api/review/export/batch", s.exportReviewBatch)
	mux.HandleFunc("POST /api/review/remind", s.remindDueReviews)
	mux.HandleFunc("GET /api/review/recommend", s.recommendReview)
	mux.HandleFunc("POST /api/score/calibrate", s.calibrateWeights)
}
