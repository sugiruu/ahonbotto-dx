// Package markov learns from one opted-in channel per guild.
package markov

import (
	"cmp"
	"context"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Chain records the learning channel and enabled state for one guild.
type Chain struct {
	ID             int64
	Guild, Channel string
	Enabled        bool
}

// Sentence stores the original message ID, text and creation time in Unix milliseconds.
type Sentence struct {
	ID, Text  string
	Timestamp int64 // Unix milliseconds
}

// Store persists per-guild learning settings and bounded message history.
// Append must reject disabled chains and deduplicate by message ID.
type Store interface {
	Toggle(ctx context.Context, guild, channel string) (Chain, error)
	Enabled(ctx context.Context) ([]Chain, error)
	// SentencesAsync schedules a read and returns a function that awaits it.
	SentencesAsync(ctx context.Context, chainID int64, limit int) func() ([]Sentence, error)
	Append(ctx context.Context, chain Chain, batch []Sentence, limit int) error
}

// Message carries the content and metadata needed to filter live and historical input.
type Message struct {
	Guild, Channel, ID, Text string
	Timestamp                int64 // Unix milliseconds
	Bot, Embeds              bool
}

// History supplies older messages for an enabled channel.
type History interface {
	// Fetch returns up to limit messages strictly older than before.
	// An empty cursor starts at the latest message. An empty page ends history.
	Fetch(ctx context.Context, guild, channel, before string, limit int) ([]Message, error)
}

// Config controls message filtering, retention and reply generation.
// MinIncrease and MaxIncrease are probability increments in percentage points.
type Config struct {
	Prefixes                  []string
	Limit, MinWords, MaxWords int
	MinIncrease, MaxIncrease  float64
	DisableRandomReplies      bool // Keep scheduled replies when both configured increments are zero.
}

// Service coordinates history imports and live learning independently per guild.
type Service struct {
	store   Store
	history History
	cfg     Config
	now     func() time.Time
	random  func() float64

	registry sync.RWMutex
	guilds   map[string]*guildState
}

type guildState struct {
	mu        sync.Mutex
	active    atomic.Pointer[subscription]
	chain     Chain
	rows      []Sentence // newest first
	ids       map[string]struct{}
	model     model
	chance    float64
	daily     string
	importing context.Context
	cancel    context.CancelFunc
}

// New creates an empty service. A nil history disables backfills.
// Call [Service.Load] at startup to load persisted guilds.
func New(store Store, history History, cfg Config) *Service {
	if cfg.Prefixes == nil {
		cfg.Prefixes = []string{"!"}
	}
	cfg.Prefixes = slices.Clone(cfg.Prefixes)
	if cfg.Limit <= 0 {
		cfg.Limit = 3500
	}
	if cfg.MinWords <= 0 {
		cfg.MinWords = 10
	}
	if cfg.MaxWords <= 0 {
		cfg.MaxWords = 50
	}
	cfg.MinWords = min(cfg.MinWords, cfg.MaxWords)
	if !cfg.DisableRandomReplies && cfg.MinIncrease == 0 && cfg.MaxIncrease == 0 {
		cfg.MinIncrease, cfg.MaxIncrease = .25, 1.5
	}
	cfg.MinIncrease = max(0, cfg.MinIncrease)
	cfg.MaxIncrease = max(cfg.MinIncrease, cfg.MaxIncrease)
	return &Service{
		store: store, history: history, cfg: cfg,
		now: time.Now, random: rand.Float64,
		guilds: make(map[string]*guildState),
	}
}

func (s *Service) state(guild string) *guildState {
	s.registry.RLock()
	defer s.registry.RUnlock()
	return s.guilds[guild]
}

// Toggle enables learning in channel or disables the guild's existing chain
// and deletes its sentences. Call [Service.Import] after enabling.
func (s *Service) Toggle(ctx context.Context, guild, channel string) (Chain, error) {
	s.registry.Lock()
	g := s.guilds[guild]
	if g == nil {
		g = &guildState{}
		s.guilds[guild] = g
	}
	s.registry.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	c, err := s.store.Toggle(ctx, guild, channel)
	if err != nil {
		return Chain{}, err
	}

	if g.cancel != nil {
		g.cancel()
	}
	g.importing, g.cancel = nil, nil
	g.reset(c, nil)
	return c, nil
}

func newest(a, b Sentence) int {
	if d := cmp.Compare(b.Timestamp, a.Timestamp); d != 0 {
		return d
	}
	// Decimal IDs of different lengths must compare numerically.
	if d := cmp.Compare(len(b.ID), len(a.ID)); d != 0 {
		return d
	}
	return cmp.Compare(b.ID, a.ID)
}

func (s *Service) eligible(c Chain, m Message) bool {
	if !c.Enabled || m.Guild != c.Guild || m.Channel != c.Channel || m.Bot || m.Embeds || m.ID == "" {
		return false
	}
	text := strings.TrimSpace(m.Text)
	if text == "" || strings.Contains(text, "```") {
		return false
	}
	for _, p := range s.cfg.Prefixes {
		if p != "" && strings.HasPrefix(text, p) {
			return false
		}
	}
	return true
}

// append persists before publishing changes to the generator. Caller holds g.mu.
func (s *Service) append(ctx context.Context, g *guildState, batch []Sentence) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.store.Append(ctx, g.chain, batch, s.cfg.Limit); err != nil {
		return err
	}
	for _, row := range batch {
		i, _ := slices.BinarySearchFunc(g.rows, row, newest)
		g.rows = slices.Insert(g.rows, i, row)
		g.ids[row.ID] = struct{}{}
		g.model.add(row)
	}
	if len(g.rows) > s.cfg.Limit {
		for _, old := range g.rows[s.cfg.Limit:] {
			delete(g.ids, old.ID)
			g.model.remove(old)
		}
		clear(g.rows[s.cfg.Limit:])
		g.rows = g.rows[:s.cfg.Limit]
	}
	return nil
}

func (g *guildState) contains(id string) bool {
	_, ok := g.ids[id]
	return ok
}

// Learn persists an eligible live message and returns a generated reply
// or an empty string if no reply should be sent.
func (s *Service) Learn(ctx context.Context, m Message) (string, error) {
	g := s.state(m.Guild)
	if g == nil {
		return "", nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !g.chain.Enabled || m.Channel != g.chain.Channel || m.Bot || m.ID == "" || g.contains(m.ID) {
		return "", nil
	}
	if !s.eligible(g.chain, m) {
		g.chance += s.increment()
		return "", nil
	}
	row := Sentence{m.ID, m.Text, m.Timestamp}
	if len(g.rows) == s.cfg.Limit && newest(row, g.rows[len(g.rows)-1]) > 0 {
		return "", nil
	}
	if err := s.append(ctx, g, []Sentence{row}); err != nil {
		return "", err
	}
	cfg := s.cfg
	g.chance += s.increment()
	if len(g.rows) < cfg.Limit-cfg.Limit/10 {
		return "", nil
	}
	now := s.now().UTC().Add(-3 * time.Hour)
	if now.Hour() == 16 && now.Minute() == 20 && g.daily != now.Format(time.DateOnly) {
		g.daily = now.Format(time.DateOnly)
	} else {
		if g.chance <= 99 && g.chance < 1+s.random()*99 {
			return "", nil
		}
		g.chance = 0
	}
	return g.model.generate(s, m.Text), nil
}

func (s *Service) increment() float64 {
	if s.cfg.DisableRandomReplies {
		return 0
	}
	return s.cfg.MinIncrease + s.random()*(s.cfg.MaxIncrease-s.cfg.MinIncrease)
}
