package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"ahonbotto-dx/internal/markov"
	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/internal/storage"
	"ahonbotto-dx/internal/text"
	d "github.com/disgoorg/disgo/discord"
)

type routeAudio struct{}

func (routeAudio) Play(ctx context.Context, _, _ string, _ player.Track, _ func() bool) error {
	<-ctx.Done()
	return ctx.Err()
}

func (routeAudio) Disconnect(context.Context, string) error { return nil }

type routeVideos struct{}

var errRouteProvider = errors.New("provider unavailable")

func (routeVideos) Search(_ context.Context, query string) ([]player.Track, error) {
	switch query {
	case "music":
		return []player.Track{{ID: "aaaaaaaaaaa", Title: "First"}, {ID: "bbbbbbbbbbb", Title: "Second"}}, nil
	case "empty":
		return nil, nil
	default:
		return nil, errRouteProvider
	}
}

func (routeVideos) Resolve(_ context.Context, id string) (player.Track, error) {
	title := map[string]string{"aaaaaaaaaaa": "First", "bbbbbbbbbbb": "Second"}[id]
	if title == "" {
		return player.Track{}, errRouteProvider
	}
	return player.Track{ID: id, Title: title, Duration: time.Minute}, nil
}

func (routeVideos) Stream(context.Context, string) (io.ReadCloser, error) {
	return nil, errRouteProvider
}

type routeHistory struct{}

func (routeHistory) Fetch(_ context.Context, guild, channel, before string, _ int) ([]markov.Message, error) {
	if before != "" {
		return nil, nil
	}
	return []markov.Message{{Guild: guild, Channel: channel, ID: "100", Timestamp: 1000, Text: "synthetic sentence"}}, nil
}

type routeFixture struct {
	*Handler
	store   *storage.Store
	imports []string
}

