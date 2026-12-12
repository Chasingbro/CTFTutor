package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Arena attempt 的网络通道持久层（Task 8）：access 下发的 SOCKS5 / WireGuard
// 每条 attempt 一行。凭据正文永不入库——SecretRef 是 attempt secrets 目录内的
// 裸文件名（SOCKS5 出口 URL 全文或 WireGuard 配置），正文只在运行期读取注入容器。
const (
	ArenaChannelSocks5    = "socks5"
	ArenaChannelWireGuard = "wireguard"
)

// ArenaChannel 是 arena_channels 的一行。
type ArenaChannel struct {
	ID              int64     `json:"id"`
	AttemptID       int64     `json:"attempt_id"`
	Kind            string    `json:"kind"`
	Endpoint        string    `json:"endpoint,omitempty"`
	SecretRef       string    `json:"-"`
	VPNConnectionID int64     `json:"vpn_connection_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

const arenaChannelCols = `id, attempt_id, kind, endpoint, secret_ref, COALESCE(vpn_connection_id,0), created_at`

func scanArenaChannel(row interface{ Scan(...any) error }) (ArenaChannel, error) {
	var c ArenaChannel
	err := row.Scan(&c.ID, &c.AttemptID, &c.Kind, &c.Endpoint, &c.SecretRef, &c.VPNConnectionID, &c.CreatedAt)
	return c, err
}

// UpsertArenaChannel 登记（或刷新）一条通道。同一 attempt 同一 kind 只有一行：
// 环境起停会重新下发端点，重复登记覆盖端点与文件引用，不新增行。
func (d *DB) UpsertArenaChannel(attemptID int64, kind, endpoint, secretRef string, vpnConnectionID int64) (ArenaChannel, error) {
	if attemptID <= 0 {
		return ArenaChannel{}, errors.New("arena channel: attempt_id 不能为空")
	}
	if kind != ArenaChannelSocks5 && kind != ArenaChannelWireGuard {
		return ArenaChannel{}, fmt.Errorf("arena channel: 不支持的通道类型 %q", kind)
	}
	if ref := strings.TrimSpace(secretRef); strings.ContainsAny(ref, "/\\") || strings.Contains(ref, "..") {
		return ArenaChannel{}, errors.New("arena channel: secret_ref 只能是 secrets 目录内的文件名")
	}
	row := d.QueryRow(`INSERT INTO arena_channels(attempt_id, kind, endpoint, secret_ref, vpn_connection_id)
VALUES ($1,$2,$3,$4,NULLIF($5,0))
ON CONFLICT (attempt_id, kind) DO UPDATE SET
    endpoint          = EXCLUDED.endpoint,
    secret_ref        = EXCLUDED.secret_ref,
    vpn_connection_id = EXCLUDED.vpn_connection_id
RETURNING `+arenaChannelCols,
		attemptID, kind, endpoint, secretRef, vpnConnectionID)
	return scanArenaChannel(row)
}

// ArenaChannels 列一个 attempt 登记的全部通道（close 收口与容器启动共用）。
func (d *DB) ArenaChannels(attemptID int64) ([]ArenaChannel, error) {
	rows, err := d.Query(`SELECT `+arenaChannelCols+` FROM arena_channels WHERE attempt_id=$1 ORDER BY id`, attemptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArenaChannel{}
	for rows.Next() {
		c, err := scanArenaChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteArenaChannel 删掉一条登记（收口成功后调用；幂等）。
func (d *DB) DeleteArenaChannel(id int64) error {
	_, err := d.Exec(`DELETE FROM arena_channels WHERE id=$1`, id)
	return err
}

// DeleteArenaChannels 删掉一个 attempt 的全部通道登记，返回删除行数。
// attempt 行删除时外键已 CASCADE，这里只服务显式收口。
func (d *DB) DeleteArenaChannels(attemptID int64) (int64, error) {
	res, err := d.Exec(`DELETE FROM arena_channels WHERE attempt_id=$1`, attemptID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ArenaChannelByKind 读一条指定类型的通道；未登记返回 sql.ErrNoRows。
func (d *DB) ArenaChannelByKind(attemptID int64, kind string) (ArenaChannel, error) {
	c, err := scanArenaChannel(d.QueryRow(`SELECT `+arenaChannelCols+` FROM arena_channels
WHERE attempt_id=$1 AND kind=$2`, attemptID, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}
