package discord

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/disgoorg/disgo/bot"
	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// Implement only individual mutations so a bulk overwrite fails the test.
type catalogREST struct {
	rest.Rest
	list   func(global bool, app, guild snowflake.ID) ([]d.ApplicationCommand, error)
	remove func(global bool, app, guild, id snowflake.ID) error
	create func(global bool, app, guild snowflake.ID, cmd d.ApplicationCommandCreate) error
}

func (r catalogREST) CreateGlobalCommand(app snowflake.ID, cmd d.ApplicationCommandCreate, _ ...rest.RequestOpt) (d.ApplicationCommand, error) {
	return nil, r.create(true, app, 0, cmd)
}

func (r catalogREST) CreateGuildCommand(app, guild snowflake.ID, cmd d.ApplicationCommandCreate, _ ...rest.RequestOpt) (d.ApplicationCommand, error) {
	return nil, r.create(false, app, guild, cmd)
}

func (r catalogREST) GetGlobalCommands(app snowflake.ID, _ bool, _ ...rest.RequestOpt) ([]d.ApplicationCommand, error) {
	return r.list(true, app, 0)
}

func (r catalogREST) GetGuildCommands(app, guild snowflake.ID, _ bool, _ ...rest.RequestOpt) ([]d.ApplicationCommand, error) {
	return r.list(false, app, guild)
}

func (r catalogREST) DeleteGlobalCommand(app, id snowflake.ID, _ ...rest.RequestOpt) error {
	return r.remove(true, app, 0, id)
}

func (r catalogREST) DeleteGuildCommand(app, guild, id snowflake.ID, _ ...rest.RequestOpt) error {
	return r.remove(false, app, guild, id)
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
			client := &bot.Client{ApplicationID: app}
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
			client.Rest = catalogREST{
				list: func(global bool, id, guild snowflake.ID) ([]d.ApplicationCommand, error) {
					if len(pending) != 0 || tc.failAt != 0 || global != (tc.guild == 0) || id != app || guild != tc.guild {
						t.Fatal("premature cleanup or incorrect scope")
					}
					return nil, nil
				},
				create: func(global bool, id, guild snowflake.ID, cmd d.ApplicationCommandCreate) error {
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
				},
			}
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

func TestRegisterRetriesScopedCleanup(t *testing.T) {
	for _, guild := range []snowflake.ID{0, 456} {
		t.Run(guild.String(), func(t *testing.T) {
			const app snowflake.ID = 123
			var commands []d.ApplicationCommand
			add := func(id, application, scope snowflake.ID, kind int, name string) {
				data := fmt.Sprintf(`{"id":"%d","application_id":"%d","type":%d,"name":"%s"`, id, application, kind, name)
				if scope != 0 {
					data += fmt.Sprintf(`,"guild_id":"%d"`, scope)
				}
				var cmd d.UnmarshalApplicationCommand
				if err := json.Unmarshal([]byte(data+"}"), &cmd); err != nil {
					t.Fatal(err)
				}
				commands = append(commands, cmd.ApplicationCommand)
			}
			add(1, app, guild, 1, "search")
			add(2, app, guild, 1, "select")
			add(3, app, guild, 1, "playing")
			add(4, app, guild, 1, "queue")
			add(5, app, guild, 1, "other")
			add(6, app, guild, 2, "search")
			add(7, app, guild, 3, "playing")
			add(8, app, 999, 1, "select")
			add(9, 999, guild, 1, "search")
			failure := errors.New("registration interrupted")
			var attempts []snowflake.ID
			lists := 0
			client := &bot.Client{ApplicationID: app, Rest: catalogREST{
				create: func(bool, snowflake.ID, snowflake.ID, d.ApplicationCommandCreate) error { return nil },
				list: func(global bool, application, scope snowflake.ID) ([]d.ApplicationCommand, error) {
					lists++
					if lists == 1 {
						return nil, failure
					}
					return slices.Clone(commands), nil
				},
				remove: func(global bool, application, scope, id snowflake.ID) error {
					if global != (guild == 0) || application != app || scope != guild {
						t.Fatal("incorrect deletion scope")
					}
					attempts = append(attempts, id)
					if id == 2 && lists == 2 {
						return failure
					}
					commands = slices.DeleteFunc(commands, func(c d.ApplicationCommand) bool { return c.ID() == id })
					if id == 2 {
						return &rest.Error{Code: rest.JSONErrorCodeUnknownApplicationCommand}
					}
					return nil
				},
			}}
			for i, want := range []struct {
				err      error
				attempts []snowflake.ID
			}{
				{failure, nil},                    // Listing failed.
				{failure, []snowflake.ID{1, 2}},   // Only /search was removed.
				{nil, []snowflake.ID{1, 2, 2, 3}}, // /select disappeared before deletion.
				{nil, []snowflake.ID{1, 2, 2, 3}}, // Already clean.
			} {
				err := Register(t.Context(), client, guild)
				if !errors.Is(err, want.err) || lists != i+1 || !slices.Equal(attempts, want.attempts) {
					t.Fatalf("run %d: lists=%d delete attempts=%v error=%v", i+1, lists, attempts, err)
				}
			}
		})
	}
}
