package discord

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/resources"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

const interactionGuild = `"guild_id":"11","channel":{"type":0,"id":"12"},"member":{"user":{"id":"13","avatar":"caller"}}`

type interactionREST struct {
	rest.Rest
	t                 *testing.T
	deferred, private bool
	deferErr, editErr error
	reply             *d.MessageUpdate
}

func (r *interactionREST) deferResponse(kind d.InteractionResponseType, data d.InteractionResponseData, _ ...rest.RequestOpt) error {
	if r.deferred || kind != d.InteractionResponseTypeDeferredCreateMessage {
		r.t.Fatalf("expected one defer, got type %v, data %+v, already deferred %t", kind, data, r.deferred)
	}
	if r.private {
		m, ok := data.(d.MessageCreate)
		if !ok || m.Flags != d.MessageFlagEphemeral {
			r.t.Fatal("playback reply visible to text channel")
		}
	} else if data != nil {
		r.t.Fatalf("unexpected defer data: %+v", data)
	}
	r.deferred = true
	return r.deferErr
}

func (r *interactionREST) UpdateInteractionResponse(app snowflake.ID, token string, m d.MessageUpdate, _ ...rest.RequestOpt) (*d.Message, error) {
	if !r.deferred || r.deferErr != nil || r.reply != nil || app != 21 || token != "synthetic" {
		r.t.Fatalf("unexpected original response edit for app %d", app)
	}
	a := m.AllowedMentions
	if a == nil || a.Parse == nil || len(a.Parse)+len(a.Roles)+len(a.Users) != 0 || a.RepliedUser {
		r.t.Fatalf("unsafe allowed mentions: %+v", a)
	}
	r.reply = &m
	return &d.Message{ID: 99}, r.editErr
}

type interactionCache struct {
	cache.Caches
	api      *interactionREST
	voice    *snowflake.ID
	botVoice *snowflake.ID
	self     *d.OAuth2User
}

func (c *interactionCache) VoiceState(guild, user snowflake.ID) (d.VoiceState, bool) {
	if guild == 11 && user == 21 {
		return d.VoiceState{ChannelID: c.botVoice}, c.botVoice != nil
	}
	if !c.api.deferred || c.api.deferErr != nil || guild != 11 || user != 13 {
		c.api.t.Fatalf("unexpected voice lookup for %d/%d", guild, user)
	}
	return d.VoiceState{ChannelID: c.voice}, c.voice != nil
}

func (c *interactionCache) SelfUser() (d.OAuth2User, bool) {
	if c.self == nil {
		return d.OAuth2User{}, false
	}
	return *c.self, true
}

func interactionEvent(t *testing.T, id, scope, data string) (*events.ApplicationCommandInteractionCreate, *interactionREST, *interactionCache) {
	t.Helper()
	api := &interactionREST{t: t}
	caches := &interactionCache{api: api, self: &d.OAuth2User{User: d.User{ID: 21}}}
	e := &events.ApplicationCommandInteractionCreate{
		GenericEvent: events.NewGenericEvent(&bot.Client{Rest: api, Caches: caches}, 1, 0),
		Respond:      api.deferResponse,
	}
	raw := `{"type":2,"application_id":"21","token":"synthetic","id":"` + id + `",` + scope + `,"data":` + data + `}`
	if err := json.Unmarshal([]byte(raw), &e.ApplicationCommandInteraction); err != nil {
		t.Fatal(err)
	}
	if cmd, ok := e.Data.(d.SlashCommandInteractionData); ok {
		switch cmd.CommandName() {
		case "play", "player", "search", "playing", "pause", "autoplay", "stop", "next", "queue", "select", "yee", "yeexp", "jeff", "seinfeld", "ayaya":
			api.private = true
		}
	}
	return e, api, caches
}

func (r *interactionREST) content(want string) {
	r.t.Helper()
	if r.reply == nil || r.reply.Content == nil {
		r.t.Fatal("missing response content")
	}
	if got := *r.reply.Content; got != want {
		r.t.Fatalf("content %q, want %q", got, want)
	}
}

