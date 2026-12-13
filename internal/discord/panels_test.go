package discord

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"ahonbotto-dx/internal/player"

	d "github.com/disgoorg/disgo/discord"
)

func checkPanel(t *testing.T, m d.MessageUpdate) (d.Embed, map[string]d.ButtonComponent) {
	t.Helper()
	if a := m.AllowedMentions; a == nil || a.Parse == nil || len(a.Parse)+len(a.Users)+len(a.Roles) != 0 || a.RepliedUser {
		t.Fatalf("unsafe mentions: %+v", a)
	}
	if m.Content == nil || *m.Content != "" || m.Embeds == nil || len(*m.Embeds) != 1 || m.Components == nil {
		t.Fatalf("incomplete update: %+v", m)
	}
	embed := (*m.Embeds)[0]
	checkPanelText(t, embed.Title, 256)
	if embed.Description != "" {
		checkPanelText(t, embed.Description, 4096)
	}
	buttons := make(map[string]d.ButtonComponent)
	for _, layout := range *m.Components {
		row := layout.(d.ActionRowComponent)
		if len(row.Components) == 0 || len(row.Components) > 5 {
			t.Fatalf("invalid row: %+v", row)
		}
		for _, item := range row.Components {
			if b, ok := item.(d.ButtonComponent); ok {
				checkPanelText(t, b.Label, 80)
				if _, found := buttons[b.CustomID]; found {
					t.Fatalf("duplicate button %q", b.CustomID)
				}
				buttons[b.CustomID] = b
			}
		}
	}
	return embed, buttons
}

func checkPanelText(t *testing.T, s string, limit int) {
	t.Helper()
	if s == "" || !utf8.ValidString(s) || len(utf16.Encode([]rune(s))) > limit || strings.Contains(s, "@") {
		t.Fatalf("invalid text for limit %d: %q", limit, s)
	}
}

func TestPanelPlayerControls(t *testing.T) {
	track := &player.Track{ID: "aaaaaaaaaaa", Title: "Som", Duration: time.Hour + 65*time.Second}
	local := &player.Track{Local: "clip.mp3", Title: "Som", ID: track.ID}
	for _, test := range []struct {
		state         player.State
		status, pause string
		disabled      string
	}{
		{player.State{}, "Nada tocando", "Pausar", "pause next stop autoplay"},
		{player.State{Loading: true}, "Carregando", "Pausar", "pause"},
		{player.State{Loading: true, Current: track}, "Carregando", "Pausar", "pause"},
		{player.State{Current: local}, "Clipe local", "Pausar", "pause autoplay"},
		{player.State{Current: track, Paused: true}, "Pausado", "Retomar", ""},
		{player.State{Current: track, Autoplay: true, Queued: 4}, "Tocando", "Pausar", ""},
	} {
		embed, buttons := checkPanel(t, playerPanel(test.state, "key"))
		if !strings.Contains(embed.Title, test.status) || len(buttons) != 6 || buttons[componentID("key", "pause")].Label != test.pause {
			t.Fatalf("%s: %+v %+v", test.status, embed, buttons)
		}
		for _, action := range strings.Fields("pause next stop autoplay refresh queue") {
			b, ok := buttons[componentID("key", action)]
			if !ok || b.Disabled != strings.Contains(test.disabled, action) {
				t.Errorf("%s: unexpected %s control %+v", test.status, action, b)
			}
		}
		if test.state.Current == track {
			if !strings.Contains(embed.Title, "Som") || !strings.Contains(embed.Description, "1:01:05") || embed.URL != "https://www.youtube.com/watch?v=aaaaaaaaaaa" || embed.Thumbnail == nil || embed.Thumbnail.URL != "https://i.ytimg.com/vi/aaaaaaaaaaa/hqdefault.jpg" {
				t.Errorf("remote metadata: %+v", embed)
			}
		} else if embed.URL != "" || embed.Thumbnail != nil {
			t.Errorf("unexpected remote metadata: %+v", embed)
		}
		if test.state.Autoplay && !strings.Contains(embed.Description, "4 · Autoplay: ativado") {
			t.Errorf("missing queue or autoplay: %s", embed.Description)
		}
	}
}

