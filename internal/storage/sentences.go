package storage

import (
	"context"
	"database/sql"
	"slices"

	"ahonbotto-dx/internal/markov"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type sentenceRow struct {
	markov.Sentence `gorm:"embedded"`
	ChainID         int64 `gorm:"column:markov_chain_id"`
}

func (sentenceRow) TableName() string { return "markov_chain_sentences" }

func forChain(id int64) clause.Eq { return clause.Eq{Column: "markov_chain_id", Value: id} }

// Snowflakes are stored as decimal strings and can exceed signed int64.
// Keep this order aligned with the covering index in schema.sql.
const newest = "timestamp DESC, length(id) DESC, id DESC"

// SentencesAsync schedules a history read and returns a function that waits
// for its result. A caller can build one guild's model while SQLite reads the next.
func (s *Store) SentencesAsync(ctx context.Context, chainID int64, limit int) func() ([]markov.Sentence, error) {
	return submit(ctx, s, func(db *gorm.DB) ([]markov.Sentence, error) {
		if limit < 0 {
			return nil, errNegativeLimit
		}
		rows, err := gorm.G[markov.Sentence](db).
			Table(sentenceRow{}.TableName()).
			Select("id", "text", "timestamp").
			Where(forChain(chainID)).
			Order(newest).Limit(limit).Find(ctx)
		slices.Reverse(rows)
		return rows, err
	}).Await
}

// Sentences returns the newest window in chronological order.
func (s *Store) Sentences(ctx context.Context, chainID int64, limit int) ([]markov.Sentence, error) {
	return s.SentencesAsync(ctx, chainID, limit)()
}

// Append inserts unseen messages and retains the newest limit rows atomically.
// It returns [ErrStaleChain] when the chain is disabled or its channel changed.
// The importer cancels old contexts when re-enabling the same ID and channel.
func (s *Store) Append(ctx context.Context, c markov.Chain, batch []markov.Sentence, limit int) error {
	if limit < 0 {
		return errNegativeLimit
	}
	if !c.Enabled {
		return ErrStaleChain
	}
	rows := make([]sentenceRow, len(batch))
	for i, row := range batch {
		rows[i] = sentenceRow{Sentence: row, ChainID: c.ID}
	}
	return write(ctx, s, func(db *gorm.DB) error {
		return db.Transaction(func(tx *gorm.DB) error {
			// Maps include zero values in predicates. Missing identity fields must
			// never broaden this check to other chains.
			identity := map[string]any{"id": c.ID, "guild": c.Guild, "channel": c.Channel, "enabled": true}
			active, err := gorm.G[chainRow](tx).Where(identity).Count(ctx, "*")
			if err != nil {
				return err
			}
			if active == 0 {
				return ErrStaleChain
			}
			if len(rows) > 0 {
				dedupe := clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoNothing: true}
				if err := gorm.G[sentenceRow](tx, dedupe).CreateInBatches(ctx, &rows, 100); err != nil {
					return err
				}
			}
			return trimSentences(tx, c.ID, limit).Error
		})
	})
}

// trimSentences lets SQLite evict the tail without loading its IDs into Go.
func trimSentences(tx *gorm.DB, chainID int64, limit int) *gorm.DB {
	expired := tx.Session(&gorm.Session{NewDB: true}).
		Model(&sentenceRow{}).Select("rowid").
		Where(forChain(chainID)).
		Order(newest).Offset(limit)
	return tx.Where("rowid IN (@expired)", sql.Named("expired", expired)).Delete(&sentenceRow{})
}
