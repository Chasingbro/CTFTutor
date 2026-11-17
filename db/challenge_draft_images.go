package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

// 草稿图片的读写全部带 owner 校验：越权与不存在一律 ErrDraftNotFound /
// ErrDraftImageNotFound，不泄漏他人草稿与图片的存在性。已建题（committed_at
// 非空）的草稿不再接受增删图片。

var ErrDraftImageNotFound = errors.New("challenge draft image not found")

// DraftImage 是 challenge_draft_images 的一行。StoredPath 是相对
// dataDir/challenge-drafts 的路径，只给服务端定位文件用，绝不出现在 API 响应里。
type DraftImage struct {
	ID         string    `json:"id"`
	DraftID    string    `json:"draft_id"`
	Mime       string    `json:"mime"`
	SizeBytes  int64     `json:"size_bytes"`
	Width      int       `json:"width"`
	Height     int       `json:"height"`
	StoredPath string    `json:"-"`
	CreatedAt  time.Time `json:"created_at"`
}

const draftImageColumns = `id,draft_id,mime,size_bytes,width,height,stored_path,created_at`

// NewDraftImageID 生成 16 字节随机 hex 主键，与文件名同源，客户端无法指定路径。
func NewDraftImageID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// AddDraftImage 用 INSERT ... SELECT 把归属与「未建题」校验交给数据库：他人的、
// 不存在的或已建题的草稿插入 0 行。
func (d *DB) AddDraftImage(ownerID int64, draftID string, rec DraftImage) error {
	var id string
	err := d.QueryRow(`INSERT INTO challenge_draft_images(id, draft_id, mime, size_bytes, width, height, stored_path)
		SELECT $1,$2,$3,$4,$5,$6,$7
		WHERE EXISTS (SELECT 1 FROM challenge_drafts WHERE id=$2 AND owner_id=$8 AND committed_at IS NULL)
		RETURNING id`, rec.ID, draftID, rec.Mime, rec.SizeBytes, rec.Width, rec.Height, rec.StoredPath, ownerID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return d.draftImageWriteMiss(draftID, ownerID)
	}
	return err
}

// draftImageWriteMiss 区分「草稿不存在（含他人草稿）」与「草稿已建题」。
func (d *DB) draftImageWriteMiss(draftID string, ownerID int64) error {
	cur, err := d.ChallengeDraftForOwner(draftID, ownerID)
	if err != nil {
		return err
	}
	if cur.CommittedAt != nil {
		return ErrDraftCommitted
	}
	return ErrDraftNotFound
}

// ListDraftImages 先单独校验草稿归属，再按上传顺序返回图片元数据。
func (d *DB) ListDraftImages(draftID string, ownerID int64) ([]DraftImage, error) {
	var one int
	if err := d.QueryRow(`SELECT 1 FROM challenge_drafts WHERE id=$1 AND owner_id=$2`,
		draftID, ownerID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDraftNotFound
		}
		return nil, err
	}
	rows, err := d.Query(`SELECT `+draftImageColumns+`
		FROM challenge_draft_images WHERE draft_id=$1 ORDER BY created_at, id`, draftID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DraftImage{}
	for rows.Next() {
		var img DraftImage
		if err := rows.Scan(&img.ID, &img.DraftID, &img.Mime, &img.SizeBytes, &img.Width, &img.Height,
			&img.StoredPath, &img.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, img)
	}
	return out, rows.Err()
}

// DraftImageForOwner 只回当前用户草稿下的图片；他人图片与不存在同样是
// ErrDraftImageNotFound。
func (d *DB) DraftImageForOwner(draftID, imageID string, ownerID int64) (DraftImage, error) {
	var img DraftImage
	err := d.QueryRow(`SELECT i.id,i.draft_id,i.mime,i.size_bytes,i.width,i.height,i.stored_path,i.created_at
		FROM challenge_draft_images i JOIN challenge_drafts d ON d.id=i.draft_id
		WHERE i.id=$1 AND i.draft_id=$2 AND d.owner_id=$3`, imageID, draftID, ownerID).
		Scan(&img.ID, &img.DraftID, &img.Mime, &img.SizeBytes, &img.Width, &img.Height, &img.StoredPath, &img.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return DraftImage{}, ErrDraftImageNotFound
	}
	return img, err
}

// DeleteDraftImage 删除一行并返回它的存储路径，供调用方清理文件。已建题的草稿
// 拒绝删除（409），他人的或不存在的图片表现为 ErrDraftImageNotFound。
func (d *DB) DeleteDraftImage(draftID, imageID string, ownerID int64) (string, error) {
	var storedPath string
	err := d.QueryRow(`DELETE FROM challenge_draft_images i
		USING challenge_drafts d
		WHERE i.id=$1 AND i.draft_id=$2 AND d.id=i.draft_id AND d.owner_id=$3 AND d.committed_at IS NULL
		RETURNING i.stored_path`, imageID, draftID, ownerID).Scan(&storedPath)
	if err == nil {
		return storedPath, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	cur, derr := d.ChallengeDraftForOwner(draftID, ownerID)
	if derr != nil {
		return "", derr
	}
	if cur.CommittedAt != nil {
		return "", ErrDraftCommitted
	}
	return "", ErrDraftImageNotFound
}

// BumpDraftRevision 让图片增删也使草稿版本前进：旧 revision 的预览/提交随之失效，
// 前端必须重新读草稿。已建题或越权同样表现为 ErrDraftNotFound / ErrDraftCommitted。
func (d *DB) BumpDraftRevision(draftID string, ownerID int64) (int64, error) {
	var revision int64
	err := d.QueryRow(`UPDATE challenge_drafts SET revision=revision+1
		WHERE id=$1 AND owner_id=$2 AND committed_at IS NULL
		RETURNING revision`, draftID, ownerID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, d.draftUpdateMiss(draftID, ownerID)
	}
	return revision, err
}
