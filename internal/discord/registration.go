package discord

import (
	"context"

	"github.com/disgoorg/disgo/bot"
	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// Register upserts the catalog before removing retired slash commands.
// A zero guild selects global registration. Retry in the same scope after
// a failure to complete any remaining changes.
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
	var commands []d.ApplicationCommand
	var err error
	if guild == 0 {
		commands, err = client.Rest.GetGlobalCommands(client.ApplicationID, false, rest.WithCtx(ctx))
	} else {
		commands, err = client.Rest.GetGuildCommands(client.ApplicationID, guild, false, rest.WithCtx(ctx))
	}
	if err != nil {
		return err
	}
	for _, cmd := range commands {
		if cmd.Type() != d.ApplicationCommandTypeSlash || cmd.ApplicationID() != client.ApplicationID {
			continue
		}
		if id := cmd.GuildID(); (id == nil && guild != 0) || (id != nil && *id != guild) {
			continue
		}
		switch cmd.Name() {
		case "search", "select", "playing":
			if guild == 0 {
				err = client.Rest.DeleteGlobalCommand(client.ApplicationID, cmd.ID(), rest.WithCtx(ctx))
			} else {
				err = client.Rest.DeleteGuildCommand(client.ApplicationID, guild, cmd.ID(), rest.WithCtx(ctx))
			}
			if err != nil && !rest.IsJSONErrorCode(err, rest.JSONErrorCodeUnknownApplicationCommand) {
				return err
			}
		}
	}
	return nil
}
