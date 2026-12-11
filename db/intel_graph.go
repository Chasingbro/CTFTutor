package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Intel-graph errors surfaced to HTTP/MCP callers for precise status mapping.
var (
	ErrIntelInvalidRef      = errors.New("引用的节点或资产不属于当前任务图")
	ErrIntelNodeNotFound    = errors.New("目标节点不存在")
	ErrIntelNodeImmutable   = errors.New("该类型或来源的节点不可修改")
	ErrIntelStateConflict   = errors.New("节点状态已被并发修改，请刷新后重试")
	ErrIntelInvalidArgument = errors.New("参数不合法")
)

// AddGuidanceRequest describes a human node-anchored guidance annotation.
type AddGuidanceRequest struct {
	Text          string
	TargetNodeIDs []int64
	Pinned        bool
	AuthorUserID  int64
}

// AddHumanFactRequest describes a human-authored confirmed intelligence fact.
type AddHumanFactRequest struct {
	Summary       string
	Detail        string
	ParentNodeIDs []int64
	AssetIDs      []int64
	Pinned        bool
	AuthorUserID  int64
}

// PatchIntelNodeRequest describes a guarded partial mutation on an editable node.
type PatchIntelNodeRequest struct {
	NodeID        int64
	ExpectedState string // 可选乐观锁；为空时仍检查节点存在与可编辑性
	State         string // 可选：fact/finding -> confirmed|dismissed|hypothesis；guidance -> active|archived
	DismissReason *string
	Pinned        *bool
	AuthorUserID  int64
}

func dedupPositiveIDs(ids []int64) []int64 {
	if len(ids) == 0 {
		return nil
	}
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// verifySameExplorationNodes checks inside tx that every id belongs to expID and
// satisfies the optional kind filter. Any missing or cross-graph id fails the tx.
func verifySameExplorationNodes(tx *sql.Tx, expID int64, ids []int64, disallowDigest bool) error {
	for _, id := range ids {
		var kind string
		err := tx.QueryRow(`SELECT kind FROM exploration_nodes WHERE id=$1 AND exploration_id=$2`, id, expID).Scan(&kind)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: node #%d", ErrIntelInvalidRef, id)
		}
		if err != nil {
			return err
		}
		if disallowDigest && kind == KindDigest {
			return fmt.Errorf("%w: 不能锚定到折叠摘要节点 #%d", ErrIntelInvalidArgument, id)
		}
	}
	return nil
}

