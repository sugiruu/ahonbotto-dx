package discord

import (
	"context"
	"strings"
	"time"

	d "github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

const stalePanel = "Esta interação expirou ou não pertence a você. Use /player, /queue ou /play novamente."

func componentAction(data d.ComponentInteractionData) (key, action string, index int, ok bool) {
	if data == nil {
		return
	}
	raw, ok := strings.CutPrefix(data.CustomID(), "audio:")
	if !ok {
		return
	}
	key, action, ok = strings.Cut(raw, ":")
	if !ok || key == "" {
		ok = false
		return
	}
	switch x := data.(type) {
	case d.StringSelectMenuInteractionData:
		if action != "pick" || len(x.Values) != 1 || len(x.Values[0]) != 1 || x.Values[0][0] < '1' || x.Values[0][0] > '6' {
			ok = false
			return
		}
		index = int(x.Values[0][0] - '0')
	case d.ButtonInteractionData:
		switch action {
		case "cancel", "pause", "autoplay", "next", "stop", "queue", "refresh":
		default:
			page, found := strings.CutPrefix(action, "page-")
			if !found || len(page) != 1 || page[0] < '0' || page[0] > '9' {
				ok = false
				return
			}
			action, index = "page", int(page[0]-'0')
		}
	default:
		ok = false
	}
	return
}

// Component handles personal playback controls and one-use search selections.
// Invalid clicks receive a separate private response, leaving the owner’s
// original message untouched.
func (h *Handler) Component(ctx context.Context, e *events.ComponentInteractionCreate) error {
	r, err := caller(&e.ComponentInteraction, e.Client())
	key, action, index, ok := componentAction(e.Data)
	var v *view
	if err == nil && ok && e.Message.Flags&d.MessageFlagEphemeral != 0 {
		v = h.views.reserve(key, r.owner(), e.Message.ID, action, index)
	}
	if v == nil {
		return e.CreateMessage(d.MessageCreate{Content: stalePanel, Flags: d.MessageFlagEphemeral, AllowedMentions: &d.AllowedMentions{Parse: []d.AllowedMentionType{}}}, rest.WithCtx(ctx))
	}
	if action == "pick" {
		err = e.UpdateMessage(replacePanel("Carregando vídeo…"), rest.WithCtx(ctx))
	} else {
		err = e.DeferUpdateMessage(rest.WithCtx(ctx))
	}
	if !h.views.finish(key, v, err == nil) {
		return err
	}
	target := responseTarget{e.Client().Rest, e.ApplicationID(), e.Token()}
	var confirmed func()
	r.observe, confirmed = h.failureNotice(target)
	defer confirmed()
	var reply result
	switch action {
	case "cancel":
		reply, err = say("Busca cancelada.")
	case "pick":
		work, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		reply, err = h.resolve(work, r, v.ids[index-1], v.play)
	default:
		if action == "page" {
			action = "queue"
		}
		reply, err = h.control(r, v, action, index)
	}
	return h.deliver(ctx, target, r, reply, err, true)
}
