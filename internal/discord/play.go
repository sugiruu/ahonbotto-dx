package discord

import (
	"context"
	"errors"

	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	d "github.com/disgoorg/disgo/discord"
)

const (
	searchFailure = "Não foi possível pesquisar no YouTube. Tente novamente."
	noPlayback    = "Nenhuma reprodução disponível neste canal de voz."
	tooLarge      = "Este áudio ultrapassa o limite de tamanho."
)

type playOptions struct {
	voice    string
	times    int
	autoplay *bool
}

func (h *Handler) play(ctx context.Context, r request) (result, error) {
	query, err := r.argument("query")
	if err != nil {
		return result{}, err
	}
	times, err := option(r, "times", 1)
	if err != nil || times < 1 || times > 100 {
		return result{}, invalid
	}
	opts := playOptions{voice: r.currentVoice(), times: times}
	if _, ok := r.options["autoplay"]; ok {
		auto, err := option(r, "autoplay", false)
		if err != nil {
			return result{}, err
		}
		opts.autoplay = &auto
	}
	id, err := media.PlayInput(query)
	if err != nil {
		return say("Informe um vídeo do YouTube ou um termo de busca. Listas e transmissões ao vivo não são suportadas.")
	}
	if id != "" {
		return h.resolve(ctx, r, id, opts)
	}
	if !h.canQueue(r, opts.voice) {
		return say(joinVoice)
	}
	tracks, err := h.Media.Find(ctx, query)
	if errors.Is(err, media.ErrNoResults) {
		return say("Nenhum resultado.")
	}
	if err != nil {
		return failedReply("search", searchFailure, err)
	}
	if !h.canQueue(r, opts.voice) {
		return say(joinVoice)
	}
	v := &view{play: opts}
	for _, track := range tracks {
		v.ids = append(v.ids, track.ID)
	}
	return result{panel: v, render: func(key string) d.MessageUpdate { return searchPanel(tracks, key) }}, nil
}

func (h *Handler) canQueue(r request, voice string) bool {
	return h.Player.CanEnqueue(r.guild, voice, r.currentVoice, r.currentBot)
}

func (h *Handler) resolve(ctx context.Context, r request, id string, opts playOptions) (result, error) {
	if !h.canQueue(r, opts.voice) {
		return say(joinVoice)
	}
	track, err := h.Media.Resolve(ctx, id)
	switch {
	case errors.Is(err, media.ErrVideo):
		return say("Vídeo indisponível. Escolha um vídeo do YouTube que não seja uma transmissão ao vivo.")
	case errors.Is(err, media.ErrTooLarge):
		return say(tooLarge)
	case err != nil:
		return failedReply("resolve", "Não foi possível carregar este vídeo. Tente outro vídeo ou tente novamente.", err)
	}
	return h.enqueue(r, opts.voice, track, opts.times, opts.autoplay)
}

func (h *Handler) control(r request, origin *view, action string, page int) (result, error) {
	op := player.Action(action)
	if action == "player" || action == "queue" || action == "refresh" {
		op = player.Inspect
	}
	var s player.State
	var err error
	if origin == nil {
		s, err = h.Player.Control(r.guild, r.sharedVoice, op)
	} else {
		switch action {
		case "pause":
			op = player.SetPaused
			if origin.paused {
				op = player.SetPlaying
			}
		case "autoplay":
			op = player.EnableAutoplay
			if origin.autoplay {
				op = player.DisableAutoplay
			}
		}
		s, err = h.Player.ControlSession(r.guild, r.sharedVoice, origin.session, origin.playID, op)
	}
	switch err {
	case player.ErrAutoplay:
		return say("Autoplay indisponível para clipes locais.")
	case player.ErrIdle:
		if origin != nil {
			return say(stalePanel)
		}
		return say(noPlayback)
	case player.ErrChannel:
		return say(noPlayback)
	case player.ErrPause:
		return say("Não é possível pausar este áudio.")
	case nil:
	default:
		return result{}, err
	}
	if action == "stop" {
		return say("Fila encerrada.")
	}
	if origin == nil {
		switch action {
		case "next":
			return say("Faixa pulada.")
		case "pause":
			if s.Paused {
				return say("Reprodução pausada.")
			}
			return say("Reprodução retomada.")
		case "autoplay":
			if s.Autoplay {
				return say("Autoplay ativado.")
			}
			return say("Autoplay desativado.")
		}
	}
	if s.Channel == "" {
		return say("Nada tocando.")
	}
	readOnly := origin == nil && action == "queue" || origin != nil && origin.readOnly
	if readOnly && action == "refresh" {
		page = origin.page
	}
	page = min(page, max(0, (len(s.Upcoming)-1)/queuePageSize))
	v := &view{
		session: s.SessionID, playID: s.PlayID, paused: s.Paused, autoplay: s.Autoplay,
		queue: action == "queue" || readOnly, readOnly: readOnly, page: page,
	}
	return result{panel: v, render: func(key string) d.MessageUpdate {
		if v.queue {
			return queuePanel(s, key, page, readOnly)
		}
		return playerPanel(s, key)
	}}, nil
}
