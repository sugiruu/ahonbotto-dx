package discord

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"ahonbotto-dx/internal/markov"
	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/internal/text"
)

// Handler routes guild slash commands. Import schedules a background history
// backfill after Markov learning is enabled.
type Handler struct {
	Player *player.Player
	Media  *media.Service
	Markov *markov.Service
	Import func(string)
}

func say(content string) (text.Response, error) { return text.Response{Content: content}, nil }

func (h *Handler) handle(ctx context.Context, r request) (text.Response, error) {
	if r.guild == "" || r.channel == "" || r.user == "" {
		return text.Response{}, invalid
	}
	switch r.name {
	case "markov":
		chain, err := h.Markov.Toggle(ctx, r.guild, r.channel)
		if err != nil {
			return text.Response{}, err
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
			tr.AuthorID = r.user
			if _, ok := r.options["texto"]; ok {
				tr.Argument, err = r.argument("texto")
			}
		}
		if err != nil {
			return text.Response{}, err
		}
		for _, c := range catalog() {
			if c.Name != "markov" {
				tr.Catalog = append(tr.Catalog, c.Command)
			}
		}
		return text.Handle(tr)
	case "search":
		q, err := r.argument("query")
		if err != nil {
			return text.Response{}, err
		}
		results, err := h.Media.Search(ctx, r.guild, r.user, q)
		if errors.Is(err, media.ErrNoResults) {
			return say("Nenhum resultado.")
		}
		if err != nil {
			return text.Response{}, err
		}
		var list strings.Builder
		for i, t := range results {
			fmt.Fprintf(&list, "**%d** → %.200s\n", i+1, t.Title)
		}
		return text.Response{Title: "/select · 2 min", Description: list.String()}, nil
	case "queue", "select":
		return h.queue(ctx, r)
	case "playing", "pause", "next", "stop", "autoplay":
		return h.control(r)
	default:
		file, ok := clips[r.name]
		if !ok {
			return text.Response{}, invalid
		}
		volume, err := option(r, "volume", 1)
		if err != nil || volume < 1 || volume > 100 {
			return text.Response{}, invalid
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

// queue resolves a video or search selection for the caller's voice channel.
func (h *Handler) queue(ctx context.Context, r request) (text.Response, error) {
	voice := r.currentVoice()
	if voice == "" {
		return say(joinVoice)
	}
	times, err := option(r, "times", 1)
	if err != nil || times < 1 || times > 100 {
		return text.Response{}, invalid
	}
	var auto *bool
	if _, ok := r.options["autoplay"]; ok {
		value, err := option(r, "autoplay", false)
		if err != nil {
			return text.Response{}, err
		}
		auto = &value
	}
	var track player.Track
	if r.name == "queue" {
		id, e := r.argument("video")
		if e != nil {
			return text.Response{}, e
		}
		track, err = h.Media.Resolve(ctx, id)
	} else {
		index, e := option(r, "number", 0)
		if e != nil || index < 1 || index > 6 {
			return text.Response{}, invalid
		}
		track, err = h.Media.Select(ctx, r.guild, r.user, index)
	}
	if errors.Is(err, media.ErrSelection) {
		return say("Faça /search e selecione um resultado válido em até 2 minutos.")
	}
	if errors.Is(err, media.ErrVideo) {
		return say("Informe um vídeo do YouTube. Listas e transmissões ao vivo não são suportadas.")
	}
	if err != nil {
		return text.Response{}, err
	}
	return h.enqueue(r, voice, track, times, auto)
}

func (h *Handler) enqueue(r request, voice string, t player.Track, times int, auto *bool) (text.Response, error) {
	err := h.Player.EnqueueChecked(r.guild, voice, r.currentVoice, r.currentBot, t, times, auto)
	if errors.Is(err, player.ErrCapacity) {
		return say("Limite de reprodução atingido. Tente novamente mais tarde.")
	}
	if errors.Is(err, player.ErrChannel) {
		return say(joinVoice)
	}
	if err != nil {
		return text.Response{}, err
	}
	if r.name == "ayaya" {
		return say("https://tenor.com/2F3R.gif")
	}
	return say(fmt.Sprintf("Na fila · %.200s × %d", t.Title, times))
}

func (h *Handler) control(r request) (text.Response, error) {
	s, err := h.Player.Control(r.guild, r.sharedVoice, player.Action(r.name))
	switch err {
	case player.ErrIdle, player.ErrChannel:
		return say("Nenhuma reprodução disponível neste canal de voz.")
	case player.ErrPause:
		return say("Não é possível pausar este áudio.")
	case nil:
	default:
		return text.Response{}, err
	}
	switch r.name {
	case "stop":
		return say("Fila encerrada.")
	case "next":
		return say("Faixa pulada.")
	}
	if s.Channel == "" {
		return say("Nada tocando.")
	}
	if s.Current == nil {
		return say("Procurando a próxima faixa…")
	}
	status := "▶"
	if s.Paused {
		status = "⏸"
	}
	title := fmt.Sprintf("%s %.120s", status, s.Current.Title)
	desc := fmt.Sprintf("Fila: %d · Autoplay: %t", s.Queued, s.Autoplay)
	if s.Current.Duration > 0 {
		desc += " · " + s.Current.Duration.String()
	}
	reply := text.Response{Title: title, Description: desc}
	if id := s.Current.ID; id != "" {
		reply.URL = "https://www.youtube.com/watch?v=" + id
		reply.ThumbnailURL = "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg"
	}
	return reply, nil
}
