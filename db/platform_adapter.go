package db

import (
	"fmt"
	"time"

	"github.com/Chasingbro/ctftutor/platform/spec"
)

// PlatformAdapter 是 platform_adapters 的一行。
type PlatformAdapter struct {
	ID            int64      `json:"id"`
	Key           string     `json:"key"`
	Label         string     `json:"label"`
	Kind          string     `json:"kind"`
	Provenance    string     `json:"provenance"`
	ConfigSource  string     `json:"config_source"` // preset | openapi | doc | prompt | sdk | manual
	AuthMode      string     `json:"auth_mode,omitempty"`
	Spec          []byte     `json:"-"`
	Capabilities  []string   `json:"capabilities"`
	Unsupported   []string   `json:"unsupported"`
	Status        string     `json:"status"`
	LastErrorCode string     `json:"last_error_code"`
	LastProbeAt   *time.Time `json:"last_probe_at"`
	CreatedBy     *int64     `json:"created_by"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// capabilities/unsupported 两列只为 SQL 侧可读性保留；读取一律从 spec 重新推导，
// 避免 TEXT[] 扫描的驱动差异造成两处真值。
const platformAdapterCols = `id,key,label,kind,provenance,spec,status,last_error_code,last_probe_at,created_by,created_at,updated_at`

func scanPlatformAdapter(row interface{ Scan(...any) error }) (PlatformAdapter, error) {
	var a PlatformAdapter
	err := row.Scan(&a.ID, &a.Key, &a.Label, &a.Kind, &a.Provenance, &a.Spec,
		&a.Status, &a.LastErrorCode, &a.LastProbeAt, &a.CreatedBy, &a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		return a, err
	}
	if sp, perr := spec.Parse(a.Spec); perr == nil {
		a.Capabilities = sp.CapabilitiesList()
		a.Unsupported = sp.Unsupported
		a.ConfigSource = sp.EffectiveConfigSource()
		a.AuthMode = sp.Auth.Mode
	}
	if a.ConfigSource == "" {
		if a.Kind == "preset" {
			a.ConfigSource = "preset"
		} else {
			a.ConfigSource = "manual"
		}
	}
	return a, nil
}

func (d *DB) PlatformAdapterByID(id int64) (PlatformAdapter, error) {
	return scanPlatformAdapter(d.QueryRow(`SELECT `+platformAdapterCols+` FROM platform_adapters WHERE id=$1`, id))
}

func (d *DB) PlatformAdapterByKey(key string) (PlatformAdapter, error) {
	return scanPlatformAdapter(d.QueryRow(`SELECT `+platformAdapterCols+` FROM platform_adapters WHERE key=$1`, key))
}

func (d *DB) ListPlatformAdapters() ([]PlatformAdapter, error) {
	rows, err := d.Query(`SELECT ` + platformAdapterCols + ` FROM platform_adapters ORDER BY kind, key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlatformAdapter{}
	for rows.Next() {
		a, err := scanPlatformAdapter(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SeedPlatformAdapters 幂等 upsert 预设：preset 行只读、每次启动用内嵌内容覆盖
// （status/last_* 保留），custom 行永不被 seed 触碰——靠的是 ON CONFLICT 的 WHERE。
func (d *DB) SeedPlatformAdapters(presets map[string][]byte) error {
	for key, raw := range presets {
		sp, err := spec.Parse(raw)
		if err != nil {
			return fmt.Errorf("预设 %s: %w", key, err)
		}
		if errs := sp.Validate(); len(errs) != 0 {
			return fmt.Errorf("预设 %s: %v", key, errs[0])
		}
		caps := sp.CapabilitiesList()
		if caps == nil {
			caps = []string{}
		}
		unsup := sp.Unsupported
		if unsup == nil {
			unsup = []string{}
		}
		if _, err := d.Exec(`INSERT INTO platform_adapters (key,label,kind,provenance,spec,capabilities,unsupported,status)
			VALUES ($1,$2,'preset',$3,$4::jsonb,$5,$6,'unverified')
			ON CONFLICT (key) DO UPDATE SET
			  label=EXCLUDED.label, provenance=EXCLUDED.provenance, spec=EXCLUDED.spec,
			  capabilities=EXCLUDED.capabilities, unsupported=EXCLUDED.unsupported, updated_at=now()
			WHERE platform_adapters.kind='preset'`,
			key, sp.Label, sp.Provenance, string(raw), caps, unsup); err != nil {
			return fmt.Errorf("预设 %s 写入失败: %w", key, err)
		}
	}
	return nil
}

func (d *DB) CreatePlatformAdapter(key, label, kind, provenance string, specJSON []byte, createdBy int64) (int64, error) {
	sp, err := spec.Parse(specJSON)
	if err != nil {
		return 0, err
	}
	if errs := sp.Validate(); len(errs) != 0 {
		return 0, errs[0]
	}
	caps := sp.CapabilitiesList()
	if caps == nil {
		caps = []string{}
	}
	unsup := sp.Unsupported
	if unsup == nil {
		unsup = []string{}
	}
	var id int64
	err = d.QueryRow(`INSERT INTO platform_adapters (key,label,kind,provenance,spec,capabilities,unsupported,created_by)
		VALUES ($1,$2,$3,$4,$5::jsonb,$6,$7,NULLIF($8,0)) RETURNING id`,
		key, label, kind, provenance, string(specJSON), caps, unsup, createdBy).Scan(&id)
	return id, err
}

func (d *DB) UpdatePlatformAdapter(id int64, label string, specJSON []byte) error {
	sp, err := spec.Parse(specJSON)
	if err != nil {
		return err
	}
	if errs := sp.Validate(); len(errs) != 0 {
		return errs[0]
	}
	caps := sp.CapabilitiesList()
	if caps == nil {
		caps = []string{}
	}
	unsup := sp.Unsupported
	if unsup == nil {
		unsup = []string{}
	}
	_, err = d.Exec(`UPDATE platform_adapters SET label=$2, spec=$3::jsonb, capabilities=$4, unsupported=$5, updated_at=now()
		WHERE id=$1 AND kind='custom'`, id, label, string(specJSON), caps, unsup)
	return err
}

func (d *DB) DeletePlatformAdapter(id int64) error {
	_, err := d.Exec(`DELETE FROM platform_adapters WHERE id=$1 AND kind='custom'`, id)
	return err
}

func (d *DB) SetPlatformAdapterProbe(id int64, ok bool, errCode string) error {
	status := "error"
	if ok {
		status = "ok"
	}
	_, err := d.Exec(`UPDATE platform_adapters SET status=$2, last_error_code=$3, last_probe_at=now()
		WHERE id=$1 AND status <> 'disabled'`, id, status, errCode)
	return err
}

func (d *DB) CountPlatformChallengesByAccount(accountID int64) (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM platform_challenges WHERE account_id=$1`, accountID).Scan(&n)
	return n, err
}

func (d *DB) DeletePlatformAccount(id int64) error {
	_, err := d.Exec(`DELETE FROM platform_accounts WHERE id=$1`, id)
	return err
}

func (d *DB) CountAccountsByAdapter(adapterID int64) (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM platform_accounts WHERE adapter_id=$1`, adapterID).Scan(&n)
	return n, err
}

// EnsurePlatformAdapterPresets 是启动期入口：读 embed → 校验 → upsert。
func (d *DB) EnsurePlatformAdapterPresets() error {
	files, err := spec.PresetFiles()
	if err != nil {
		return err
	}
	return d.SeedPlatformAdapters(files)
}
