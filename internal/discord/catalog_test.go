package discord

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func TestSupportedSlashCommands(t *testing.T) {
	want := map[string]bool{}
	for _, name := range strings.Fields("about avatar help karen markov usage rola") {
		want[name] = false
	}
	for _, name := range strings.Fields("next pause playing queue search select stop ayaya jeff seinfeld yee yeexp autoplay") {
		want[name] = true
	}
	for _, c := range catalog() {
		voice, ok := want[c.Name]
		if !ok {
			t.Errorf("unexpected or duplicate command %q", c.Name)
		}
		if c.Voice != voice {
			t.Errorf("%s: voice = %t, want %t", c.Name, c.Voice, voice)
		}
		delete(want, c.Name)
	}
	for name := range want {
		t.Errorf("missing command %q", name)
	}
	if !maps.Equal(clips, map[string]string{
		"ayaya": "ayaya.webm", "jeff": "jeff.webm", "seinfeld": "seinfeld.webm", "yee": "yee.webm", "yeexp": "yee-xp.webm",
	}) {
		t.Errorf("unexpected clip mapping %v", clips)
	}
}

type catalogOptionJSON struct {
	Name, Description string
	Type              int
	Required          bool
	MinLength         int `json:"min_length"`
	MaxLength         int `json:"max_length"`
	MinValue          int `json:"min_value"`
	MaxValue          int `json:"max_value"`
}

func TestCatalogSlashJSON(t *testing.T) {
	// Use wire type numbers independently of the SDK constructors.
	str := func(name string) catalogOptionJSON {
		return catalogOptionJSON{Name: name, Type: 3, Required: true, MinLength: 1, MaxLength: 500}
	}
	times := catalogOptionJSON{Name: "times", Type: 4, MinValue: 1, MaxValue: 100}
	auto := catalogOptionJSON{Name: "autoplay", Type: 5}
	want := map[string][]catalogOptionJSON{
		"rola":   {{Name: "texto", Type: 3, MinLength: 1, MaxLength: 500}},
		"avatar": {{Name: "user", Type: 6}},
		"usage":  {str("command")},
		"search": {str("query")},
		"queue":  {str("video"), times, auto},
		"select": {{Name: "number", Type: 4, Required: true, MinValue: 1, MaxValue: 6}, times, auto},
	}
	for name := range clips {
		want[name] = []catalogOptionJSON{{Name: "volume", Type: 4, MinValue: 1, MaxValue: 100}}
	}
	checkDescription := func(t *testing.T, desc string) {
		t.Helper()
		if strings.TrimSpace(desc) == "" || utf8.RuneCountInString(desc) > 100 {
			t.Errorf("invalid description %q", desc)
		}
	}
	for _, c := range catalog() {
		t.Run(c.Name, func(t *testing.T) {
			data, err := json.Marshal(c.slash())
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Type              int
				Name, Description string
				Contexts          []int
				Options           []catalogOptionJSON
			}
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if got.Type != 1 || got.Name != c.Name || got.Description != c.Description || !slices.Equal(got.Contexts, []int{0}) {
				t.Errorf("invalid guild-only slash command %s", data)
			}
			checkDescription(t, got.Description)
			for i, o := range got.Options {
				checkDescription(t, o.Description)
				got.Options[i].Description = ""
			}
			if !slices.Equal(got.Options, want[c.Name]) {
				t.Errorf("options = %+v, want %+v", got.Options, want[c.Name])
			}
			var args []string
			for _, o := range want[c.Name] {
				if o.Required {
					args = append(args, "<"+o.Name+">")
				} else {
					args = append(args, "["+o.Name+"]")
				}
			}
			if usage := strings.Join(args, " "); c.Usage != usage {
				t.Errorf("usage = %q, want %q", c.Usage, usage)
			}
		})
	}
}

// Only individual upserts are implemented. A bulk overwrite would remove unrelated commands.
type catalogREST struct {
	rest.Rest
	create func(global bool, app, guild snowflake.ID, cmd d.ApplicationCommandCreate) error
}

func (r catalogREST) CreateGlobalCommand(app snowflake.ID, cmd d.ApplicationCommandCreate, _ ...rest.RequestOpt) (d.ApplicationCommand, error) {
	return nil, r.create(true, app, 0, cmd)
}

func (r catalogREST) CreateGuildCommand(app, guild snowflake.ID, cmd d.ApplicationCommandCreate, _ ...rest.RequestOpt) (d.ApplicationCommand, error) {
	return nil, r.create(false, app, guild, cmd)
}

func TestCatalogRegister(t *testing.T) {
	const app snowflake.ID = 123
	for _, tc := range []struct {
		name   string
		guild  snowflake.ID
		failAt int
	}{
		{"global", 0, 0}, {"guild", 456, 0}, {"global error", 0, 3}, {"guild error", 456, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &bot.Client{ApplicationID: app, Caches: cache.New()}
			failure := errors.New("upsert failed")
			pending := map[string]d.SlashCommandCreate{}
			for _, c := range catalog() {
				cmd := c.slash()
				if tc.guild != 0 {
					cmd.Contexts = nil
				}
				pending[c.Name] = cmd
			}
			calls := 0
			client.Rest = catalogREST{create: func(global bool, id, guild snowflake.ID, cmd d.ApplicationCommandCreate) error {
				calls++
				if global != (tc.guild == 0) || id != app || guild != tc.guild {
					t.Errorf("wrong registration scope: global=%t app=%d guild=%d", global, id, guild)
				}
				name := cmd.CommandName()
				expected, ok := pending[name]
				if !ok {
					t.Fatalf("unexpected or repeated upsert %q", name)
				}
				delete(pending, name)
				got, err := json.Marshal(cmd)
				if err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(expected)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(want) {
					t.Errorf("upsert = %s, want %s", got, want)
				}
				if calls == tc.failAt {
					return failure
				}
				return nil
			}}
			err := Register(t.Context(), client, tc.guild)
			if tc.failAt != 0 {
				if !errors.Is(err, failure) || calls != tc.failAt {
					t.Errorf("got %d calls and error %v, want stop at call %d with %v", calls, err, tc.failAt, failure)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for name := range pending {
				t.Errorf("missing upsert %q", name)
			}
		})
	}
}
