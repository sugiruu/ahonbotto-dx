package discord

import (
	"context"
	"errors"
	"fmt"

	"ahonbotto-dx/internal/markov"
	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/internal/text"
	d "github.com/disgoorg/disgo/discord"
)

// Handler routes guild slash commands. Import schedules a background history
// backfill after Markov learning is enabled.
type Handler struct {
	Player *player.Player
	Media  *media.Service
	Markov *markov.Service
	Import func(string)
	views  viewStore
}

type result struct {
	text.Response
	panel  *view
	render func(string) d.MessageUpdate
}

func say(content string) (result, error) {
	return result{Response: text.Response{Content: content}}, nil
}

func (h *Handler) handle(ctx context.Context, r request) (result, error) {
	if r.guild == "" || r.channel == "" || r.user == "" {
		return result{}, invalid
	}
	switch r.name {
	case "markov":
		chain, err := h.Markov.Toggle(ctx, r.guild, r.channel)
		if err != nil {
			return result{}, err
		}
		if !chain.Enabled {
			return say("Markov desativado. Frases removidas.")
		}
		h.Import(r.guild)
		return say("Markov ativado neste canal. O histórico será importado.")
	case "about", "avatar", "help", "usage", "rola", "karen":
		tr := text.Request{Name: r.name, InteractionID: r.id, AvatarURL: r.avatar}
		var err error
		switch r.name {
		case "usage":
			tr.Argument, err = r.argument("command")
		case "rola":
			if _, ok := r.options["texto"]; ok {
				tr.Argument, err = r.argument("texto")
			}
		}
		if err != nil {
			return result{}, err
		}
		for _, c := range catalog() {
			if c.Name != "markov" {
				tr.Catalog = append(tr.Catalog, c.Command)
			}
		}
		reply, err := text.Handle(tr)
		return result{Response: reply}, err
	case "play":
		return h.play(ctx, r)
	case "player", "queue", "pause", "next", "stop", "autoplay":
		if len(r.options) != 0 {
			return result{}, invalid
		}
		return h.control(r, nil, r.name, 0)
	default:
		file, ok := clips[r.name]
		if !ok {
			return result{}, invalid
		}
		volume, err := option(r, "volume", 1)
		if err != nil || volume < 1 || volume > 100 {
			return result{}, invalid
		}
		voice := r.currentVoice()
		if voice == "" {
			return say(joinVoice)
		}
		title := r.name
		if r.name == "ayaya" {
			title = "AYAYA! AYAYA! AYAYA! AYAYA!"
		}
		return h.enqueue(r, voice, player.Track{Title: title, Local: file, Volume: volume}, 1, nil)
	}
}

const joinVoice = "Entre no canal de voz para adicionar uma faixa."

func (h *Handler) enqueue(r request, voice string, t player.Track, times int, auto *bool) (result, error) {
	err := h.Player.EnqueueObserved(r.guild, voice, r.currentVoice, r.currentBot, t, times, auto, r.observe)
	if errors.Is(err, player.ErrCapacity) {
		return say("Limite de reprodução atingido. Tente novamente mais tarde.")
	}
	if errors.Is(err, player.ErrChannel) {
		return say(joinVoice)
	}
	if err != nil {
		return result{}, err
	}
	if r.name == "ayaya" {
		return say("https://tenor.com/2F3R.gif")
	}
	return say(fmt.Sprintf("Na fila · %s × %d", safeTitle(t.Title, 200), times))
}