func TestPanelQueuePagesAndRepeats(t *testing.T) {
	s := player.State{Current: &player.Track{Title: "Agora"}, Queued: 42}
	for i := 1; i <= 21; i++ {
		s.Upcoming = append(s.Upcoming, player.QueueEntry{Track: player.Track{Title: fmt.Sprintf("Som %02d", i)}, Times: 2})
	}
	for _, test := range []struct{ page, first, last, prev, next int }{
		{-1, 1, 10, 0, 1}, {1, 11, 20, 0, 2}, {999, 21, 21, 1, 3},
	} {
		embed, buttons := checkPanel(t, queuePanel(s, "q", test.page, false))
		if !strings.Contains(embed.Title, fmt.Sprintf("%d/3", test.next)) || !strings.Contains(embed.Description, "Agora") || !strings.Contains(embed.Description, "42") {
			t.Fatalf("queue header: %+v", embed)
		}
		lines := strings.Split(strings.TrimSpace(embed.Description), "\n")
		const headerLines = 3
		if len(lines) != headerLines+(test.last-test.first+1) {
			t.Fatalf("wrong page size: %q", lines)
		}
		for i := test.first; i <= test.last; i++ {
			if !strings.Contains(lines[headerLines+i-test.first], fmt.Sprintf("Som %02d × 2", i)) {
				t.Errorf("missing entry %d in %v", i, lines)
			}
		}
		for action, disabled := range map[string]bool{
			"page-" + strconv.Itoa(test.prev): test.first == 1,
			"page-" + strconv.Itoa(test.next): test.last == 21,
			"refresh":                         false,
		} {
			if b, ok := buttons[componentID("q", action)]; !ok || b.Disabled != disabled {
				t.Errorf("page %d: unexpected %s: %+v", test.page, action, b)
			}
		}
	}
	empty, buttons := checkPanel(t, queuePanel(player.State{}, "q", 1, false))
	if !strings.Contains(empty.Description, "Fila vazia") || len(buttons) != 3 {
		t.Fatalf("empty queue: %+v", empty)
	}
}

func TestPanelSearchSingleChoice(t *testing.T) {
	tracks := make([]player.Track, 7)
	tracks[0] = player.Track{Title: "  A * B\nC", Author: "Canal"}
	tracks[1] = player.Track{Title: strings.Repeat("🎵", 80), Author: "@here" + strings.Repeat("🎤", 80)}
	m := searchPanel(tracks, "s")
	_, buttons := checkPanel(t, m)
	menu := (*m.Components)[0].(d.ActionRowComponent).Components[0].(d.StringSelectMenuComponent)
	if menu.CustomID != componentID("s", "pick") || menu.MinValues == nil || *menu.MinValues != 1 || menu.MaxValues != 1 || len(menu.Options) != 6 || buttons[componentID("s", "cancel")].Label != "Cancelar" {
		t.Fatalf("unexpected controls: %+v %+v", menu, buttons)
	}
	for i, o := range menu.Options {
		checkPanelText(t, o.Label, 100)
		if i < 2 {
			checkPanelText(t, o.Description, 100)
		}
		if o.Value != strconv.Itoa(i+1) {
			t.Errorf("option %d: %+v", i, o)
		}
	}
	if o := menu.Options[0]; o.Label != "A * B C" || o.Description != "Canal" {
		t.Errorf("plain label: %+v", o)
	}
	empty := searchPanel(nil, "s")
	checkPanel(t, empty)
	if *empty.Components == nil || len(*empty.Components) != 0 {
		t.Fatal("empty search must clear controls")
	}
}

func TestPanelEscapingAndLimits(t *testing.T) {
	if strings.Contains(safeTitle("https:\u202e//example.invalid", 100), "://") {
		t.Fatal("bidirectional control restored link")
	}
	if got := safeTitle(" **x**\n[link](url) @everyone <@42>\u202e", 100); got != "\\*\\*x\\*\\* \\[link\\](url) ＠everyone \\<＠42\\>" {
		t.Errorf("escaped title: %q", got)
	}
	if got := safeTitle("https://example.invalid", 100); strings.Contains(got, "://") {
		t.Errorf("untrusted link left active: %q", got)
	}
	if safeTitle("a🎵", 2) != "a" || safeTitle("a*", 2) != "a" || safeTitle("a", 0) != "" {
		t.Error("split escape or surrogate pair")
	}
	track := player.Track{ID: "bad/id", Title: "\xff" + strings.Repeat("🎵*\n@here", 500)}
	s := player.State{Current: &track}
	for range 10 {
		s.Upcoming = append(s.Upcoming, player.QueueEntry{Track: track, Times: 10})
	}
	embed, _ := checkPanel(t, playerPanel(s, "p"))
	if embed.URL != "" || embed.Thumbnail != nil {
		t.Fatal("invalid ID used for links")
	}
	checkPanel(t, queuePanel(s, "p", 0, false))
}
