// Package discord translates Discord interactions to application requests.
package discord

import (
	"maps"
	"slices"
	"strings"

	"ahonbotto-dx/internal/text"
	d "github.com/disgoorg/disgo/discord"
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
	repeat := d.ApplicationCommandOptionInt{Name: "times", Description: "Quantas vezes tocar o vídeo (1 a 100)", MinValue: new(1), MaxValue: new(100)}
	auto := d.ApplicationCommandOptionBool{Name: "autoplay", Description: "Tocar músicas relacionadas automaticamente (omita para manter a configuração atual)"}
	add("play", "Busque no YouTube ou adicione um vídeo à fila pelo link ou ID", true, str("query", "Termos de busca, link ou ID de um vídeo do YouTube"), repeat, auto)
	add("queue", "Veja a faixa atual e as próximas músicas da fila", true)
	add("player", "Abra seu painel privado para controlar a reprodução", true)
	add("pause", "Pause ou retome a faixa atual", true)
	add("stop", "Limpe a fila e desconecte o bot", true)
	add("next", "Pule a faixa atual", true)
	add("autoplay", "Ative ou desative músicas relacionadas", true)
	for _, name := range slices.Sorted(maps.Keys(clips)) {
		add(name, "Toque o clipe "+name, true, d.ApplicationCommandOptionInt{Name: "volume", Description: "Multiplicador de volume (padrão 1)", MinValue: new(1), MaxValue: new(100)})
	}
	return list
}

func (c command) slash() d.SlashCommandCreate {
	return d.SlashCommandCreate{Name: c.Name, Description: c.Description, Options: c.options, Contexts: []d.InteractionContextType{d.InteractionContextTypeGuild}}
}
