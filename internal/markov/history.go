package markov

import (
	"context"
	"errors"
	"slices"
)

// Load initializes enabled guilds from disk before the gateway starts.
// It performs no history requests. Call [Service.Backfill] after connecting.
func (s *Service) Load(ctx context.Context) error {
	chains, err := s.store.Enabled(ctx)
	if err != nil {
		return err
	}
	chains = slices.DeleteFunc(chains, func(c Chain) bool { return !c.Enabled })
	if len(chains) == 0 {
		return nil
	}
	// Read one guild ahead so SQLite can fetch the next window while this
	// goroutine builds the current model. Never queue every guild at once.
	await := s.store.SentencesAsync(ctx, chains[0].ID, s.cfg.Limit)
	for i, c := range chains {
		rows, err := await()
		if err != nil {
			return err
		}
		if i+1 < len(chains) {
			await = s.store.SentencesAsync(ctx, chains[i+1].ID, s.cfg.Limit)
		}
		slices.SortFunc(rows, newest)
		g := new(guildState)
		g.reset(c, rows)
		s.registry.Lock()
		// A concurrent toggle takes precedence over the startup snapshot.
		if s.guilds[c.Guild] == nil {
			s.guilds[c.Guild] = g
		}
		s.registry.Unlock()
	}
	return nil
}

// Backfill imports missing history for the loaded guilds. A failed request
// does not prevent other guilds from importing their messages.
func (s *Service) Backfill(ctx context.Context) error {
	s.registry.RLock()
	guilds := make([]string, 0, len(s.guilds))
	for id := range s.guilds {
		guilds = append(guilds, id)
	}
	s.registry.RUnlock()
	var result error
	for _, id := range guilds {
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		result = errors.Join(result, s.Import(ctx, id))
	}
	return result
}

// Import fetches without holding the guild lock. Toggle cancels outstanding
// requests, even if the same chain ID is immediately re-enabled.
func (s *Service) Import(ctx context.Context, guild string) error {
	g := s.state(guild)
	if g == nil || s.history == nil {
		return nil
	}
	g.mu.Lock()
	if !g.chain.Enabled || g.importing != nil || len(g.rows) >= s.cfg.Limit {
		g.mu.Unlock()
		return nil
	}
	c := g.chain
	var cursor Sentence
	if n := len(g.rows); n > 0 {
		cursor = g.rows[n-1]
	}
	ctx, cancel := context.WithCancel(ctx)
	g.importing, g.cancel = ctx, cancel
	g.mu.Unlock()
	defer func() {
		cancel()
		g.mu.Lock()
		if g.importing == ctx {
			g.importing, g.cancel = nil, nil
		}
		g.mu.Unlock()
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := s.history.Fetch(ctx, guild, c.Channel, cursor.ID, 100)
		if err != nil || len(page) == 0 {
			return err
		}
		// Advance on raw messages even if an entire page is filtered out.
		var oldest Sentence
		rows := make([]Sentence, 0, len(page))
		for _, m := range page {
			row := Sentence{m.ID, m.Text, m.Timestamp}
			if m.ID == "" || (cursor.ID != "" && newest(row, cursor) <= 0) {
				continue
			}
			if oldest.ID == "" || newest(row, oldest) > 0 {
				oldest = row
			}
			if s.eligible(c, m) {
				rows = append(rows, row)
			}
		}
		if oldest.ID == "" {
			return nil
		}
		slices.SortFunc(rows, newest)
		full, err := s.importPage(ctx, g, rows)
		if err != nil || full {
			return err
		}
		cursor = oldest
	}
}

func (s *Service) importPage(ctx context.Context, g *guildState, rows []Sentence) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	remaining := s.cfg.Limit - len(g.rows)
	if remaining == 0 {
		return true, nil
	}
	seen := make(map[string]bool)
	batch := make([]Sentence, 0, min(remaining, 100))
	for _, row := range rows {
		if seen[row.ID] || g.contains(row.ID) {
			continue
		}
		seen[row.ID] = true
		batch = append(batch, row)
		if len(batch) == remaining {
			break
		}
	}
	for chunk := range slices.Chunk(batch, 100) {
		if err := s.append(ctx, g, chunk); err != nil {
			return false, err
		}
	}
	return len(g.rows) == s.cfg.Limit, nil
}
