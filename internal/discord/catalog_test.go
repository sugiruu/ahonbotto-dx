package discord

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSupportedSlashCommands(t *testing.T) {
	want := map[string]bool{}
	for _, name := range strings.Fields("about avatar help karen markov usage rola") {
		want[name] = false
	}
	for _, name := range strings.Fields("next pause play player queue stop ayaya jeff seinfeld yee yeexp autoplay") {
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
		"play":   {str("query"), times, auto},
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
