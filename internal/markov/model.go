package markov

import (
	"slices"
	"strings"
)

// model holds one guild's transitions. The empty word marks both boundaries,
// so next[""] contains sentence starts. The caller serializes access.
type model struct {
	next map[string]*choices
}

// choices stores one slot per occurrence for uniform sampling. For common
// words, positions maps each successor to its slots for fast eviction.
type choices struct {
	slots     []slot
	positions map[string][]int
}

type slot struct {
	word  string
	index int // index within positions[word]
}

func (c *choices) add(word string) {
	// Avoid allocating a reverse index for short lists.
	if c.positions == nil && len(c.slots) == 16 {
		c.positions = make(map[string][]int)
		for i, item := range c.slots {
			c.slots[i].index = len(c.positions[item.word])
			c.positions[item.word] = append(c.positions[item.word], i)
		}
	}
	item := slot{word: word}
	if c.positions != nil {
		item.index = len(c.positions[word])
		c.positions[word] = append(c.positions[word], len(c.slots))
	}
	c.slots = append(c.slots, item)
}

func (c *choices) remove(word string) {
	if c.positions == nil {
		i := slices.Index(c.slots, slot{word: word})
		if i >= 0 {
			c.slots = slices.Delete(c.slots, i, i+1)
		}
		return
	}
	indices := c.positions[word]
	if len(indices) == 0 {
		return
	}
	i := indices[len(indices)-1]
	if len(indices) == 1 {
		delete(c.positions, word)
	} else {
		c.positions[word] = indices[:len(indices)-1]
	}
	// Fill the gap with the last occurrence and repair its reverse index.
	last := len(c.slots) - 1
	if i != last {
		moved := c.slots[last]
		c.slots[i] = moved
		c.positions[moved.word][moved.index] = i
	}
	c.slots[last] = slot{}
	c.slots = c.slots[:last]
}

// add learns one sentence, including its start and terminal transitions.
func (m *model) add(row Sentence) {
	if m.next == nil {
		m.next = make(map[string]*choices)
	}
	transitions(row.Text, func(from, to string) {
		c := m.next[from]
		if c == nil {
			c = &choices{}
			m.next[from] = c
		}
		c.add(to)
	})
}

// remove reverses one previous add when a sentence leaves the retained history.
func (m *model) remove(row Sentence) {
	transitions(row.Text, func(from, to string) {
		if c := m.next[from]; c != nil {
			c.remove(to)
			if len(c.slots) == 0 {
				delete(m.next, from)
			}
		}
	})
}

func transitions(text string, visit func(from, to string)) {
	prev := ""
	for word := range strings.FieldsSeq(text) {
		visit(prev, word)
		prev = word
	}
	if prev != "" {
		visit(prev, "")
	}
}
