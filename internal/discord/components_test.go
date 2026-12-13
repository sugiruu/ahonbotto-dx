package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func openView(t *testing.T, h *Handler, cmd string) *interactionREST {
	t.Helper()
	e, api, c := interactionEvent(t, "22", interactionGuild, cmd)
	c.voice = new(snowflake.ID(42))
	c.botVoice = c.voice
	if err := h.Interaction(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	return api
}

func customID(t *testing.T, api *interactionREST, action string) string {
	t.Helper()
	_, buttons := checkPanel(t, *api.reply)
	for id := range buttons {
		if strings.HasSuffix(id, ":"+action) {
			return id
		}
	}
	if action == "pick" {
		return (*api.reply.Components)[0].(d.ActionRowComponent).Components[0].(d.StringSelectMenuComponent).CustomID
	}
	t.Fatalf("missing button %s", action)
	return ""
}

func click(t *testing.T, id string, values ...string) (*events.ComponentInteractionCreate, *interactionREST, *interactionCache) {
	t.Helper()
	slash, api, c := interactionEvent(t, "23", interactionGuild, `{"type":1,"name":"play"}`)
	c.voice = new(snowflake.ID(42))
	c.botVoice = c.voice
	kind := 2
	if len(values) > 0 {
		kind = 3
	}
	encoded, _ := json.Marshal(values)
	raw := fmt.Sprintf(`{"type":3,"application_id":"21","token":"synthetic","id":"24",%s,"message":{"id":"99","flags":64},"data":{"component_type":%d,"custom_id":%q,"values":%s}}`, interactionGuild, kind, id, encoded)
	e := &events.ComponentInteractionCreate{GenericEvent: slash.GenericEvent}
	if err := json.Unmarshal([]byte(raw), &e.ComponentInteraction); err != nil {
		t.Fatal(err)
	}
	e.Respond = func(kind d.InteractionResponseType, data d.InteractionResponseData, _ ...rest.RequestOpt) error {
		if api.deferred {
			t.Fatal("duplicate acknowledgement")
		}
		switch kind {
		case d.InteractionResponseTypeUpdateMessage:
			m := data.(d.MessageUpdate)
			if m.Content == nil || *m.Content != "Carregando vídeo…" || m.Components == nil || len(*m.Components) != 0 {
				t.Fatal("selection still active")
			}
			api.deferred = true
		case d.InteractionResponseTypeDeferredUpdateMessage:
			api.deferred = true
		case d.InteractionResponseTypeCreateMessage:
			m := data.(d.MessageCreate)
			if m.Flags != d.MessageFlagEphemeral || m.Content != stalePanel {
				t.Fatal("invalid private rejection")
			}
			api.reply = &d.MessageUpdate{Content: &m.Content}
		default:
			t.Fatal(kind)
		}
		return nil
	}
	return e, api, c
}

const searchCommand = `{"type":1,"name":"play","options":[{"type":3,"name":"query","value":"music"},{"type":4,"name":"times","value":2},{"type":5,"name":"autoplay","value":true}]}`

func TestSearchSelectionsIndependentAndOneUse(t *testing.T) {
	h := newRouteFixture(t).Handler
	a := openView(t, h, searchCommand)
	b := openView(t, h, searchCommand)
	key := customID(t, a, "pick")
	if key == customID(t, b, "pick") {
		t.Fatal("shared search ID")
	}
	for _, tc := range []struct {
		values  []string
		message snowflake.ID
		want    string
	}{
		{[]string{"3"}, 99, stalePanel}, {[]string{"1", "2"}, 99, stalePanel}, {nil, 99, stalePanel}, {[]string{"1"}, 100, stalePanel}, {[]string{"2"}, 99, "Na fila · Second × 2"}, {[]string{"1"}, 99, stalePanel},
	} {
		e, api, _ := click(t, key, tc.values...)
		e.Message.ID = tc.message
		if err := h.Component(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		api.content(tc.want)
		if api.deferred && (api.reply.Components == nil || len(*api.reply.Components) != 0) {
			t.Fatal("dropdown left active")
		}
	}
	e, api, _ := click(t, customID(t, b, "cancel"))
	if err := h.Component(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	api.content("Busca cancelada.")
	if s := h.Player.Playing("11"); s.Current == nil || s.Current.ID != "bbbbbbbbbbb" || s.Queued != 1 || !s.Autoplay {
		t.Fatal(s)
	}
}

func TestSelectionVoiceRecheck(t *testing.T) {
	for _, before := range []bool{true, false} {
		f := newRouteFixture(t)
		pick := customID(t, openView(t, f.Handler, searchCommand), "pick")
		e, api, c := click(t, pick, "1")
		v := blockedRouteVideos{started: make(chan struct{}), release: make(chan struct{})}
		f.Media = media.New(v, f.store, t.TempDir(), 0, 0)
		if before {
			c.voice = nil
			close(v.release)
		} else {
			go func() {
				select {
				case <-v.started:
					c.voice = nil
					close(v.release)
				case <-t.Context().Done():
				}
			}()
		}
		if err := f.Component(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		api.content(joinVoice)
		if before {
			select {
			case <-v.started:
				t.Fatal("resolved after leaving voice")
			default:
			}
		}
		if f.Player.Playing("11").Current != nil {
			t.Fatal("enqueued after leaving")
		}
	}
}

func TestPrivateControls(t *testing.T) {
	f := newRouteFixture(t)
	start := func() {
		r := routeRequest("play", "42", map[string]any{"query": "aaaaaaaaaaa", "times": 2})
		r.guild = "11"
		f.run(t, r)
	}
	start()
	panel := openView(t, f.Handler, `{"type":1,"name":"player"}`)
	press := func(id string) *interactionREST {
		e, api, _ := click(t, id)
		if err := f.Component(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		return api
	}
	pause := customID(t, panel, "pause")
	panel = press(pause)
	press(pause).content(stalePanel)
	if !f.Player.Playing("11").Paused {
		t.Fatal("pause not applied exactly once")
	}
	panel = press(customID(t, panel, "queue"))
	if !strings.Contains(panel.embed().Title, "Fila") {
		t.Fatal(panel.embed())
	}
	panel = press(customID(t, panel, "refresh"))
	panel = press(customID(t, panel, "next"))
	if f.Player.Playing("11").Queued != 0 {
		t.Fatal("skip failed")
	}
	stop := customID(t, panel, "stop")
	f.Player.Stop("11", "42")
	start()
	press(stop).content(stalePanel)
	if f.Player.Playing("11").Current == nil {
		t.Fatal("old panel stopped new session")
	}
	panel = openView(t, f.Handler, `{"type":1,"name":"player"}`)
	e, api, c := click(t, customID(t, panel, "stop"))
	c.botVoice = nil
	if err := f.Component(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	api.content(noPlayback)
	if f.Player.Playing("11").Current == nil {
		t.Fatal("stale bot cache allowed stop")
	}
}

func TestSearchOwnershipDeadlineAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := new(Handler)
		who := owner{"1", "2", "3"}
		var edits atomic.Int32
		bind := func(key string) {
			if !h.views.bind(key, &view{ids: []string{"aaaaaaaaaaa"}}, who, 99, func(context.Context) { edits.Add(1) }) {
				t.Fatal("bind")
			}
		}
		bind("a")
		for _, other := range []owner{{"4", "2", "3"}, {"1", "5", "3"}, {"1", "2", "6"}} {
			if h.views.reserve("a", other, 99, "pick", 1) != nil {
				t.Fatal("wrong owner")
			}
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if h.views.reserve("a", who, 99, "pick", 1) != nil || edits.Load() != 1 {
			t.Fatal("expiry")
		}
		bind("b")
		var wg sync.WaitGroup
		var taken atomic.Int32
		for range 20 {
			wg.Go(func() {
				if h.views.reserve("b", who, 99, "pick", 1) != nil {
					taken.Add(1)
				}
			})
		}
		wg.Wait()
		if taken.Load() != 1 {
			t.Fatal(taken.Load())
		}
		bind("c")
		h.Close()
		time.Sleep(3 * time.Minute)
		if edits.Load() != 1 || h.views.reserve("c", who, 99, "pick", 1) != nil {
			t.Fatal("shutdown")
		}
	})
}

type failureAPI struct {
	rest.Rest
	edits chan d.MessageUpdate
}

func (f failureAPI) UpdateInteractionResponse(_ snowflake.ID, _ string, m d.MessageUpdate, _ ...rest.RequestOpt) (*d.Message, error) {
	f.edits <- m
	return &d.Message{ID: 99}, nil
}

func TestFailureNotice(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := new(Handler)
		api := failureAPI{edits: make(chan d.MessageUpdate, 3)}
		notify, confirm := h.failureNotice(responseTarget{api: api})
		event := player.Event{Kind: player.Failed, Err: media.ErrTooLarge}
		notify(event)
		synctest.Wait()
		if len(api.edits) != 0 {
			t.Fatal("edited before acknowledgement")
		}
		time.Sleep(6 * time.Second)
		confirm()
		notify(event)
		synctest.Wait()
		late, confirmLate := h.failureNotice(responseTarget{api: api})
		confirmLate()
		time.Sleep(15 * time.Minute)
		late(event)
		h.Close()
		if len(api.edits) != 1 || *(<-api.edits).Content != tooLarge {
			t.Fatal("expected one private failure")
		}
	})
}

func TestReadOnlyQueueAndStalePause(t *testing.T) {
	f := newRouteFixture(t)
	r := routeRequest("play", "42", map[string]any{"query": "aaaaaaaaaaa"})
	r.guild = "11"
	f.run(t, r)
	const playerCmd = `{"type":1,"name":"player"}`
	a := openView(t, f.Handler, playerCmd)
	b := openView(t, f.Handler, playerCmd)
	for _, panel := range []*interactionREST{a, b} {
		e, _, _ := click(t, customID(t, panel, "pause"))
		if err := f.Component(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		if !f.Player.Playing("11").Paused {
			t.Fatal("pause resumed the track")
		}
	}
	q := openView(t, f.Handler, `{"type":1,"name":"queue"}`)
	e, api, _ := click(t, customID(t, q, "refresh"))
	if err := f.Component(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(api.embed().Title, "Fila") {
		t.Fatal("queue escalated to player controls")
	}
}

func TestComponentAckRetry(t *testing.T) {
	f := newRouteFixture(t)
	id := customID(t, openView(t, f.Handler, searchCommand), "pick")
	e, _, _ := click(t, id, "1")
	e.Respond = func(d.InteractionResponseType, d.InteractionResponseData, ...rest.RequestOpt) error {
		return context.DeadlineExceeded
	}
	if err := f.Component(t.Context(), e); err == nil {
		t.Fatal("no acknowledgement error")
	}
	e, api, _ := click(t, id, "1")
	if err := f.Component(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	api.content("Na fila · First × 2")
}

func TestQueuePageRefreshAndStaleSkip(t *testing.T) {
	f := newRouteFixture(t)
	for range 12 {
		r := routeRequest("play", "42", map[string]any{"query": "aaaaaaaaaaa"})
		r.guild = "11"
		f.run(t, r)
	}
	press := func(view *interactionREST, action string) *interactionREST {
		e, api, _ := click(t, customID(t, view, action))
		if err := f.Component(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		return api
	}
	q := openView(t, f.Handler, `{"type":1,"name":"queue"}`)
	q = press(q, "page-1")
	q = press(q, "refresh")
	if !strings.Contains(q.embed().Title, "2/2") {
		t.Fatal(q.embed())
	}
	first := openView(t, f.Handler, `{"type":1,"name":"player"}`)
	second := openView(t, f.Handler, `{"type":1,"name":"player"}`)
	press(first, "next")
	press(second, "next")
	if n := f.Player.Playing("11").Queued; n != 10 {
		t.Fatalf("stale panel skipped an extra track: %d", n)
	}
	if updated := press(q, "refresh"); !strings.Contains(updated.embed().Title, "1/1") {
		t.Fatal(updated.embed())
	}
}

func TestBackgroundEditsBoundedAndClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := new(Handler)
		var calls atomic.Int32
		for range maxViews + 5 {
			h.views.launch(func(ctx context.Context) { calls.Add(1); <-ctx.Done() })
		}
		synctest.Wait()
		if calls.Load() != 4 {
			t.Fatal(calls.Load())
		}
		h.Close()
		h.views.launch(func(context.Context) { t.Error("started edit after shutdown") })
		if calls.Load() != 4 {
			t.Fatal(calls.Load())
		}
	})
}

func TestComponentEditFailureConsumesSelection(t *testing.T) {
	f := newRouteFixture(t)
	id := customID(t, openView(t, f.Handler, searchCommand), "pick")
	e, api, _ := click(t, id, "1")
	api.editErr = context.DeadlineExceeded
	if err := f.Component(t.Context(), e); err == nil {
		t.Fatal("missing confirmation error")
	}
	e, api, _ = click(t, id, "1")
	if err := f.Component(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	api.content(stalePanel)
	if s := f.Player.Playing("11"); s.Current == nil || s.Queued != 1 {
		t.Fatalf("expected one request for two plays, got %+v", s)
	}
}
