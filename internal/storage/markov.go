package storage

import (
	"context"
	"errors"

	"ahonbotto-dx/internal/markov"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var _ markov.Store = (*Store)(nil)

// ErrStaleChain indicates the guild has disabled or changed the learning channel.
var ErrStaleChain = errors.New("storage: chain disabled or changed")
var errNegativeLimit = errors.New("storage: negative sentence limit")

// Keep legacy table names and ORM conventions out of the domain model.
type chainRow markov.Chain

func (chainRow) TableName() string { return "markov_chain" }

// Toggle preserves the guild's chain ID. Disabling from any channel purges
// the learned sentences before the disabled state becomes visible.
// Re-enabling also purges any sentences left by a legacy client.
func (s *Store) Toggle(ctx context.Context, guild, channel string) (markov.Chain, error) {
	return submit(ctx, s, func(db *gorm.DB) (markov.Chain, error) {
		var row chainRow
		err := db.Transaction(func(tx *gorm.DB) error {
			chains := gorm.G[chainRow](tx)
			byGuild := clause.Eq{Column: "guild", Value: guild}
			existing, err := chains.Where(byGuild).Take(ctx)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				row = chainRow{Guild: guild, Channel: channel, Enabled: true}
				return chains.Create(ctx, &row)
			}
			if err != nil {
				return err
			}
			row = existing
			row.Enabled = !row.Enabled
			if row.Enabled {
				row.Channel = channel
			}
			// Explicitly select enabled so GORM also writes false on disable.
			if _, err := chains.Where(byGuild).Select("enabled", "channel").Updates(ctx, row); err != nil {
				return err
			}
			_, err = gorm.G[sentenceRow](tx).Where(forChain(row.ID)).Delete(ctx)
			return err
		})
		if err != nil {
			return markov.Chain{}, err
		}
		return markov.Chain(row), nil
	}).Await()
}

// Enabled returns the guilds that should resume learning at startup.
func (s *Store) Enabled(ctx context.Context) ([]markov.Chain, error) {
	return submit(ctx, s, func(db *gorm.DB) ([]markov.Chain, error) {
		return gorm.G[markov.Chain](db).Table(chainRow{}.TableName()).Where(chainRow{Enabled: true}).Order("id").Find(ctx)
	}).Await()
}
