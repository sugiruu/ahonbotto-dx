package markov

import (
	"fmt"
	"maps"
	"strings"
	"testing"
)

// generate builds a temporary model for callers with a snapshot of rows.
func (s *Service) generate(rows []Sentence, latest string) string {
	var m model
	for _, row := range rows {
		m.add(row)
	}
	return m.generate(s, latest)
}

func TestModelWeightedGeneration(t *testing.T) {
	var m model
	s := New(nil, nil, Config{MinWords: 1, MaxWords: 3})
	s.random = func() float64 { return 0 }
	m.add(Sentence{Text: " \t\n"})
	if got := m.generate(s, "missing"); got != "" {
		t.Fatalf("empty model generated %q", got)
	}
	row := Sentence{Text: "lua azul"}
	m.add(row)
	m.add(row)
	m.add(Sentence{Text: "lua"})
	m.add(Sentence{Text: "sol"})
	for _, tc := range []struct {
		start, seed, next float64
		latest, want      string
	}{
		{.74, .1, .66, "azul", "lua azul"},
		{.74, .5, .67, "", "lua"},
		{.75, .5, 0, "", "sol"},
		{0, .09, .9, "lua azul", "azul"},
		{0, 0, 0, "missing", "lua azul"},
	} {
		draws := []float64{tc.start, tc.seed, tc.next, 0, 0}
		s.random = func() float64 {
			v := draws[0]
			draws = draws[1:]
			return v
		}
		if got := m.generate(s, tc.latest); got != tc.want {
			t.Errorf("%+v generated %q", tc, got)
		}
	}
	m.remove(row)
	s.random = func() float64 { return .55 }
	if got := m.generate(s, ""); got != "lua" {
		t.Fatalf("after removing one duplicate got %q", got)
	}
	m.remove(row)
	s.random = func() float64 { return 0 }
	if got := m.generate(s, "azul"); got != "lua" {
		t.Fatalf("evicted seed generated %q", got)
	}
}

func TestModelReplyUTF16Limit(t *testing.T) {
	s := New(nil, nil, Config{MinWords: 3, MaxWords: 3})
	s.random = func() float64 { return 0 }
	prefix := strings.Repeat("🌙", 999)
	for _, tc := range []struct{ name, input, want string }{
		{"exact fit", prefix + " é fim", prefix + " é"},
		{"space counts", prefix + " ab fim", prefix},
		{"surrogate pair", prefix + " 🌞 fim", prefix},
		{"restart at limit", prefix + "🌙", prefix + "🌙"},
		{"oversized first word", strings.Repeat("x", 100000) + " fim", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := s.generate([]Sentence{{Text: tc.input}}, "")
			if got != tc.want {
				t.Fatalf("unexpected reply (%d bytes, want %d)", len(got), len(tc.want))
			}
		})
	}
}

func TestModelCycleAndReuse(t *testing.T) {
	var m model
	s := New(nil, nil, Config{MinWords: 3, MaxWords: 4})
	s.random = func() float64 { return 0 }
	row := Sentence{Text: "lua lua lua"}
	m.add(row)
	if got := m.generate(s, ""); got != "lua lua lua lua" {
		t.Fatalf("cycle generated %q", got)
	}
	m.remove(row)
	if got := m.generate(s, row.Text); got != "" {
		t.Fatalf("drained model generated %q", got)
	}
	m.add(Sentence{Text: "sol"})
	if got := m.generate(s, row.Text); got != "sol sol sol" {
		t.Fatalf("restart generated %q", got)
	}
}

// Compare every retained occurrence against a fresh count through repeated
// evictions, including self-loops, shared endings and duplicate sentences.
func TestModelRollingWindow(t *testing.T) {
	var m model
	type edge struct{ from, to string }
	var rows []Sentence
	check := func() {
		t.Helper()
		want := make(map[edge]int)
		for _, row := range rows {
			words := strings.Fields(row.Text)
			for i, word := range words {
				if i == 0 {
					want[edge{"", word}]++
				}
				next := ""
				if i+1 < len(words) {
					next = words[i+1]
				}
				want[edge{word, next}]++
			}
		}
		got := make(map[edge]int)
		for from, c := range m.next {
			if len(c.slots) == 0 {
				t.Fatalf("empty choices for %q", from)
			}
			for i, item := range c.slots {
				got[edge{from, item.word}]++
				if c.positions != nil && c.positions[item.word][item.index] != i {
					t.Fatalf("broken index for %q at %d", from, i)
				}
			}
		}
		if !maps.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	for i := range 200 {
		row := Sentence{Text: fmt.Sprintf("a%d\u2003b b c%d b", i%7, i%13)}
		rows = append(rows, row)
		m.add(row)
		if len(rows) > 35 {
			m.remove(rows[0])
			rows = rows[1:]
		}
		check()
	}
	for len(rows) > 0 {
		m.remove(rows[0])
		rows = rows[1:]
		check()
	}
}

func BenchmarkModel3500(b *testing.B) {
	rows := make([]Sentence, 3500)
	var m model
	for i := range rows {
		rows[i] = Sentence{Text: fmt.Sprintf("inicio%d uma palavra comum fim%d", i, i%100)}
		m.add(rows[i])
	}
	s := New(nil, nil, Config{})
	latest := rows[0].Text
	b.Run("Generate", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			m.generate(s, latest)
		}
	})
	b.Run("EvictAndAdd", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			m.remove(rows[i])
			m.add(rows[i])
			i = (i + 1) % len(rows)
		}
	})
	b.Run("RebuildAndGenerate", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			s.generate(rows, latest)
		}
	})
}