func verifyAssetsExist(tx *sql.Tx, assetIDs []int64) error {
	for _, aid := range assetIDs {
		var exists int
		err := tx.QueryRow(`SELECT 1 FROM assets WHERE id=$1`, aid).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: asset #%d", ErrIntelInvalidRef, aid)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func scanIntelNodeTx(tx *sql.Tx, expID, nodeID int64) (*Node, error) {
	var n Node
	var raw string
	var orig, own, br, dr sql.NullString
	err := tx.QueryRow(`
		SELECT id, kind, payload, priority, state, origin, owner, blocked_reason, delete_reason, created_at
		FROM exploration_nodes
		WHERE id=$1 AND exploration_id=$2`, nodeID, expID).Scan(
		&n.ID, &n.Kind, &raw, &n.Priority, &n.State, &orig, &own, &br, &dr, &n.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrIntelNodeNotFound
	}
	if err != nil {
		return nil, err
	}
	n.Payload = json.RawMessage(raw)
	n.Origin = orig.String
	n.Owner = own.String
	n.BlockedReason = br.String
	n.DeleteReason = dr.String
	return &n, nil
}

// AddGuidanceAtomic atomically validates all target_node_ids belong to this
// exploration, inserts a kind='guidance' node (state='active', origin='human'),
// and writes guides edges. Any invalid reference rolls back the whole tx.
func (s *ExplorationStore) AddGuidanceAtomic(req AddGuidanceRequest) (*Node, []Edge, error) {
	text := strings.TrimSpace(utf8Clean(req.Text))
	if text == "" {
		return nil, nil, fmt.Errorf("%w: 批注内容不能为空", ErrIntelInvalidArgument)
	}
	if len(text) > 2000 {
		return nil, nil, fmt.Errorf("%w: 批注内容不能超过 2000 字符", ErrIntelInvalidArgument)
	}
	targets := dedupPositiveIDs(req.TargetNodeIDs)
	if len(targets) != len(req.TargetNodeIDs) {
		for _, id := range req.TargetNodeIDs {
			if id <= 0 {
				return nil, nil, fmt.Errorf("%w: 目标节点 ID 必须为正整数", ErrIntelInvalidArgument)
			}
		}
	}
	payload := map[string]any{
		"text":           text,
		"pinned":         req.Pinned,
		"author_user_id": req.AuthorUserID,
	}
	raw, _ := json.Marshal(payload)
	raw = jsonbClean(raw)

	var node *Node
	var edges []Edge
	err := s.withGuardedTx(func(tx *sql.Tx) error {
		if err := verifySameExplorationNodes(tx, s.expID, targets, true); err != nil {
			return err
		}
		var id int64
		if err := tx.QueryRow(`
			INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
			VALUES ($1, $2, $3, $4, $5, 'human') RETURNING id`,
			s.expID, KindGuidance, string(raw), boolPriority(req.Pinned), StateGuidanceActive,
		).Scan(&id); err != nil {
			return err
		}
		for _, tid := range targets {
			if _, err := tx.Exec(`
				INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING`,
				s.expID, id, RelGuides, tid,
			); err != nil {
				return err
			}
			edges = append(edges, Edge{From: id, Rel: RelGuides, To: tid})
		}
		var err error
		node, err = scanIntelNodeTx(tx, s.expID, id)
		return err
	})
	return node, edges, err
}

func boolPriority(pinned bool) int {
	if pinned {
		return 100
	}
	return 0
}

// AddHumanFactAtomic atomically validates parent_node_ids (same exploration) and
// asset_ids, inserts a kind='fact' (state='confirmed', origin='human') node,
// links derived_from edges, and records asset anchors.
func (s *ExplorationStore) AddHumanFactAtomic(req AddHumanFactRequest) (*Node, []Edge, error) {
	summary := strings.TrimSpace(utf8Clean(req.Summary))
	if summary == "" {
		return nil, nil, fmt.Errorf("%w: 线索摘要不能为空", ErrIntelInvalidArgument)
	}
	if len(summary) > 400 {
		return nil, nil, fmt.Errorf("%w: 线索摘要不能超过 400 字符", ErrIntelInvalidArgument)
	}
	detail := strings.TrimSpace(utf8Clean(req.Detail))
	if len(detail) > 2000 {
		return nil, nil, fmt.Errorf("%w: 线索详情不能超过 2000 字符", ErrIntelInvalidArgument)
	}
	for _, id := range req.ParentNodeIDs {
		if id <= 0 {
			return nil, nil, fmt.Errorf("%w: 父节点 ID 必须为正整数", ErrIntelInvalidArgument)
		}
	}
	for _, aid := range req.AssetIDs {
		if aid <= 0 {
			return nil, nil, fmt.Errorf("%w: 资产 ID 必须为正整数", ErrIntelInvalidArgument)
		}
	}
	parents := dedupPositiveIDs(req.ParentNodeIDs)
	assets := dedupPositiveIDs(req.AssetIDs)

	payload := map[string]any{
		"summary":        summary,
		"pinned":         req.Pinned,
		"author_user_id": req.AuthorUserID,
	}
	if detail != "" {
		payload["detail"] = detail
	}
	raw, _ := json.Marshal(payload)
	raw = jsonbClean(raw)

	var node *Node
	var edges []Edge
	err := s.withGuardedTx(func(tx *sql.Tx) error {
		if err := verifySameExplorationNodes(tx, s.expID, parents, true); err != nil {
			return err
		}
		if err := verifyAssetsExist(tx, assets); err != nil {
			return err
		}
		// 若未显式传父节点，默认挂到本图 origin fact（若存在）形成连通链。
		if len(parents) == 0 {
			var originID int64
			err := tx.QueryRow(`SELECT id FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact' AND state='origin' ORDER BY id LIMIT 1`, s.expID).Scan(&originID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if originID > 0 {
				parents = []int64{originID}
			}
		}
		var id int64
		if err := tx.QueryRow(`
			INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
			VALUES ($1, $2, $3, $4, $5, 'human') RETURNING id`,
			s.expID, KindFact, string(raw), boolPriority(req.Pinned), StateFactConfirmed,
		).Scan(&id); err != nil {
			return err
		}
		for _, pid := range parents {
			if _, err := tx.Exec(`
				INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING`,
				s.expID, pid, RelDerivedFrom, id,
			); err != nil {
				return err
			}
			edges = append(edges, Edge{From: pid, Rel: RelDerivedFrom, To: id})
		}
		for _, aid := range assets {
			if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, aid); err != nil {
				return err
			}
		}
		var err error
		node, err = scanIntelNodeTx(tx, s.expID, id)
		return err
	})
	return node, edges, err
}

// PatchIntelNodeAtomic updates an editable intel node with strict kind/origin
// guardrails, optimistic expected_state check, and atomic payload merge.
// Never touches blocked_reason; forbids mutating begin/origin/probe/intent/goal/digest.
func (s *ExplorationStore) PatchIntelNodeAtomic(req PatchIntelNodeRequest) (*Node, error) {
	if req.NodeID <= 0 {
		return nil, fmt.Errorf("%w: node_id 无效", ErrIntelInvalidArgument)
	}
	var updated *Node
	err := s.withGuardedTx(func(tx *sql.Tx) error {
		var kind, curState, rawPayload string
		var origin sql.NullString
		err := tx.QueryRow(`
			SELECT kind, state, origin, payload
			FROM exploration_nodes
			WHERE id=$1 AND exploration_id=$2
			FOR UPDATE`, req.NodeID, s.expID,
		).Scan(&kind, &curState, &origin, &rawPayload)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrIntelNodeNotFound
		}
		if err != nil {
			return err
		}
		// 严格白名单：禁止通用 PATCH 触碰根节点、探针裁决事实、intent、goal、digest、hint。
		if origin.String == "probe" {
			return fmt.Errorf("%w: 探针裁决节点只读", ErrIntelNodeImmutable)
		}
		switch kind {
		case KindFact:
			if curState == StateOrigin {
				return fmt.Errorf("%w: 任务根节点只读", ErrIntelNodeImmutable)
			}
		case KindFinding, KindGuidance:
		default:
			return fmt.Errorf("%w: %s 节点不支持通用修改", ErrIntelNodeImmutable, kind)
		}
		if req.ExpectedState != "" && curState != req.ExpectedState {
			return fmt.Errorf("%w: 期望 %s，当前为 %s", ErrIntelStateConflict, req.ExpectedState, curState)
		}

		nextState := curState
		if req.State != "" {
			if !validIntelStateTransition(kind, req.State) {
				return fmt.Errorf("%w: %s 不允许状态 %s", ErrIntelInvalidArgument, kind, req.State)
			}
			nextState = req.State
		}

		payload := map[string]any{}
		if rawPayload != "" {
			_ = json.Unmarshal([]byte(rawPayload), &payload)
		}
		if req.Pinned != nil {
			payload["pinned"] = *req.Pinned
		}
		if req.DismissReason != nil {
			reason := strings.TrimSpace(utf8Clean(*req.DismissReason))
			if len(reason) > 500 {
				return fmt.Errorf("%w: 证伪原因不能超过 500 字符", ErrIntelInvalidArgument)
			}
			if reason != "" {
				payload["dismiss_reason"] = reason
			} else {
				delete(payload, "dismiss_reason")
			}
		} else if nextState == StateFactConfirmed {
			delete(payload, "dismiss_reason")
		}
		if req.AuthorUserID > 0 {
			payload["last_editor_user_id"] = req.AuthorUserID
		}
		newRaw, _ := json.Marshal(payload)
		newRaw = jsonbClean(newRaw)

		res, err := tx.Exec(`
			UPDATE exploration_nodes
			SET state=$1, payload=$2, content_version=content_version+1
			WHERE id=$3 AND exploration_id=$4 AND state=$5`,
			nextState, string(newRaw), req.NodeID, s.expID, curState,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrIntelStateConflict
		}
		updated, err = scanIntelNodeTx(tx, s.expID, req.NodeID)
		return err
	})
	return updated, err
}

