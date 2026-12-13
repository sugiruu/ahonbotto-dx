package discord

import (
	"context"
	"crypto/rand"
	"log/slog"
	"sync"
	"time"

	"github.com/disgoorg/snowflake/v2"
)

const (
	maxViews       = 512
	searchLifetime = 2 * time.Minute
	panelLifetime  = 14 * time.Minute
)

type owner struct{ guild, channel, user string }

func (r request) owner() owner { return owner{r.guild, r.channel, r.user} }

// A view is bound to one ephemeral response. Only search views carry video IDs.
type view struct {
	owner            owner
	message          snowflake.ID
	until            time.Time
	timer            *time.Timer
	play             playOptions
	ids              []string
	session          string
	playID           uint64
	page             int
	queue, readOnly  bool
	paused, autoplay bool
	busy             bool
}

type viewStore struct {
	mu      sync.Mutex
	live    map[string]*view
	closed  bool
	jobs    sync.WaitGroup
	pending chan func(context.Context)
}

func componentID(key, action string) string { return "audio:" + key + ":" + action }

// bind starts the lifetime only once Discord has returned the message ID.
func (s *viewStore) bind(key string, v *view, who owner, msg snowflake.ID, expire func(context.Context)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if msg == 0 || s.closed || len(s.live) >= maxViews || s.live[key] != nil {
		return false
	}
	if s.live == nil {
		s.live = make(map[string]*view)
	}
	lifetime := panelLifetime
	if len(v.ids) > 0 {
		lifetime = searchLifetime
	}
	v.owner, v.message, v.until = who, msg, time.Now().Add(lifetime)
	s.live[key] = v
	v.timer = time.AfterFunc(lifetime, func() {
		s.mu.Lock()
		if s.live[key] != v {
			s.mu.Unlock()
			return
		}
		delete(s.live, key)
		s.mu.Unlock()
		s.launch(expire)
	})
	return true
}

// reserve excludes duplicate clicks while Discord acknowledges a press. Every
// subsequent panel edit uses a fresh key, including refresh and pagination.
func (s *viewStore) reserve(key string, who owner, msg snowflake.ID, action string, index int) *view {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.live[key]
	if v == nil || v.busy || v.owner != who || v.message != msg || !time.Now().Before(v.until) || !v.accepts(action, index) {
		return nil
	}
	v.busy = true
	return v
}

// finish restores the old controls on acknowledgement failure without extending their lifetime.
func (s *viewStore) finish(key string, v *view, acknowledged bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live[key] != v || !time.Now().Before(v.until) {
		return false
	}
	if !acknowledged {
		v.busy = false
		return false
	}
	delete(s.live, key)
	v.timer.Stop()
	return true
}

func (v *view) accepts(action string, index int) bool {
	if len(v.ids) > 0 {
		return action == "cancel" || action == "pick" && index >= 1 && index <= len(v.ids)
	}
	if v.session == "" {
		return false
	}
	if action == "refresh" {
		return true
	}
	if v.queue {
		return action == "page" && index >= 0 && index < 10
	}
	switch action {
	case "pause", "autoplay", "next", "stop", "queue":
		return true
	}
	return false
}

// launch bounds background REST traffic independently of gateway dispatch.
// A full queue must never stall the player or a Discord acknowledgement.
func (s *viewStore) launch(edit func(context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if s.pending == nil {
		s.pending = make(chan func(context.Context), maxViews)
		for range 4 {
			s.jobs.Go(s.deliverEdits)
		}
	}
	select {
	case s.pending <- edit:
	default:
		slog.Warn("audio edit queue full")
	}
}

func (s *viewStore) deliverEdits() {
	for edit := range s.pending {
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		edit(ctx)
		cancel()
	}
}

// Close retires all panels and drains in-flight edits before Discord shuts down.
func (h *Handler) Close() {
	s := &h.views
	s.mu.Lock()
	if !s.closed && s.pending != nil {
		close(s.pending)
	}
	s.closed = true
	for _, v := range s.live {
		v.timer.Stop()
	}
	clear(s.live)
	s.mu.Unlock()
	s.jobs.Wait()
}

func (h *Handler) show(ctx context.Context, r request, reply result, target responseTarget) error {
	key := rand.Text()
	msg, err := target.edit(ctx, reply.render(key))
	if err != nil {
		return err
	}
	if msg == nil {
		return errMissingMessage
	}
	expired := "Painel expirado. Use /player ou /queue para abrir outro."
	if len(reply.panel.ids) > 0 {
		expired = "Busca expirada. Use /play para buscar novamente."
	}
	if !h.views.bind(key, reply.panel, r.owner(), msg.ID, func(ctx context.Context) {
		if _, err := target.edit(ctx, replacePanel(expired)); err != nil {
			slog.Warn("audio panel edit failed", "stage", "expiry")
		}
	}) {
		_, err = target.edit(ctx, replacePanel("Limite de painéis atingido. Tente novamente em instantes."))
	}
	return err
}
