package discord

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"

	d "github.com/disgoorg/disgo/discord"
)

// safeTitle escapes external text for message content and embeds.
func safeTitle(s string, limit int) string {
	return panelText(s, limit, true)
}

// panelText counts UTF-16 units after escaping. Select labels are plain text.
func panelText(s string, limit int, markdown bool) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r) || unicode.IsControl(r):
			space = b.Len() > 0
			continue
		case unicode.Is(unicode.Bidi_Control, r):
			continue
		case r == '@':
			r = '＠'

		}
		escape := markdown && strings.ContainsRune("\\`*_~|[]<>#", r)
		size := utf16.RuneLen(r)
		if escape {
			size++
		}
		if space {
			size++
		}
		if size > limit {
			break
		}
		limit -= size
		if space {
			b.WriteByte(' ')
			space = false
		}
		if escape {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	if b.Len() == 0 && limit > 0 {
		return "…"
	}
	return strings.ReplaceAll(b.String(), "://", "：//")
}

// panel replaces the previous view, including any old text and controls.
func panel(embed d.Embed, rows ...d.LayoutComponent) d.MessageUpdate {
	if rows == nil {
		rows = []d.LayoutComponent{}
	}
	embed.Color = 0x1882ac
	return d.NewMessageUpdate().WithContent("").WithEmbeds(embed).WithComponents(rows...).
		WithAllowedMentions(&d.AllowedMentions{Parse: []d.AllowedMentionType{}})
}

// playbackStatus describes the current play separately from queued tracks.
func playbackStatus(s player.State) string {
	switch {
	case s.Loading:
		return "Carregando"
	case s.Current == nil:
		return "Nada tocando"
	case s.Paused:
		return "Pausado"
	case s.Current.Local != "":
		return "Clipe local"
	default:
		return "Tocando"
	}
}

// playerPanel renders controls for a single playback snapshot.
func playerPanel(s player.State, key string) d.MessageUpdate {
	embed := d.Embed{Title: playbackStatus(s)}
	idle := s.Current == nil && !s.Loading
	local := s.Current != nil && s.Current.Local != ""
	if t := s.Current; t != nil {
		embed.Title += " · " + safeTitle(t.Title, 230)
		if !local && media.IsVideoID(t.ID) {
			embed.URL = "https://www.youtube.com/watch?v=" + t.ID
			embed.Thumbnail = &d.EmbedResource{URL: "https://i.ytimg.com/vi/" + t.ID + "/hqdefault.jpg"}
		}
		if t.Duration > 0 {
			seconds := int(t.Duration / time.Second)
			if seconds >= 3600 {
				embed.Description = fmt.Sprintf("Duração: %d:%02d:%02d\n", seconds/3600, seconds/60%60, seconds%60)
			} else {
				embed.Description = fmt.Sprintf("Duração: %d:%02d\n", seconds/60, seconds%60)
			}
		}
	}
	autoplay := "desativado"
	if s.Autoplay {
		autoplay = "ativado"
	}
	embed.Description += fmt.Sprintf("Reproduções na fila: %d · Autoplay: %s", s.Queued, autoplay)
	pause := "Pausar"
	if s.Paused {
		pause = "Retomar"
	}
	return panel(embed,
		d.NewActionRow(
			d.NewPrimaryButton(pause, componentID(key, "pause")).WithDisabled(s.Current == nil || local || s.Loading),
			d.NewSecondaryButton("Pular", componentID(key, "next")).WithDisabled(idle),
			d.NewDangerButton("Parar", componentID(key, "stop")).WithDisabled(idle),
		),
		d.NewActionRow(
			d.NewSecondaryButton("Autoplay", componentID(key, "autoplay")).WithDisabled(idle || local),
			d.NewSecondaryButton("Fila", componentID(key, "queue")),
			d.NewSecondaryButton("Atualizar", componentID(key, "refresh")),
		))
}

const queuePageSize = 10

// queuePanel clamps a zero-based page to the current queue as playback advances.
func queuePanel(s player.State, key string, page int, readOnly bool) d.MessageUpdate {
	const size = queuePageSize
	pages := max(1, (len(s.Upcoming)+size-1)/size)
	page = min(max(0, page), pages-1)
	start := page * size
	var body strings.Builder
	fmt.Fprintf(&body, "**%s**", playbackStatus(s))
	if s.Current != nil {
		fmt.Fprintf(&body, " · %s", safeTitle(s.Current.Title, 256))
	}
	fmt.Fprintf(&body, "\n\n**A seguir** · Reproduções na fila: %d\n", s.Queued)
	if len(s.Upcoming) == 0 {
		body.WriteString("Fila vazia.")
	}
	for i, entry := range s.Upcoming[start:min(start+size, len(s.Upcoming))] {
		fmt.Fprintf(&body, "**%d** · %s × %d\n", start+i+1, safeTitle(entry.Track.Title, 256), entry.Times)
	}
	embed := d.Embed{Title: fmt.Sprintf("Fila · Página %d/%d", page+1, pages), Description: body.String()}
	label := "Voltar ao player"
	if readOnly {
		label = "Atualizar fila"
	}
	return panel(embed, d.NewActionRow(
		d.NewSecondaryButton("Anterior", componentID(key, "page-"+strconv.Itoa(max(0, page-1)))).WithDisabled(page == 0),
		d.NewSecondaryButton("Próxima", componentID(key, "page-"+strconv.Itoa(page+1))).WithDisabled(page == pages-1),
		d.NewPrimaryButton(label, componentID(key, "refresh")),
	))
}

// searchPanel keeps option values aligned with the one-based session indices.
func searchPanel(tracks []player.Track, key string) d.MessageUpdate {
	if len(tracks) == 0 {
		return panel(d.Embed{Title: "Nenhum resultado encontrado."})
	}
	var options []d.StringSelectMenuOption
	for i, track := range tracks[:min(6, len(tracks))] {
		option := d.NewStringSelectMenuOption(panelText(track.Title, 100, false), strconv.Itoa(i+1))
		if track.Author != "" {
			option.Description = panelText(track.Author, 100, false)
		}
		options = append(options, option)
	}
	menu := d.NewStringSelectMenu(componentID(key, "pick"), "Escolha um vídeo", options...).WithMinValues(1).WithMaxValues(1)
	return panel(d.Embed{Title: "Resultados da busca", Description: "Escolha um vídeo em até 2 minutos."},
		d.NewActionRow(menu),
		d.NewActionRow(d.NewSecondaryButton("Cancelar", componentID(key, "cancel"))))
}
