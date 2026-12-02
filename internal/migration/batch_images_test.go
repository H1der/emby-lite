package migration

import (
	"testing"

	"emby-lite/internal/model"
)

// TestItemBatchSaveImagesDeduplicatesIDs guards the PostgreSQL-only failure where one item
// carries both an Emby artwork row and a locally discovered poster of the same kind. Both
// derive the same primary key, and PostgreSQL rejects duplicate keys inside a single
// INSERT ... ON CONFLICT DO UPDATE statement ("cannot affect row a second time") while
// SQLite silently accepts them. Keeping the first occurrence preserves the Emby artwork.
func TestItemBatchSaveImagesDeduplicatesIDs(t *testing.T) {
	db := openProbeTarget(t, t.TempDir())
	batch := newItemBatch(db.Gorm, db.HasFTS5)

	rows := []itemBatchRow{{
		item: model.Item{ID: "img-item-1"},
		images: []model.ItemImage{
			{ID: "dup-image-id", ItemID: "img-item-1", Kind: "Primary", IndexNum: 0, SourceType: "local", SourceRef: "/emby/poster.jpg", Tag: "t1"},
			{ID: "dup-image-id", ItemID: "img-item-1", Kind: "Primary", IndexNum: 0, SourceType: "local", SourceRef: "/media/poster.jpg", Tag: "t2"},
			{ID: "other-image-id", ItemID: "img-item-1", Kind: "Backdrop", IndexNum: 0, SourceType: "local", SourceRef: "/media/fanart.jpg", Tag: "t3"},
		},
	}}
	if err := batch.saveImages(db.Gorm, rows); err != nil {
		t.Fatalf("saveImages: %v", err)
	}

	var images []model.ItemImage
	if err := db.Gorm.Where("item_id = ?", "img-item-1").Order("kind").Find(&images).Error; err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 {
		t.Fatalf("images=%d want 2", len(images))
	}
	if images[0].ID != "other-image-id" || images[1].SourceRef != "/emby/poster.jpg" {
		t.Fatalf("unexpected images: %+v", images)
	}
}
