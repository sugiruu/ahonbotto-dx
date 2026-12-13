// Package discord translates Discord interactions to application requests.
package discord

import (
	"context"
	"maps"
	"slices"
	"strings"

	"ahonbotto-dx/internal/text"
	"github.com/disgoorg/disgo/bot"
	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

var clips = map[string]string{"ayaya": "ayaya.webm", "jeff": "jeff.webm", "seinfeld": "seinfeld.webm", "yee": "yee.webm", "yeexp": "yee-xp.webm"}

type command struct {
	text.Command
	options []d.ApplicationCommandOption
}

// catalog defines the slash schema and derives help syntax from the same options.
func catalog() []command {
	var list []command
	add := func(name, description string, voice bool, opts ...d.ApplicationCommandOption) {
		var args []string
		for _, o := range opts {
			required := false
			switch v := o.(type) {
			case d.ApplicationCommandOptionString:
				required = v.Required
			case d.ApplicationCommandOptionInt:
				required = v.Required
			}
			if required {
				args = append(args, "<"+o.OptionName()+">")
			} else {
				args = append(args, "["+o.OptionName()+"]")
			}
		}
		list = append(list, command{text.Command{Name: name, Description: description, Usage: strings.Join(args, " "), Voice: voice}, opts})
	}
	str := func(name, desc string) d.ApplicationCommandOptionString {
		return d.ApplicationCommandOptionString{Name: name, Description: desc, Required: true, MinLength: new(1), MaxLength: new(500)}
	}
	add("about", "Show bot information and license", false)
	add("avatar", "Show a user's avatar", false, d.ApplicationCommandOptionUser{Name: "user", Description: "Defaults to you"})
	add("help", "List commands", false)
	add("usage", "Show how to use a command", false, str("command", "Command name"))
	rollText := str("texto", "Frase que vai aparecer no canal junto com o resultado")
	rollText.Required = false
	add("rola", "Tente tirar duplos, triplos ou quads", false, rollText)
	add("karen", "muu", false)
	add("markov", "Toggle Markov learning here. Disabling deletes the guild's learned sentences.", false)
	add("search", "Search YouTube and select a result within two minutes", true, str("query", "Video search"))
	repeat := d.ApplicationCommandOptionInt{Name: "times", Description: "Number of plays", MinValue: new(1), MaxValue: new(100)}
	auto := d.ApplicationCommandOptionBool{Name: "autoplay", Description: "Continue with related music"}
	add("queue", "Queue a single YouTube video", true, str("video", "YouTube URL or ID"), repeat, auto)
	add("select", "Queue a result from your last search", true, d.ApplicationCommandOptionInt{Name: "number", Description: "Result number", Required: true, MinValue: new(1), MaxValue: new(6)}, repeat, auto)
	add("playing", "Show current playback", true)
	add("pause", "Pause or resume the current song", true)
	add("stop", "Clear the queue and disconnect", true)
	add("next", "Skip the current track", true)
	add("autoplay", "Toggle related music", true)
	for _, name := range slices.Sorted(maps.Keys(clips)) {
		add(name, "Play the "+name+" clip", true, d.ApplicationCommandOptionInt{Name: "volume", Description: "Volume multiplier (default 1)", MinValue: new(1), MaxValue: new(100)})
	}
	return list
}

func (c command) slash() d.SlashCommandCreate {
	return d.SlashCommandCreate{Name: c.Name, Description: c.Description, Options: c.options, Contexts: []d.InteractionContextType{d.InteractionContextTypeGuild}}
}

// Register creates or updates each slash command without removing unrelated
// commands. A zero guild selects global registration. On failure, previously
// applied changes remain in effect and registration can be retried.
func Register(ctx context.Context, client *bot.Client, guild snowflake.ID) error {
	for _, c := range catalog() {
		var err error
		cmd := c.slash()
		if guild == 0 {
			_, err = client.Rest.CreateGlobalCommand(client.ApplicationID, cmd, rest.WithCtx(ctx))
		} else {
			cmd.Contexts = nil
			_, err = client.Rest.CreateGuildCommand(client.ApplicationID, guild, cmd, rest.WithCtx(ctx))
		}
		if err != nil {
			return err
		}
	}
	return nil
}
