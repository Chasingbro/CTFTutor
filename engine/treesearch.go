package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// DefaultMaxBacktracks 是单分支最多允许的 Tree-Search 回溯次数，防止死循环。
const DefaultMaxBacktracks = 2

// ErrSnapshotNotFound 在恢复不存在的快照 ID 时返回。
var ErrSnapshotNotFound = errors.New("快照节点不存在")

// NodeStatus 表示搜索树中快照节点的状态。
type NodeStatus string

const (
	NodeActive      NodeStatus = "active"
	NodeDeadEnd     NodeStatus = "dead_end"
	NodeBacktracked NodeStatus = "backtracked"
	NodeSolved      NodeStatus = "solved"
)

// SnapshotNode 表示 Tree-Search 中的一个检查点状态节点。
type SnapshotNode struct {
	ID         string     `json:"id"`
	ParentID   string     `json:"parent_id,omitempty"`
	BranchID   string     `json:"branch_id"`
	Round      int        `json:"round"`
	Score      float64    `json:"score"`
	Summary    string     `json:"summary"`
	Status     NodeStatus `json:"status"`
	TriedPaths []string   `json:"tried_paths,omitempty"`
	Visits     int        `json:"visits"`
	CreatedAt  time.Time  `json:"created_at"`
	// Payload 存放分支自定义的状态快照（如 LLM 对话历史深拷贝），不序列化到前端。
	Payload any `json:"-"`
}

// TreeNodeView 是暴露给前端赛马面板的轻量节点视图。
type TreeNodeView struct {
	ID         string     `json:"id"`
	ParentID   string     `json:"parent_id,omitempty"`
	BranchID   string     `json:"branch_id"`
	Round      int        `json:"round"`
	Score      float64    `json:"score"`
	Summary    string     `json:"summary"`
	Status     NodeStatus `json:"status"`
	TriedPaths []string   `json:"tried_paths,omitempty"`
	Visits     int        `json:"visits"`
	CreatedAt  string     `json:"created_at"`
}

// SearchTree 实现 engine.StateSnapshotter，支持多分支快照记录、死胡同标记与高分节点回溯。
type SearchTree struct {
	mu              sync.RWMutex
	maxBacktracks   int
	seq             int
	nodes           map[string]*SnapshotNode
	order           []string
	branchHead      map[string]string
	branchSnaps     map[string]int
	branchBacktrack map[string]int
	lastRestoredID  string
}

// NewSearchTree 创建一个线程安全的轻量状态搜索树。
func NewSearchTree(maxBacktracks int) *SearchTree {
	if maxBacktracks <= 0 {
		maxBacktracks = DefaultMaxBacktracks
	}
	return &SearchTree{
		maxBacktracks:   maxBacktracks,
		nodes:           make(map[string]*SnapshotNode),
		branchHead:      make(map[string]string),
		branchSnaps:     make(map[string]int),
		branchBacktrack: make(map[string]int),
	}
}

// Snapshot 实现 engine.StateSnapshotter 接口，快速创建一个挂载在当前分支头部的快照节点。
func (t *SearchTree) Snapshot(ctx context.Context, branchID string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	t.mu.RLock()
	parentID := t.branchHead[branchID]
	round := t.branchSnaps[branchID] + 1
	t.mu.RUnlock()
	return t.SaveCheckpoint(branchID, parentID, round, 1.0, fmt.Sprintf("检查点 #%d", round), nil), nil
}

// Restore 实现 engine.StateSnapshotter 接口，校验目标快照存在并更新分支头部指针。
func (t *SearchTree) Restore(ctx context.Context, snapshotID string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	node, ok := t.nodes[snapshotID]
	if !ok {
		return fmt.Errorf("%w: %s", ErrSnapshotNotFound, snapshotID)
	}
	node.Visits++
	if node.Status == NodeActive {
		node.Status = NodeBacktracked
	}
	t.branchHead[node.BranchID] = node.ID
	t.lastRestoredID = node.ID
	return nil
}

