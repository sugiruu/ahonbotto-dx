package storage

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// mediaRow maps the legacy cache table. Deletion deadlines are Unix seconds.
type mediaRow struct {
	Filename           string `gorm:"column:filename;primaryKey"`
	TimeMarkedDeletion *int64 `gorm:"column:time_marked_deletion"`
	Completed          bool   `gorm:"column:completed"`
}

// TableName keeps the legacy table name independent of GORM's naming strategy.
func (mediaRow) TableName() string { return "media" }

// mediaKey matches even an empty filename, which a struct predicate would omit.
func mediaKey(key string) clause.Eq {
	return clause.Eq{Column: "filename", Value: key}
}

// Complete acquires a completed cache entry and clears its deadline atomically.
func (s *Store) Complete(ctx context.Context, key string) (bool, error) {
	return submit(ctx, s, func(db *gorm.DB) (bool, error) {
		n, err := gorm.G[mediaRow](db).Where(mediaKey(key)).
			Where(clause.Expr{SQL: "completed IS TRUE"}).
			Update(ctx, "time_marked_deletion", nil)
		return n != 0, err
	}).Await()
}

// Begin marks a new or replacement download incomplete and clears its expiry.
func (s *Store) Begin(ctx context.Context, key string) error {
	return write(ctx, s, func(db *gorm.DB) error {
		conflict := clause.OnConflict{
			Columns:   []clause.Column{{Name: "filename"}},
			DoUpdates: clause.AssignmentColumns([]string{"completed", "time_marked_deletion"}),
		}
		return gorm.G[mediaRow](db, conflict).Create(ctx, &mediaRow{Filename: key})
	})
}

// Finish marks the downloaded file available for reuse.
func (s *Store) Finish(ctx context.Context, key string) error {
	return write(ctx, s, func(db *gorm.DB) error {
		_, err := gorm.G[mediaRow](db).Where(mediaKey(key)).Update(ctx, "completed", true)
		return err
	})
}

// Release sets the earliest deletion time in Unix seconds.
func (s *Store) Release(ctx context.Context, key string, unix int64) error {
	return write(ctx, s, func(db *gorm.DB) error {
		_, err := gorm.G[mediaRow](db).Where(mediaKey(key)).Update(ctx, "time_marked_deletion", unix)
		return err
	})
}

// Expired returns opaque keys. The media owner validates them before filesystem use.
func (s *Store) Expired(ctx context.Context, before int64) ([]string, error) {
	return s.mediaKeys(ctx, clause.Lte{Column: "time_marked_deletion", Value: before})
}

// Unreleased lists possible abandoned leases. Only the media service knows
// which keys it owns and which streams are still active.
func (s *Store) Unreleased(ctx context.Context) ([]string, error) {
	return s.mediaKeys(ctx, clause.Eq{Column: "time_marked_deletion", Value: nil})
}

func (s *Store) mediaKeys(ctx context.Context, deadline clause.Expression) ([]string, error) {
	return submit(ctx, s, func(db *gorm.DB) ([]string, error) {
		var keys []string
		err := gorm.G[mediaRow](db).Select("filename").
			Where(deadline).Where(clause.Neq{Column: "filename", Value: nil}).
			Order("time_marked_deletion").Order("filename").Scan(ctx, &keys)
		if len(keys) == 0 {
			return nil, err
		}
		return keys, err
	}).Await()
}

// Forget removes only the cache metadata. The caller manages the file.
func (s *Store) Forget(ctx context.Context, key string) error {
	return write(ctx, s, func(db *gorm.DB) error {
		_, err := gorm.G[mediaRow](db).Where(mediaKey(key)).Delete(ctx)
		return err
	})
}
