package server

import (
	"database/sql"
	"errors"

	"github.com/Chasingbro/ctftutor/db"
)

// 远程 work control（计划 2026-11-23 U7 / KTD3）。把 planner 的 kill_work/steer_work
// 远程化到隔离 guest：经 U2 CollabService.SetWorkControl 写 control_seq/stop，guest
// 续租（renew_work）时收到指令并在下一工具边界执行；planner 不直接操作宿主 worker。
// 停止确认（ConfirmSlotStop）后才可换代重派，过期不等于已停止。

// RemoteWorkControl 绑定一次协作运行的不可变身份 (session/epoch) 与可选的规划租约守卫，
// 提供 planner 的 kill_work/steer_work 回调签名。
type RemoteWorkControl struct {
	pg        *db.DB
	collab    *CollabService
	sessionID int64
	epoch     int64
	guard     func(tx *sql.Tx) error
}

// NewRemoteWorkControl 构造远程 work control。
func NewRemoteWorkControl(pg *db.DB, collab *CollabService, sessionID, epoch int64) *RemoteWorkControl {
	return &RemoteWorkControl{pg: pg, collab: collab, sessionID: sessionID, epoch: epoch}
}

// NewGuardedRemoteWorkControl 构造绑定不可变规划租约守卫的远程 work control：每次
// Kill/Steer 在同一数据库事务中先校验发起 planner 的租约仍有效，防止失租/退役的旧
// planner 控制新代次或仍在运行的 guest slot。
func NewGuardedRemoteWorkControl(pg *db.DB, collab *CollabService, sessionID, epoch int64, guard func(tx *sql.Tx) error) *RemoteWorkControl {
	return &RemoteWorkControl{pg: pg, collab: collab, sessionID: sessionID, epoch: epoch, guard: guard}
}

// Kill 停止一个运行意图（planner kill_work 回调，func(intentID int64) error）。
// 无活跃领取时幂等返回 nil（意图已完成/未领取）。
func (r *RemoteWorkControl) Kill(intentID int64) error {
	if r.guard != nil {
		_, err := r.pg.SetWorkControlGuarded(r.sessionID, r.epoch, intentID, true, r.guard)
		return err
	}
	a, err := r.pg.ActiveAssignmentForIntent(r.sessionID, r.epoch, intentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = r.collab.SetWorkControl(r.sessionID, r.epoch, intentID, a.WorkerSlot, a.Generation, true)
	return err
}

// Steer 注入转向提示（planner steer_work 回调，func(intentID int64, msg string) error）：
// 写锚定意图的 steer fact（guest 经 work context 读取）+ bump control_seq 通知 guest。
func (r *RemoteWorkControl) Steer(intentID int64, msg string) error {
	if r.guard != nil {
		_, err := r.pg.SteerNoteAndControlGuarded(r.sessionID, r.epoch, intentID, msg, r.guard)
		return err
	}
	a, err := r.pg.ActiveAssignmentForIntent(r.sessionID, r.epoch, intentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := r.pg.SteerNote(r.sessionID, r.epoch, intentID, msg); err != nil {
		return err
	}
	_, err = r.collab.SetWorkControl(r.sessionID, r.epoch, intentID, a.WorkerSlot, a.Generation, false)
	return err
}