// SaveCheckpoint 保存一个带分数、摘要与自定义状态载荷的检查点节点。
func (t *SearchTree) SaveCheckpoint(branchID, parentID string, round int, score float64, summary string, payload any) string {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.seq++
	id := fmt.Sprintf("snap-%d", t.seq)
	if parentID == "" {
		parentID = t.branchHead[branchID]
	}
	node := &SnapshotNode{
		ID:        id,
		ParentID:  parentID,
		BranchID:  branchID,
		Round:     round,
		Score:     score,
		Summary:   trimRunes(summary, 180),
		Status:    NodeActive,
		Visits:    1,
		CreatedAt: time.Now(),
		Payload:   payload,
	}
	t.nodes[id] = node
	t.order = append(t.order, id)
	t.branchHead[branchID] = id
	t.branchSnaps[branchID]++
	return id
}

// MarkDeadEnd 将指定节点标记为死胡同，并把失败原因回写到父节点的 TriedPaths 避免重蹈覆辙。
func (t *SearchTree) MarkDeadEnd(nodeID, reason string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	node, ok := t.nodes[nodeID]
	if !ok {
		return
	}
	node.Status = NodeDeadEnd
	reason = trimRunes(reason, 120)
	if reason != "" && node.ParentID != "" {
		if parent, ok := t.nodes[node.ParentID]; ok {
			parent.TriedPaths = append(parent.TriedPaths, reason)
		}
	}
}

// MarkSolved 标记命中 flag 的胜出节点。
func (t *SearchTree) MarkSolved(nodeID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if node, ok := t.nodes[nodeID]; ok {
		node.Status = NodeSolved
	}
}

// SelectBacktrackTarget 为指定分支挑选最佳历史回溯检查点：
// 1. 若该分支已达到 maxBacktracks 上限则返回 false；
// 2. 排除当前叶子死胡同节点，在同分支未耗尽的检查点中按 (Score / Visits) 选最高分节点；
// 3. 命中后递增回溯计数，更新节点状态为 backtracked 并返回节点副本。
func (t *SearchTree) SelectBacktrackTarget(branchID string) (*SnapshotNode, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.branchBacktrack[branchID] >= t.maxBacktracks {
		return nil, false
	}

	var best *SnapshotNode
	bestPriority := -1.0
	for _, id := range t.order {
		n := t.nodes[id]
		if n.BranchID != branchID {
			continue
		}
		if n.Status == NodeDeadEnd || n.Status == NodeSolved {
			continue
		}
		if n.Payload == nil && len(t.nodes) > 1 {
			// 允许无 payload 的纯接口快照参与，但优先有 payload 的检查点
		}
		visits := n.Visits
		if visits <= 0 {
			visits = 1
		}
		priority := n.Score / float64(visits)
		if n.Payload != nil {
			priority += 0.5
		}
		if best == nil || priority > bestPriority {
			best = n
			bestPriority = priority
		}
	}
	if best == nil {
		return nil, false
	}

	t.branchBacktrack[branchID]++
	best.Visits++
	best.Status = NodeBacktracked
	t.branchHead[branchID] = best.ID

	cp := *best
	cp.TriedPaths = append([]string(nil), best.TriedPaths...)
	return &cp, true
}

// LoadCheckpoint 读取指定快照节点的副本。
func (t *SearchTree) LoadCheckpoint(snapshotID string) (*SnapshotNode, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	n, ok := t.nodes[snapshotID]
	if !ok {
		return nil, false
	}
	cp := *n
	cp.TriedPaths = append([]string(nil), n.TriedPaths...)
	return &cp, true
}

// BranchStats 返回指定分支的快照数与回溯次数。
func (t *SearchTree) BranchStats(branchID string) (snapshots int, backtracks int) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.branchSnaps[branchID], t.branchBacktrack[branchID]
}

// TreeViews 返回供前端展示的扁平搜索树节点列表。
func (t *SearchTree) TreeViews() []TreeNodeView {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]TreeNodeView, 0, len(t.order))
	for _, id := range t.order {
		n := t.nodes[id]
		out = append(out, TreeNodeView{
			ID:         n.ID,
			ParentID:   n.ParentID,
			BranchID:   n.BranchID,
			Round:      n.Round,
			Score:      n.Score,
			Summary:    n.Summary,
			Status:     n.Status,
			TriedPaths: append([]string(nil), n.TriedPaths...),
			Visits:     n.Visits,
			CreatedAt:  n.CreatedAt.Format(time.RFC3339),
		})
	}
	return out
}