func validIntelStateTransition(kind, state string) bool {
	switch kind {
	case KindFact:
		return state == StateFactConfirmed || state == StateFactDismissed || state == StateFactHypothesis
	case KindFinding:
		return state == StateFactConfirmed || state == StateFactDismissed
	case KindGuidance:
		return state == StateGuidanceActive || state == StateGuidanceArchived
	default:
		return false
	}
}

// AdoptGuidanceWithIntent atomically CAS-transitions a guidance node from active
// to adopted and creates the derived intent + derived_from edge in one tx.
func (s *ExplorationStore) AdoptGuidanceWithIntent(guidanceID int64, intentPayload map[string]any, priority int, anchors, extraParents []int64, origin string) (int64, error) {
	if guidanceID <= 0 {
		return 0, fmt.Errorf("%w: guidance_id 无效", ErrIntelInvalidArgument)
	}
	if origin == "" {
		origin = "planner"
	}
	raw, _ := json.Marshal(intentPayload)
	raw = jsonbClean(raw)
	parents := dedupPositiveIDs(extraParents)

	var intentID int64
	err := s.withGuardedTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`
			UPDATE exploration_nodes
			SET state=$1, content_version=content_version+1
			WHERE id=$2 AND exploration_id=$3 AND kind=$4 AND state=$5`,
			StateGuidanceAdopted, guidanceID, s.expID, KindGuidance, StateGuidanceActive,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return ErrIntelStateConflict
		}
		if err := verifySameExplorationNodes(tx, s.expID, parents, false); err != nil {
			return err
		}
		if err := tx.QueryRow(`
			INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
			VALUES ($1, $2, $3, $4, 'open', $5) RETURNING id`,
			s.expID, KindIntent, string(raw), priority, origin,
		).Scan(&intentID); err != nil {
			return err
		}
		for _, a := range dedupPositiveIDs(anchors) {
			if _, err := tx.Exec(`INSERT INTO exploration_anchors(node_id, asset_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, intentID, a); err != nil {
				return err
			}
		}
		allParents := append([]int64{guidanceID}, parents...)
		for _, pid := range dedupPositiveIDs(allParents) {
			if _, err := tx.Exec(`
				INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING`,
				s.expID, pid, RelDerivedFrom, intentID,
			); err != nil {
				return err
			}
		}
		return nil
	})
	return intentID, err
}

// IntelNodeBrief is a compact, budget-safe projection of an exploration node.
type IntelNodeBrief struct {
	ID            int64   `json:"id"`
	Kind          string  `json:"kind"`
	State         string  `json:"state"`
	Origin        string  `json:"origin,omitempty"`
	Summary       string  `json:"summary"`
	DismissReason string  `json:"dismiss_reason,omitempty"`
	Pinned        bool    `json:"pinned,omitempty"`
	TargetNodeIDs []int64 `json:"target_node_ids,omitempty"`
	AdoptedByIDs  []int64 `json:"adopted_by_ids,omitempty"`
	UpdatedAt     string  `json:"updated_at,omitempty"`
}

// IntelGraphSummaryResult is returned to planner/worker/CLI read tools.
type IntelGraphSummaryResult struct {
	ActiveGuidance []IntelNodeBrief `json:"active_guidance"`
	PinnedFocus    []IntelNodeBrief `json:"pinned_focus"`
	ActiveFacts    []IntelNodeBrief `json:"active_facts"`
	Findings       []IntelNodeBrief `json:"findings"`
	DeadEnds       []IntelNodeBrief `json:"dead_ends"`
	ActiveDigests  []IntelNodeBrief `json:"active_digests,omitempty"`
	Truncated      bool             `json:"truncated"`
}

func nodePayloadMap(raw json.RawMessage) map[string]any {
	m := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

func nodeSummaryText(kind string, m map[string]any) string {
	for _, k := range []string{"summary", "text", "title", "direction", "goal", "detail"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			s := strings.TrimSpace(v)
			if len([]rune(s)) > 240 {
				s = string([]rune(s)[:240]) + "…"
			}
			return s
		}
	}
	return kind
}

func nodePinned(m map[string]any) bool {
	b, _ := m["pinned"].(bool)
	return b
}

func nodeDismissReason(m map[string]any) string {
	s, _ := m["dismiss_reason"].(string)
	return strings.TrimSpace(s)
}

// IntelGraphSummary builds a bounded, state-aware summary of this exploration.
// If focusNodeID > 0, restricts active_facts/dead_ends to the 2-hop neighborhood
// while always keeping active_guidance and pinned_focus visible.
func (s *ExplorationStore) IntelGraphSummary(focusNodeID int64, maxNodes int) (*IntelGraphSummaryResult, error) {
	if maxNodes <= 0 || maxNodes > 500 {
		maxNodes = 200
	}
	nodes, err := s.Nodes(maxNodes + 1)
	if err != nil {
		return nil, err
	}
	truncated := false
	if len(nodes) > maxNodes {
		truncated = true
		nodes = nodes[:maxNodes]
	}
	edges, err := s.Edges(maxNodes * 4)
	if err != nil {
		return nil, err
	}

	guidesTargets := map[int64][]int64{}
	adoptedBy := map[int64][]int64{}
	adj := map[int64][]int64{}
	for _, e := range edges {
		adj[e.From] = append(adj[e.From], e.To)
		adj[e.To] = append(adj[e.To], e.From)
		if e.Rel == RelGuides {
			guidesTargets[e.From] = append(guidesTargets[e.From], e.To)
		}
		if e.Rel == RelDerivedFrom {
			adoptedBy[e.From] = append(adoptedBy[e.From], e.To)
		}
	}

	var inFocus map[int64]bool
	if focusNodeID > 0 {
		inFocus = map[int64]bool{focusNodeID: true}
		frontier := []int64{focusNodeID}
		for hop := 0; hop < 2; hop++ {
			var next []int64
			for _, cur := range frontier {
				for _, nb := range adj[cur] {
					if !inFocus[nb] {
						inFocus[nb] = true
						next = append(next, nb)
					}
				}
			}
			frontier = next
		}
	}

	out := &IntelGraphSummaryResult{
		ActiveGuidance: []IntelNodeBrief{},
		PinnedFocus:    []IntelNodeBrief{},
		ActiveFacts:    []IntelNodeBrief{},
		Findings:       []IntelNodeBrief{},
		DeadEnds:       []IntelNodeBrief{},
		Truncated:      truncated,
	}

	for _, n := range nodes {
		m := nodePayloadMap(n.Payload)
		pinned := nodePinned(m)
		brief := IntelNodeBrief{
			ID:            n.ID,
			Kind:          n.Kind,
			State:         n.State,
			Origin:        n.Origin,
			Summary:       nodeSummaryText(n.Kind, m),
			DismissReason: nodeDismissReason(m),
			Pinned:        pinned,
			UpdatedAt:     n.CreatedAt.UTC().Format(time.RFC3339),
		}
		if n.Kind == KindGuidance {
			brief.TargetNodeIDs = guidesTargets[n.ID]
			brief.AdoptedByIDs = adoptedBy[n.ID]
			if n.State == StateGuidanceActive {
				out.ActiveGuidance = append(out.ActiveGuidance, brief)
			}
			if pinned && n.State != StateGuidanceArchived {
				out.PinnedFocus = append(out.PinnedFocus, brief)
			}
			continue
		}
		if pinned && n.State != StateFactDismissed {
			out.PinnedFocus = append(out.PinnedFocus, brief)
		}
		if inFocus != nil && !inFocus[n.ID] {
			continue
		}
		switch n.Kind {
		case KindFact:
			if n.State == StateFactDismissed {
				out.DeadEnds = append(out.DeadEnds, brief)
			} else if n.State != StateOrigin {
				out.ActiveFacts = append(out.ActiveFacts, brief)
			}
		case KindFinding:
			if n.State == StateFactDismissed {
				out.DeadEnds = append(out.DeadEnds, brief)
			} else {
				out.Findings = append(out.Findings, brief)
			}
		case KindDigest:
			if n.State == StateDigestActive {
				out.ActiveDigests = append(out.ActiveDigests, brief)
			}
		}
	}
	return out, nil
}

// ActiveGuidanceForNodes returns active guidance nodes anchored via guides edges
// to any node in targetIDs (or unanchored global guidance when includeGlobal=true).
func (s *ExplorationStore) ActiveGuidanceForNodes(targetIDs []int64, includeGlobal bool) ([]IntelNodeBrief, error) {
	nodes, err := s.Nodes(500)
	if err != nil {
		return nil, err
	}
	edges, err := s.Edges(2000)
	if err != nil {
		return nil, err
	}
	targetSet := map[int64]bool{}
	for _, id := range targetIDs {
		if id > 0 {
			targetSet[id] = true
		}
	}
	guidesTargets := map[int64][]int64{}
	for _, e := range edges {
		if e.Rel == RelGuides {
			guidesTargets[e.From] = append(guidesTargets[e.From], e.To)
		}
	}
	var out []IntelNodeBrief
	for _, n := range nodes {
		if n.Kind != KindGuidance || n.State != StateGuidanceActive {
			continue
		}
		tgts := guidesTargets[n.ID]
		matched := includeGlobal && len(tgts) == 0
		for _, tid := range tgts {
			if targetSet[tid] {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		m := nodePayloadMap(n.Payload)
		out = append(out, IntelNodeBrief{
			ID:            n.ID,
			Kind:          n.Kind,
			State:         n.State,
			Origin:        n.Origin,
			Summary:       nodeSummaryText(n.Kind, m),
			Pinned:        nodePinned(m),
			TargetNodeIDs: tgts,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// ---------- Cross-challenge Reusable KB (strict published-only projections) ----------

// SharedKBNode is a strict cross-challenge safe projection of kb_nodes.
type SharedKBNode struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Category string       `json:"category"`
	Kind     string       `json:"kind"`
	Material []KBMaterial `json:"material,omitempty"`
}

// SharedKBStep is a strict cross-challenge safe projection of kb_steps
// (never returns evidence, activity_ids, raw logs, or prediction).
type SharedKBStep struct {
	Title       string `json:"title"`
	Observation string `json:"observation,omitempty"`
	Hypothesis  string `json:"hypothesis,omitempty"`
	Action      string `json:"action,omitempty"`
}

// SharedKBEdge is a published edge whose both endpoints are published.
type SharedKBEdge struct {
	SrcID      string `json:"src_id"`
	DstID      string `json:"dst_id"`
	Kind       string `json:"kind"`
	OtherName  string `json:"other_name"`
	OtherCat   string `json:"other_category"`
}

// KBSearchResult is returned by SearchPublishedKB.
type KBSearchResult struct {
	Nodes []SharedKBNode `json:"nodes"`
	Steps []SharedKBStep `json:"steps"`
}

// KBNeighborsResult is returned by PublishedKBNeighbors.
type KBNeighborsResult struct {
	Node  *SharedKBNode  `json:"node"`
	Edges []SharedKBEdge `json:"edges"`
}

// SearchPublishedKB searches strictly published kb_nodes and steps under
// published kb_packs. Never exempts seed status; returns only allowlisted fields.
func (d *DB) SearchPublishedKB(category, query string, limit int) (*KBSearchResult, error) {
	if limit <= 0 || limit > 10 {
		limit = 6
	}
	category = strings.TrimSpace(category)
	query = strings.TrimSpace(query)

	// 1. Strictly published kb_nodes.
	q := `SELECT id, name, category, kind, material FROM kb_nodes WHERE status='published'`
	args := []any{}
	idx := 1
	if category != "" {
		q += fmt.Sprintf(` AND category=$%d`, idx)
		args = append(args, category)
		idx++
	}
	if query != "" {
		like := "%" + query + "%"
		q += fmt.Sprintf(` AND (name ILIKE $%d OR id ILIKE $%d OR material::text ILIKE $%d
			OR EXISTS (SELECT 1 FROM unnest(aliases) al WHERE al ILIKE $%d))`, idx, idx, idx, idx)
		args = append(args, like)
		idx++
	}
	// 排序优先级：concept/technique/tool 这类精编知识排在 heuristic 原子（长尾）之前，
	// 避免导入大量原子后稀释首屏——同一关键词下先给用户精选卡，再给长尾启发式。
	// 同优先级再按 id 稳定排序。
	q += fmt.Sprintf(` ORDER BY CASE kind WHEN 'concept' THEN 0 WHEN 'technique' THEN 1 WHEN 'tool' THEN 2 ELSE 3 END, id LIMIT $%d`, idx)
	args = append(args, limit)

	rows, err := d.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := &KBSearchResult{
		Nodes: []SharedKBNode{},
		Steps: []SharedKBStep{},
	}
	for rows.Next() {
		var n SharedKBNode
		var rawMat []byte
		if err := rows.Scan(&n.ID, &n.Name, &n.Category, &n.Kind, &rawMat); err != nil {
			return nil, err
		}
		var mats []KBMaterial
		_ = json.Unmarshal(rawMat, &mats)
		if len(mats) > 3 {
			mats = mats[:3]
		}
		n.Material = mats
		res.Nodes = append(res.Nodes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 2. Strictly published kb_packs -> allowlisted kb_steps columns only.
	if query != "" {
		like := "%" + query + "%"
		srows, err := d.Query(`
			SELECT s.title, s.observation, s.hypothesis, s.action
			FROM kb_steps s
			JOIN kb_packs p ON p.id = s.pack_id
			WHERE p.status = 'published'
			  AND (s.title ILIKE $1 OR s.observation ILIKE $1 OR s.hypothesis ILIKE $1 OR s.action ILIKE $1)
			ORDER BY s.is_key_step DESC, s.id DESC
			LIMIT $2`, like, limit)
		if err != nil {
			return nil, err
		}
		defer srows.Close()
		for srows.Next() {
			var st SharedKBStep
			if err := srows.Scan(&st.Title, &st.Observation, &st.Hypothesis, &st.Action); err != nil {
				return nil, err
			}
			res.Steps = append(res.Steps, st)
		}
		if err := srows.Err(); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// PublishedKBNeighbors returns a published kb_node and its 1-hop neighbors where
// the center node, the edge, AND the opposite endpoint are all status='published'.
func (d *DB) PublishedKBNeighbors(nodeID string) (*KBNeighborsResult, error) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return nil, fmt.Errorf("%w: node_id 不能为空", ErrIntelInvalidArgument)
	}
	var center SharedKBNode
	var rawMat []byte
	err := d.QueryRow(`SELECT id, name, category, material FROM kb_nodes WHERE id=$1 AND status='published'`, nodeID).
		Scan(&center.ID, &center.Name, &center.Category, &rawMat)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rawMat, &center.Material)

	rows, err := d.Query(`
		SELECT e.src_id, e.dst_id, e.kind, other.name, other.category
		FROM kb_edges e
		JOIN kb_nodes other ON other.id = CASE WHEN e.src_id = $1 THEN e.dst_id ELSE e.src_id END
		WHERE (e.src_id = $1 OR e.dst_id = $1)
		  AND e.status = 'published'
		  AND other.status = 'published'
		ORDER BY e.id
		LIMIT 30`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	edges := []SharedKBEdge{}
	for rows.Next() {
		var ed SharedKBEdge
		if err := rows.Scan(&ed.SrcID, &ed.DstID, &ed.Kind, &ed.OtherName, &ed.OtherCat); err != nil {
			return nil, err
		}
		edges = append(edges, ed)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &KBNeighborsResult{Node: &center, Edges: edges}, nil
}