func (r *interactionREST) embed() d.Embed {
	r.t.Helper()
	if r.reply == nil || r.reply.Embeds == nil || len(*r.reply.Embeds) != 1 {
		r.t.Fatal("expected one embed")
	}
	return (*r.reply.Embeds)[0]
}

func TestInteractionRola(t *testing.T) {
	e, api, _ := interactionEvent(t, "1777", interactionGuild, `{"type":1,"name":"rola"}`)
	if err := new(Handler).Interaction(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	api.content("Triplos! (1777)")
}

func TestInteractionRolaWithText(t *testing.T) {
	e, api, _ := interactionEvent(t, "1777", interactionGuild, `{"type":1,"name":"rola","options":[{"type":3,"name":"texto","value":"se der triplos\n@everyone paga a pizza"}]}`)
	if err := new(Handler).Interaction(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	api.content("> se der triplos\n> @everyone paga a pizza\nTriplos! (1777)")
}

func TestInteractionAvatars(t *testing.T) {
	hash := "botavatar"
	botUser := &d.OAuth2User{User: d.User{ID: 14, Avatar: &hash}}
	for _, tc := range []struct {
		name, data string
		self       *d.OAuth2User
		path       string
		thumbnail  bool
	}{
		{"caller", `{"type":1,"name":"avatar"}`, nil, "/avatars/13/caller.", false},
		{"target", `{"type":1,"name":"avatar","options":[{"type":6,"name":"user","value":"15"}],"resolved":{"users":{"15":{"id":"15","avatar":"target"}}}}`, nil, "/avatars/15/target.", false},
		{"cached bot", `{"type":1,"name":"about"}`, botUser, "/avatars/14/botavatar.", true},
		{"uncached bot", `{"type":1,"name":"about"}`, nil, "/avatars/13/caller.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, api, caches := interactionEvent(t, "22", interactionGuild, tc.data)
			caches.self = tc.self
			if err := new(Handler).Interaction(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			embed := api.embed()
			image := embed.Image
			if tc.thumbnail {
				image = embed.Thumbnail
			}
			if image == nil || !strings.Contains(image.URL, tc.path) || (!tc.thumbnail && !strings.Contains(image.URL, "size=1024")) {
				t.Fatalf("unexpected avatar: %+v", image)
			}
		})
	}
}

func TestInteractionAttachment(t *testing.T) {
	e, api, _ := interactionEvent(t, "22", interactionGuild, `{"type":1,"name":"karen"}`)
	if err := new(Handler).Interaction(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	image := api.embed().Image
	files := api.reply.Files
	if image == nil || image.URL != "attachment://karen.png" || len(files) != 1 || files[0].Name != "karen.png" {
		t.Fatalf("image %+v, files %+v", image, files)
	}
	want, err := resources.FS.ReadFile("images/karen.png")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(files[0].Reader)
	if err != nil || len(got) == 0 || !bytes.Equal(got, want) {
		t.Fatalf("attachment mismatch: %d bytes, %v", len(got), err)
	}
}

func TestInteractionInvalidContext(t *testing.T) {
	for _, tc := range []struct{ name, id, scope string }{
		{"DM", "22", `"channel":{"type":1,"id":"12"},"user":{"id":"13"}`},
		{"zero guild", "22", strings.Replace(interactionGuild, "11", "0", 1)},
		{"missing channel", "22", `"guild_id":"11","member":{"user":{"id":"13"}}`},
		{"zero channel", "22", strings.Replace(interactionGuild, "12", "0", 1)},
		{"missing member", "22", `"guild_id":"11","channel":{"type":0,"id":"12"},"user":{"id":"13"}`},
		{"zero user", "22", strings.Replace(interactionGuild, "13", "0", 1)},
		{"zero interaction", "0", interactionGuild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, api, _ := interactionEvent(t, tc.id, tc.scope, `{"type":1,"name":"help"}`)
			checkInvalidInteraction(t, e, api)
		})
	}
}

func checkInvalidInteraction(t *testing.T, e *events.ApplicationCommandInteractionCreate, api *interactionREST) {
	t.Helper()
	if err := new(Handler).Interaction(t.Context(), e); !errors.Is(err, invalid) {
		t.Fatalf("expected invalid command, got %v", err)
	}
	api.content("Confira os argumentos com /usage e use o comando em um servidor.")
}

func TestInteractionInvalidCommand(t *testing.T) {
	for _, tc := range []struct{ name, data string }{
		{"blank roll", `{"type":1,"name":"rola","options":[{"type":3,"name":"texto","value":"  "}]}`},
		{"unknown slash", `{"type":1,"name":"obsolete"}`},
		{"missing argument", `{"type":1,"name":"usage"}`},
		{"blank", `{"type":1,"name":"usage","options":[{"type":3,"name":"command","value":"   "}]}`},
		{"too long", `{"type":1,"name":"usage","options":[{"type":3,"name":"command","value":"` + strings.Repeat("á", 501) + `"}]}`},
		{"null user", `{"type":1,"name":"avatar","options":[{"type":6,"name":"user","value":null}]}`},
		{"numeric user", `{"type":1,"name":"avatar","options":[{"type":4,"name":"user","value":15}]}`},
		{"bad snowflake", `{"type":1,"name":"avatar","options":[{"type":6,"name":"user","value":"abc"}]}`},
		{"zero target", `{"type":1,"name":"avatar","options":[{"type":6,"name":"user","value":"0"}],"resolved":{"users":{"0":{"id":"0"}}}}`},
		{"unresolved", `{"type":1,"name":"avatar","options":[{"type":6,"name":"user","value":"15"}]}`},
		{"string count", `{"type":1,"name":"play","options":[{"type":3,"name":"query","value":"abcdefghijk"},{"type":3,"name":"times","value":"2"}]}`},
		{"string boolean", `{"type":1,"name":"play","options":[{"type":3,"name":"query","value":"abcdefghijk"},{"type":3,"name":"autoplay","value":"true"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, api, caches := interactionEvent(t, "22", interactionGuild, tc.data)
			channel := snowflake.ID(42)
			caches.voice = &channel
			checkInvalidInteraction(t, e, api)
		})
	}
}

func TestInteractionIgnored(t *testing.T) {
	for _, data := range []string{`{"type":2,"name":"avatar","target_id":"15"}`, `{"type":3,"name":"help","target_id":"16"}`} {
		e, api, _ := interactionEvent(t, "22", interactionGuild, data)
		if err := new(Handler).Interaction(t.Context(), e); err != nil || api.deferred || api.reply != nil {
			t.Fatalf("non-slash interaction handled: %v", err)
		}
	}
}

func TestInteractionErrors(t *testing.T) {
	failure := errors.New("synthetic REST failure")
	t.Run("defer", func(t *testing.T) {
		e, api, _ := interactionEvent(t, "22", interactionGuild, `{"type":1,"name":"help"}`)
		api.deferErr = failure
		if err := new(Handler).Interaction(t.Context(), e); !errors.Is(err, failure) || api.reply != nil {
			t.Fatalf("expected defer failure alone, got %v", err)
		}
	})
	t.Run("edit", func(t *testing.T) {
		e, api, _ := interactionEvent(t, "22", interactionGuild, `{"type":1,"name":"rola"}`)
		api.editErr = failure
		if err := new(Handler).Interaction(t.Context(), e); !errors.Is(err, failure) {
			t.Fatalf("expected edit failure, got %v", err)
		}
		api.content("Duplos! (22)")
	})
	t.Run("command and edit", func(t *testing.T) {
		e, api, caches := interactionEvent(t, "22", interactionGuild, `{"type":1,"name":"play","options":[{"type":3,"name":"query","value":"test"}]}`)
		caches.voice = new(snowflake.ID(42))
		api.editErr = failure
		h := newRouteFixture(t).Handler
		err := h.Interaction(t.Context(), e)
		if !errors.Is(err, errRouteProvider) || !errors.Is(err, failure) {
			t.Fatalf("expected both failures, got %v", err)
		}
		api.content(searchFailure)
	})
}

func TestInteractionOutsideVoice(t *testing.T) {
	for _, tc := range []struct {
		name    string
		channel *snowflake.ID
	}{
		{"missing state", nil},
		{"zero channel", new(snowflake.ID)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, api, caches := interactionEvent(t, "22", interactionGuild, `{"type":1,"name":"yee"}`)
			caches.voice = tc.channel
			if err := new(Handler).Interaction(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			api.content(joinVoice)
		})
	}
}

func TestInteractionVoiceChangeDuringResolution(t *testing.T) {
	original, other := snowflake.ID(42), snowflake.ID(43)
	const data = `{"type":1,"name":"play","options":[{"type":3,"name":"query","value":"aaaaaaaaaaa"}]}`
	for _, tc := range []struct {
		name    string
		channel *snowflake.ID
	}{
		{"left", nil},
		{"switched", &other},
		{"stayed", &original},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t)
			videos := blockedRouteVideos{started: make(chan struct{}), release: make(chan struct{})}
			f.Media = media.New(videos, f.store, t.TempDir(), 0, 0)
			e, api, caches := interactionEvent(t, "22", interactionGuild, data)
			caches.voice = &original
			go func() {
				select {
				case <-videos.started:
					caches.voice = tc.channel
					close(videos.release)
				case <-t.Context().Done():
				}
			}()
			if err := f.Interaction(t.Context(), e); err != nil {
				t.Fatal(err)
			}
			s := f.Player.Playing("11")
			if tc.channel == &original {
				api.content("Na fila · First × 1")
				if s.Channel != "42" || s.Current == nil || s.Current.ID != "aaaaaaaaaaa" {
					t.Fatalf("expected playback in original channel: %+v", s)
				}
				return
			}
			if s.Channel != "" || s.Current != nil || s.Queued != 0 {
				t.Errorf("voice change started playback: %+v", s)
			}
			api.content(joinVoice)
		})
	}
}

func TestInteractionPrivatePlayback(t *testing.T) {
	f := newRouteFixture(t)
	r := routeRequest("play", "42", map[string]any{"query": "aaaaaaaaaaa"})
	r.guild = "11"
	f.run(t, r)
	e, api, caches := interactionEvent(t, "22", interactionGuild, `{"type":1,"name":"player"}`)
	voice := snowflake.ID(42)
	caches.voice = &voice
	caches.botVoice = &voice
	if err := f.Interaction(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if got := api.embed(); !strings.Contains(got.Title, "First") || api.reply.Components == nil {
		t.Fatal(got)
	}
}

func TestPrivateSearch(t *testing.T) {
	f := newRouteFixture(t)
	e, api, caches := interactionEvent(t, "22", interactionGuild, `{"type":1,"name":"play","options":[{"type":3,"name":"query","value":"music"}]}`)
	caches.voice = new(snowflake.ID(42))
	if err := f.Interaction(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if api.reply.Components == nil || len(*api.reply.Components) == 0 {
		t.Fatal("missing search results")
	}
}

func TestVoiceAuthorizationRequiresCurrentBotState(t *testing.T) {
	f := newRouteFixture(t)
	r := routeRequest("play", "42", map[string]any{"query": "aaaaaaaaaaa"})
	r.guild = "11"
	f.run(t, r)
	for _, botVoice := range []*snowflake.ID{nil, new(snowflake.ID(43))} {
		e, api, c := interactionEvent(t, "22", interactionGuild, `{"type":1,"name":"stop"}`)
		c.voice = new(snowflake.ID(42))
		c.botVoice = botVoice
		if err := f.Interaction(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		api.content("Nenhuma reprodução disponível neste canal de voz.")
		if f.Player.Playing("11").Channel != "42" {
			t.Fatal("stale control applied")
		}
	}
}

func TestCachedPlaybackCommands(t *testing.T) {
	for _, tc := range []struct{ data, want string }{
		{`{"type":1,"name":"search"}`, playHint},
		{`{"type":1,"name":"select"}`, playHint},
		{`{"type":1,"name":"queue","options":[{"type":3,"name":"video","value":"aaaaaaaaaaa"}]}`, playHint},
		{`{"type":1,"name":"playing"}`, "Use /player para ver e controlar a reprodução."},
	} {
		e, api, _ := interactionEvent(t, "22", interactionGuild, tc.data)
		if err := new(Handler).Interaction(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		api.content(tc.want)
	}
}
