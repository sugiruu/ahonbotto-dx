package markov

import (
	"strings"
	"unicode/utf16"
)

const maxReplyUTF16Units = 2000

// generate walks the model, occasionally starting with a retained word from latest.
//
// Repeated transitions are retained so sampling reflects their frequency.
// An empty successor ends a sentence. Restart at a sentence boundary when
// a short path runs out before the configured minimum.
// Discord's UTF-16 limit takes precedence over the minimum. If the first
// word alone exceeds the limit, generate returns an empty reply.
func (m *model) generate(s *Service, latest string) string {
	starts := m.next[""]
	if starts == nil {
		return ""
	}
	pick := func(c *choices) string {
		return c.slots[int(s.random()*float64(len(c.slots)))].word
	}
	word := pick(starts)
	if s.random() < .1 {
		if words := strings.Fields(latest); len(words) > 0 {
			seed := words[int(s.random()*float64(len(words)))]
			if m.next[seed] != nil {
				word = seed
			}
		}
	}
	var output strings.Builder
	remaining := maxReplyUTF16Units
	for n := 1; n <= s.cfg.MaxWords; n++ {
		if n > 1 {
			remaining-- // Reserve the separating space.
		}
		for _, r := range word {
			remaining -= utf16.RuneLen(r)
			if remaining < 0 {
				return output.String()
			}
		}
		if n > 1 {
			output.WriteByte(' ')
		}
		output.WriteString(word)
		word = pick(m.next[word])
		if word == "" {
			if n >= s.cfg.MinWords {
				break
			}
			word = pick(starts)
		}
	}
	return output.String()
}
