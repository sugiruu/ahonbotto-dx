package discord

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ahonbotto-dx/internal/markov"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

type historyTransport func(*http.Request) string

func (f historyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(f(r))), Request: r}, nil
}

type historyKey struct{}

func historyClient(t *testing.T, handle historyTransport) *bot.Client {
	httpClient := &http.Client{Transport: historyTransport(func(r *http.Request) string {
		if r.Context().Value(historyKey{}) != t {
			t.Fatal("missing caller context")
		}
		return handle(r)
	})}
	client := rest.NewClient("synthetic", rest.WithHTTPClient(httpClient))
	t.Cleanup(func() { client.Close(context.Background()) })
	return &bot.Client{Rest: rest.New(client)}
}

const historyChannel = `{"type":0,"id":"12","guild_id":"11"}`

func TestHistoryFetch(t *testing.T) {
	ctx := context.WithValue(t.Context(), historyKey{}, t)
	calls := 0
	h := History{Client: historyClient(t, func(r *http.Request) string {
		calls++
		if r.Method != "GET" {
			t.Fatal(r.Method)
		}
		if strings.HasSuffix(r.URL.Path, "/channels/12") {
			return historyChannel
		}
		if !strings.HasSuffix(r.URL.Path, "/channels/12/messages") {
			t.Fatal(r.URL.Path)
		}
		switch r.URL.RawQuery {
		case "before=50&limit=2":
			return `[{"id":"49","channel_id":"12","content":"sample","author":{"bot":true},"timestamp":"2024-01-01T00:00:00.123Z","embeds":[{}]}, {"id":"48","channel_id":"12","guild_id":"11"}]`
		case "limit=100":
			return "[]"
		default:
			t.Fatal(r.URL.RawQuery)
			return ""
		}
	})}
	page, err := h.Fetch(ctx, "11", "12", "50", 2)
	if err != nil || len(page) != 2 || page[0] != (markov.Message{Guild: "11", Channel: "12", ID: "49", Text: "sample", Timestamp: 1704067200123, Bot: true, Embeds: true}) || page[1].ID != "48" {
		t.Fatalf("page %v, error %v", page, err)
	}
	page, err = h.Fetch(ctx, "11", "12", "", 101)
	if err != nil || len(page) != 0 || calls != 4 {
		t.Fatalf("empty page %v, error %v, requests %d", page, err, calls)
	}
}

func TestHistoryIsolation(t *testing.T) {
	for _, tc := range []struct{ name, channel, page string }{
		{"foreign channel", `{"type":0,"id":"12","guild_id":"99"}`, ""},
		{"wrong channel ID", `{"type":0,"id":"13","guild_id":"11"}`, ""},
		{"foreign message", historyChannel, `[{"id":"1","channel_id":"12"},{"id":"2","channel_id":"12","guild_id":"99"}]`},
		{"other channel", historyChannel, `[{"id":"1","channel_id":"13"}]`},
		{"decode failure", historyChannel, "{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(t.Context(), historyKey{}, t)
			h := History{Client: historyClient(t, func(r *http.Request) string {
				if strings.HasSuffix(r.URL.Path, "/channels/12") {
					return tc.channel
				}
				if tc.page == "" {
					t.Fatal("requested history before verifying channel")
				}
				return tc.page
			})}
			if page, err := h.Fetch(ctx, "11", "12", "", 100); err == nil || len(page) != 0 {
				t.Fatalf("page %v, error %v", page, err)
			}
		})
	}
}

func TestHistoryInvalidInput(t *testing.T) {
	h := History{}
	for _, args := range [][3]string{{"0", "12", ""}, {"11", "bad", ""}, {"11", "12", "-1"}, {"11", "12", "0"}} {
		if _, err := h.Fetch(t.Context(), args[0], args[1], args[2], 100); err == nil {
			t.Fatal(args)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.Fetch(ctx, "11", "12", "", 100); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type learningStore struct {
	markov.Store
	rows []markov.Sentence
}

func (s *learningStore) Toggle(_ context.Context, guild, channel string) (markov.Chain, error) {
	return markov.Chain{ID: 1, Guild: guild, Channel: channel, Enabled: true}, nil
}

func (s *learningStore) Append(_ context.Context, _ markov.Chain, rows []markov.Sentence, _ int) error {
	s.rows = append(s.rows, rows...)
	return nil
}

func TestLearnGuildMessage(t *testing.T) {
	ctx := context.WithValue(t.Context(), historyKey{}, t)
	store := &learningStore{}
	svc := markov.New(store, nil, markov.Config{Limit: 1, MinWords: 1, MaxWords: 1, MinIncrease: 100, MaxIncrease: 100})
	if _, err := svc.Toggle(ctx, "11", "12"); err != nil {
		t.Fatal(err)
	}
	sent := 0
	client := historyClient(t, func(r *http.Request) string {
		sent++
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/channels/12/messages") {
			t.Fatal(r.Method, r.URL.Path)
		}
		var body discord.MessageCreate
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		a := body.AllowedMentions
		if body.Content != "@everyone" || a == nil || a.Parse == nil || len(a.Parse)+len(a.Users)+len(a.Roles) != 0 || a.RepliedUser {
			t.Fatalf("unsafe reply %+v", body)
		}
		if sent > 1 {
			return "{"
		}
		return "{}"
	})
	guild := snowflake.ID(11)
	e := &events.GuildMessageCreate{GenericGuildMessage: &events.GenericGuildMessage{
		GenericEvent: events.NewGenericEvent(client, 0, 0), GuildID: 11, ChannelID: 12, MessageID: 13,
		Message: discord.Message{GuildID: &guild, ChannelID: 12, ID: 13, Content: "@everyone", CreatedAt: time.UnixMilli(1234)},
	}}
	guild = 99
	if err := Learn(ctx, svc, e); err == nil {
		t.Fatal("accepted conflicting guild")
	}
	guild = 11
	e.Message.ChannelID = 14
	if err := Learn(ctx, svc, e); err == nil {
		t.Fatal("accepted conflicting channel")
	}
	e.Message.ChannelID = 12
	e.Message.Author.Bot = true
	if err := Learn(ctx, svc, e); err != nil {
		t.Fatal(err)
	}
	if sent != 0 || len(store.rows) != 0 {
		t.Fatal("learned or replied to excluded message")
	}
	e.Message.Author.Bot = false
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := Learn(canceled, svc, e); !errors.Is(err, context.Canceled) || sent != 0 || len(store.rows) != 0 {
		t.Fatal("canceled event processed", err)
	}
	if err := Learn(ctx, svc, e); err != nil {
		t.Fatal(err)
	}
	if sent != 1 || !slices.Equal(store.rows, []markov.Sentence{{ID: "13", Text: "@everyone", Timestamp: 1234}}) {
		t.Fatal(sent, store.rows)
	}
	e.MessageID, e.Message.ID = 14, 14
	if err := Learn(ctx, svc, e); err == nil || sent != 2 {
		t.Fatal("expected reply decoding error", err)
	}
}
