package db

import (
	"encoding/json"
	"errors"
	"testing"
)

// draftImageRecord 造一条只落在库里的图片元数据（文件由 server 层测试负责）。
func draftImageRecord(draftID, name string) DraftImage {
	return DraftImage{
		ID: NewDraftImageID(), DraftID: draftID, Mime: "image/png",
		SizeBytes: 68, Width: 1, Height: 1, StoredPath: draftID + "/" + name,
	}
}

func TestChallengeDraftImagesOwnershipAndRevision(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	ownerA, ownerB := draftFixture(t, d)

	draft, err := d.CreateChallengeDraft(ownerA, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("create draft: %v", err)
	}
	img := draftImageRecord(draft.ID, "a.png")
	if err := d.AddDraftImage(ownerA, draft.ID, img); err != nil {
		t.Fatalf("add image: %v", err)
	}

	items, err := d.ListDraftImages(draft.ID, ownerA)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(items) != 1 || items[0].ID != img.ID || items[0].Width != 1 || items[0].StoredPath != img.StoredPath {
		t.Fatalf("list = %+v", items)
	}

	// 他人草稿：列表表现为不存在，单张图片表现为图片不存在，不泄漏存在性。
	if _, err := d.ListDraftImages(draft.ID, ownerB); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("list by other user = %v, want ErrDraftNotFound", err)
	}
	if _, err := d.DraftImageForOwner(draft.ID, img.ID, ownerB); !errors.Is(err, ErrDraftImageNotFound) {
		t.Fatalf("image by other user = %v, want ErrDraftImageNotFound", err)
	}
	if _, err := d.DeleteDraftImage(draft.ID, img.ID, ownerB); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("delete by other user = %v, want ErrDraftNotFound", err)
	}
	if err := d.AddDraftImage(ownerB, draft.ID, draftImageRecord(draft.ID, "b.png")); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("add to other draft = %v, want ErrDraftNotFound", err)
	}

	// 增删图片都推进 revision。
	rev, err := d.BumpDraftRevision(draft.ID, ownerA)
	if err != nil || rev != 2 {
		t.Fatalf("bump revision = %d/%v, want 2", rev, err)
	}
	if _, err := d.BumpDraftRevision(draft.ID, ownerB); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("bump by other user = %v, want ErrDraftNotFound", err)
	}

	// 删除回传相对路径，图片随后不可读。
	stored, err := d.DeleteDraftImage(draft.ID, img.ID, ownerA)
	if err != nil || stored != img.StoredPath {
		t.Fatalf("delete = %q/%v", stored, err)
	}
	if items, _ := d.ListDraftImages(draft.ID, ownerA); len(items) != 0 {
		t.Fatalf("images after delete = %+v", items)
	}
	if _, err := d.DraftImageForOwner(draft.ID, img.ID, ownerA); !errors.Is(err, ErrDraftImageNotFound) {
		t.Fatalf("deleted image still readable: %v", err)
	}

	// 建题后草稿冻结：图片增删与 revision 推进全部 409 语义。
	again := draftImageRecord(draft.ID, "c.png")
	if err := d.AddDraftImage(ownerA, draft.ID, again); err != nil {
		t.Fatalf("re-add image: %v", err)
	}
	if _, err := d.Exec(`UPDATE challenge_drafts SET committed_at=now() WHERE id=$1`, draft.ID); err != nil {
		t.Fatalf("mark committed: %v", err)
	}
	if err := d.AddDraftImage(ownerA, draft.ID, draftImageRecord(draft.ID, "d.png")); !errors.Is(err, ErrDraftCommitted) {
		t.Fatalf("add to committed draft = %v, want ErrDraftCommitted", err)
	}
	if _, err := d.DeleteDraftImage(draft.ID, again.ID, ownerA); !errors.Is(err, ErrDraftCommitted) {
		t.Fatalf("delete on committed draft = %v, want ErrDraftCommitted", err)
	}
	if _, err := d.BumpDraftRevision(draft.ID, ownerA); !errors.Is(err, ErrDraftCommitted) {
		t.Fatalf("bump on committed draft = %v, want ErrDraftCommitted", err)
	}
}