func newRouteFixture(t *testing.T) *routeFixture {
	t.Helper()
	db, err := storage.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	m := media.New(routeVideos{}, db, t.TempDir(), 0, 0)
	p := player.New(routeAudio{}, m)
	t.Cleanup(func() {
		if err := p.Close(context.Background()); err != nil {
			t.Error(err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	f := &routeFixture{store: db, Handler: &Handler{
		Player: p, Media: m, Markov: markov.New(db, routeHistory{}, markov.Config{}),
	}}
	f.Import = func(guild string) {
		f.imports = append(f.imports, guild)
		if err := f.Markov.Import(t.Context(), guild); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func routeRequest(name, voice string, args map[string]any) request {
	r := request{guild: "1", channel: "2", user: "3", id: "1777", avatar: "https://example.invalid/avatar", name: name, options: map[string]d.SlashCommandOption{}}
	r.currentVoice = func() string { return voice }
	r.currentBot = func() string { return voice }
	for k, v := range args {
		raw, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		r.options[k] = d.SlashCommandOption{Name: k, Value: raw}
	}
	return r
}

func (f *routeFixture) run(t *testing.T, r request) text.Response {
	t.Helper()
	got, err := f.handle(t.Context(), r)
	if err != nil {
		t.Fatalf("/%s: %v", r.name, err)
	}
	return got
}

func TestRouteText(t *testing.T) {
	f := newRouteFixture(t)
	run := func(name string, args map[string]any) text.Response { return f.run(t, routeRequest(name, "", args)) }
	if got := run("about", nil); got.Title != "Ahonbotto DX" || got.ThumbnailURL != "https://example.invalid/avatar" {
		t.Errorf("about: %+v", got)
	}
	if got := run("avatar", nil); got.ImageURL != "https://example.invalid/avatar?size=1024" {
		t.Errorf("avatar: %+v", got)
	}
	if got := run("karen", nil); got.Attachment != "karen.png" || got.ImageURL != "attachment://karen.png" {
		t.Errorf("karen: %+v", got)
	}
	if got := run("rola", nil); got.Content != "<@3>, Triplos! (1777)" {
		t.Errorf("rola: %+v", got)
	}
	help := run("help", nil)
	for _, c := range catalog() {
		usage := run("usage", map[string]any{"command": c.Name})
		if c.Name == "markov" {
			if strings.Contains(help.Description, "/markov") || !strings.Contains(usage.Description, "desconhecido") {
				t.Errorf("hidden command exposed: %+v %+v", help, usage)
			}
			continue
		}
		if !strings.Contains(help.Description, "/"+c.Name) || usage.Title != strings.TrimSpace("/"+c.Name+" "+c.Usage) {
			t.Errorf("missing /%s: %+v %+v", c.Name, help, usage)
		}
	}
}

func TestRouteMarkovGuildMembers(t *testing.T) {
	f := newRouteFixture(t)
	ctx := t.Context()
	r := routeRequest("markov", "", nil)
	if got := f.run(t, r); !strings.Contains(got.Content, "Markov ativado") {
		t.Fatal(got)
	}
	chains, err := f.store.Enabled(ctx)
	if err != nil || len(chains) != 1 || chains[0].Guild != r.guild || chains[0].Channel != r.channel {
		t.Fatalf("enabled: %+v, %v", chains, err)
	}
	rows, err := f.store.Sentences(ctx, chains[0].ID, 10)
	if err != nil || len(rows) != 1 || rows[0].Text != "synthetic sentence" {
		t.Fatalf("import: %+v, %v", rows, err)
	}
	// Legacy toggle is guild-wide and needs no elevated permission.
	r.user, r.channel = "8", "9"
	if got := f.run(t, r); !strings.Contains(got.Content, "Markov desativado") {
		t.Fatal(got)
	}
	if len(f.imports) != 1 || f.imports[0] != r.guild {
		t.Errorf("imports: %v", f.imports)
	}
	if enabled, err := f.store.Enabled(ctx); err != nil || len(enabled) != 0 {
		t.Errorf("enabled: %+v, %v", enabled, err)
	}
	if rows, err := f.store.Sentences(ctx, chains[0].ID, 10); err != nil || len(rows) != 0 {
		t.Errorf("purge: %+v, %v", rows, err)
	}
}

func TestRouteSearchSelectionScope(t *testing.T) {
	f := newRouteFixture(t)
	got := f.run(t, routeRequest("search", "", map[string]any{"query": "music"}))
	if got.Title != "/select · 2 min" || got.Description != "**1** → First\n**2** → Second\n" {
		t.Fatal(got)
	}
	pick := routeRequest("select", "4", map[string]any{"number": 2, "times": 2, "autoplay": true})
	otherUser, otherGuild := pick, pick
	otherUser.user = "5"
	otherGuild.guild = "6"
	for _, r := range []request{otherUser, otherGuild, routeRequest("select", "4", map[string]any{"number": 3})} {
		if got := f.run(t, r); !strings.Contains(got.Content, "Faça /search") || f.Player.Playing(r.guild).Channel != "" {
			t.Fatalf("unexpected selection: %+v", got)
		}
	}
	if got := f.run(t, pick); got.Content != "Na fila · Second × 2" {
		t.Fatal(got)
	}
	if s := f.Player.Playing(pick.guild); s.Channel != "4" || s.Current == nil || s.Current.ID != "bbbbbbbbbbb" || s.Queued != 1 || !s.Autoplay {
		t.Fatalf("selected: %+v", s)
	}
}

func TestRouteEnqueueAutoplay(t *testing.T) {
	for _, name := range []string{"queue", "select"} {
		t.Run(name, func(t *testing.T) {
			f := newRouteFixture(t)
			f.run(t, routeRequest("queue", "4", map[string]any{"video": "aaaaaaaaaaa", "autoplay": true}))
			opts := map[string]any{"video": "aaaaaaaaaaa"}
			if name == "select" {
				opts = map[string]any{"number": 1}
			}
			check := func(queued int, autoplay bool) {
				t.Helper()
				if name == "select" {
					f.run(t, routeRequest("search", "", map[string]any{"query": "music"}))
				}
				f.run(t, routeRequest(name, "4", opts))
				if s := f.Player.Playing("1"); s.Queued != queued || s.Autoplay != autoplay {
					t.Fatalf("options %v: %+v", opts, s)
				}
			}
			check(1, true)
			opts["autoplay"] = false
			check(2, false)
		})
	}
}

func TestRouteGuildControls(t *testing.T) {
	for _, voice := range []string{"", "5", "4"} {
		t.Run("voice="+voice, func(t *testing.T) {
			f := newRouteFixture(t)
			queue := routeRequest("queue", "4", map[string]any{"video": "https://youtu.be/aaaaaaaaaaa", "times": 2, "autoplay": true})
			if got := f.run(t, queue); got.Content != "Na fila · First × 2" {
				t.Fatal(got)
			}
			// A different member may control the guild player from the same channel.
			control := func(name, guild string) text.Response {
				r := routeRequest(name, voice, nil)
				r.guild, r.user = guild, "7"
				return f.run(t, r)
			}
			for _, name := range []string{"playing", "pause", "next", "autoplay", "stop"} {
				if got := control(name, "9"); got.Content != "Nenhuma reprodução disponível neste canal de voz." {
					t.Errorf("other guild /%s: %+v", name, got)
				}
			}
			if voice != "4" {
				before := f.Player.Playing("1")
				for _, name := range []string{"playing", "pause", "next", "autoplay", "stop"} {
					got := control(name, "1")
					if got != (text.Response{Content: "Nenhuma reprodução disponível neste canal de voz."}) {
						t.Errorf("/%s exposed playback: %+v", name, got)
					}
					if after := f.Player.Playing("1"); !reflect.DeepEqual(before, after) {
						t.Fatalf("/%s changed playback: %+v", name, after)
					}
				}
				return
			}
			if got := control("playing", "1"); got.Title != "▶ First" || got.Description != "Fila: 1 · Autoplay: true · 1m0s" || got.URL != "https://www.youtube.com/watch?v=aaaaaaaaaaa" || got.ThumbnailURL != "https://i.ytimg.com/vi/aaaaaaaaaaa/hqdefault.jpg" {
				t.Fatal(got)
			}
			if got := control("pause", "1"); got.Title != "⏸ First" || !f.Player.Playing("1").Paused {
				t.Fatal(got)
			}
			if got := control("pause", "1"); got.Title != "▶ First" || f.Player.Playing("1").Paused {
				t.Fatal(got)
			}
			if got := control("autoplay", "1"); !strings.Contains(got.Description, "Autoplay: false") || f.Player.Playing("1").Autoplay {
				t.Fatal(got)
			}
			if got := control("next", "1"); got.Content != "Faixa pulada." || f.Player.Playing("1").Queued != 0 || f.Player.Playing("1").Current == nil {
				t.Fatal(got)
			}
			if got := control("stop", "1"); got.Content != "Fila encerrada." || f.Player.Playing("1").Channel != "" {
				t.Fatal(got)
			}
		})
	}
}

func TestRouteClips(t *testing.T) {
	for name, file := range clips {
		t.Run(name, func(t *testing.T) {
			f := newRouteFixture(t)
			args := map[string]any{"volume": 100}
			volume := 100
			if name == "ayaya" {
				args = nil
				volume = 1
			}
			got := f.run(t, routeRequest(name, "4", args))
			title, want := name, "Na fila · "+name+" × 1"
			if name == "ayaya" {
				title, want = "AYAYA! AYAYA! AYAYA! AYAYA!", "https://tenor.com/2F3R.gif"
			}
			if got.Content != want {
				t.Errorf("reply: %+v", got)
			}
			s := f.Player.Playing("1")
			if s.Current == nil || *s.Current != (player.Track{Title: title, Local: file, Volume: volume}) || s.Channel != "4" || s.Queued != 0 || s.Autoplay {
				t.Fatalf("clip: %+v, state: %+v", s.Current, s)
			}
			if got := f.run(t, routeRequest("pause", "4", nil)); got.Content != "Não é possível pausar este áudio." || f.Player.Playing("1").Paused {
				t.Fatal(got)
			}
		})
	}
}

func TestRouteEnqueueRequiresVoice(t *testing.T) {
	f := newRouteFixture(t)
	f.run(t, routeRequest("search", "", map[string]any{"query": "music"}))
	requests := []request{
		routeRequest("queue", "", map[string]any{"video": "bbbbbbbbbbb"}),
		routeRequest("select", "", map[string]any{"number": 2}),
	}
	for name := range clips {
		requests = append(requests, routeRequest(name, "", nil))
	}
	for _, voice := range []string{"", "5"} {
		if voice != "" {
			f.run(t, routeRequest("queue", "4", map[string]any{"video": "aaaaaaaaaaa"}))
		}
		for _, r := range requests {
			r.currentVoice = func() string { return voice }
			if got := f.run(t, r); got.Content != joinVoice {
				t.Errorf("/%s voice=%q: %+v", r.name, voice, got)
			}
			s := f.Player.Playing(r.guild)
			if s.Queued != 0 || (voice == "" && s.Channel != "") || (voice != "" && (s.Channel != "4" || s.Current == nil || s.Current.ID != "aaaaaaaaaaa")) {
				t.Fatalf("/%s changed playback: %+v", r.name, s)
			}
		}
	}
}

func TestRouteInvalidRequests(t *testing.T) {
	f := newRouteFixture(t)
	guild, channel, user := routeRequest("markov", "", nil), routeRequest("markov", "", nil), routeRequest("markov", "", nil)
	guild.guild, channel.channel, user.user = "", "", ""
	for _, r := range []request{
		guild, channel, user, routeRequest("unknown", "4", nil),
		routeRequest("usage", "", nil),
		routeRequest("search", "", map[string]any{"query": strings.Repeat("á", 501)}),
		routeRequest("queue", "4", map[string]any{"video": nil}),
		routeRequest("queue", "4", map[string]any{"video": "aaaaaaaaaaa", "times": 0}),
		routeRequest("queue", "4", map[string]any{"video": "aaaaaaaaaaa", "times": 101}),
		routeRequest("queue", "4", map[string]any{"video": "aaaaaaaaaaa", "autoplay": "true"}),
		routeRequest("select", "4", nil),
		routeRequest("select", "4", map[string]any{"number": 7}),
		routeRequest("select", "4", map[string]any{"number": 1.5}),
		routeRequest("yee", "4", map[string]any{"volume": 0}),
		routeRequest("yee", "4", map[string]any{"volume": 101}),
		routeRequest("yee", "4", map[string]any{"volume": "10"}),
	} {
		if _, err := f.handle(t.Context(), r); !errors.Is(err, invalid) {
			t.Errorf("%+v: got %v, want invalid", r, err)
		}
	}
	if len(f.imports) != 0 || f.Player.Playing("1").Channel != "" {
		t.Fatal("invalid request started import or playback")
	}
}

func TestRouteProviderErrors(t *testing.T) {
	f := newRouteFixture(t)
	if got := f.run(t, routeRequest("search", "", map[string]any{"query": "empty"})); got.Content != "Nenhum resultado." {
		t.Fatal(got)
	}
	if got := f.run(t, routeRequest("queue", "4", map[string]any{"video": "bad-id"})); !strings.Contains(got.Content, "Informe um vídeo") {
		t.Fatal(got)
	}
	for _, r := range []request{
		routeRequest("search", "", map[string]any{"query": "failure"}),
		routeRequest("queue", "4", map[string]any{"video": "ccccccccccc"}),
	} {
		if _, err := f.handle(t.Context(), r); !errors.Is(err, errRouteProvider) {
			t.Errorf("/%s: got %v, want provider failure", r.name, err)
		}
	}
	if s := f.Player.Playing("1"); s.Channel != "" {
		t.Fatalf("unexpected playback: %+v", s)
	}
}

type blockedRouteVideos struct {
	routeVideos
	started, release chan struct{}
}

func (v blockedRouteVideos) Resolve(ctx context.Context, id string) (player.Track, error) {
	close(v.started)
	select {
	case <-v.release:
		return v.routeVideos.Resolve(ctx, id)
	case <-ctx.Done():
		return player.Track{}, ctx.Err()
	}
}

func TestClipCallerMoved(t *testing.T) {
	f := newRouteFixture(t)
	r := routeRequest("yee", "4", nil)
	voice := "4"
	r.currentVoice = func() string { v := voice; voice = "5"; return v }
	if got := f.run(t, r); got.Content != joinVoice || f.Player.Playing("1").Channel != "" {
		t.Fatal(got)
	}
}
