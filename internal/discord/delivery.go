package discord

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

var errMissingMessage = errors.New("Discord did not return an interaction message")

// responseTarget retains only the fields needed to edit an ephemeral response.
type responseTarget struct {
	api   rest.Rest
	app   snowflake.ID
	token string
}

func (t responseTarget) edit(ctx context.Context, m d.MessageUpdate) (*d.Message, error) {
	return t.api.UpdateInteractionResponse(t.app, t.token, m, rest.WithCtx(ctx))
}

func replacePanel(content string) d.MessageUpdate {
	return d.MessageUpdate{Content: &content, Components: &[]d.LayoutComponent{}, Embeds: &[]d.Embed{}, AllowedMentions: &d.AllowedMentions{Parse: []d.AllowedMentionType{}}}
}

func failedReply(stage, description string, err error) (result, error) {
	slog.Warn("audio command failed", "stage", stage, "kind", fmt.Sprintf("%T", err))
	reply, _ := say(description)
	return reply, err
}

func (h *Handler) deliver(ctx context.Context, target responseTarget, r request, reply result, err error, component bool) error {
	if err == nil && reply.panel != nil {
		return h.show(ctx, r, reply, target)
	}
	if err != nil && reply.Content == "" {
		reply.Content = "Não foi possível concluir o comando. Tente novamente."
		if errors.Is(err, invalid) {
			reply.Content = "Confira os argumentos com /usage e use o comando em um servidor."
		}
	}
	var m d.MessageUpdate
	if component {
		m = replacePanel(reply.Content)
	} else {
		var buildErr error
		m, buildErr = message(reply.Response)
		if buildErr != nil {
			return errors.Join(err, buildErr)
		}
	}
	_, sendErr := target.edit(ctx, m)
	return errors.Join(err, sendErr)
}

// failureNotice waits for the queue confirmation so a fast failure cannot be
// overwritten by a successful enqueue. Repeats share a single notification.
func (h *Handler) failureNotice(target responseTarget) (func(player.Event), func()) {
	until := time.Now().Add(panelLifetime)
	var mu sync.Mutex
	var ready bool
	var failure string
	schedule := func(content string) {
		h.views.launch(func(ctx context.Context) {
			if time.Now().Before(until) {
				if _, err := target.edit(ctx, replacePanel(content)); err != nil {
					slog.Warn("audio notification failed", "stage", "playback")
				}
			}
		})
	}
	observe := func(e player.Event) {
		if e.Kind != player.Failed {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if failure != "" || !time.Now().Before(until) {
			return
		}
		failure = "Não foi possível reproduzir o áudio. Tente outra faixa."
		switch {
		case errors.Is(e.Err, player.ErrTransport):
			failure = "A conexão com o canal de voz falhou. Tente novamente."
		case errors.Is(e.Err, media.ErrTooLarge):
			failure = tooLarge
		case errors.Is(e.Err, media.ErrVideo):
			failure = "Este vídeo não está disponível para reprodução."
		}
		if ready {
			schedule(failure)
		}
	}
	return observe, func() {
		mu.Lock()
		defer mu.Unlock()
		ready = true
		if failure != "" {
			schedule(failure)
		}
	}
}
