package markov

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

type memory struct {
	chain   Chain
	rows    []Sentence
	batches []int
	fail    error
}

func (m *memory) Toggle(_ context.Context, g, c string) (Chain, error) {
	m.chain = Chain{1, g, c, !m.chain.Enabled}
	m.rows = nil
	return m.chain, nil
}

func (m *memory) Enabled(context.Context) ([]Chain, error) { return []Chain{m.chain}, nil }

func (m *memory) SentencesAsync(_ context.Context, _ int64, n int) func() ([]Sentence, error) {
	return func() ([]Sentence, error) { return slices.Clone(m.rows[:min(n, len(m.rows))]), nil }
}

func (m *memory) Append(_ context.Context, c Chain, b []Sentence, n int) error {
	if m.fail != nil {
		return m.fail
	}
	if c != m.chain || !c.Enabled {
		return errors.New("stale append")
	}
	m.batches = append(m.batches, len(b))
	m.rows = append(m.rows, b...)
	return nil
}

type fetch func(context.Context, string, string, string, int) ([]Message, error)

func (f fetch) Fetch(ctx context.Context, g, c, b string, n int) ([]Message, error) {
	return f(ctx, g, c, b, n)
}

func msg(i int) Message {
	return Message{Guild: "1", Channel: "2", ID: fmt.Sprint(i), Text: "lua azul", Timestamp: int64(i) * 1000}
}

func enable(t *testing.T, s *Service) {
	t.Helper()
	if c, err := s.Toggle(t.Context(), "1", "2"); err != nil || !c.Enabled {
		t.Fatal(c, err)
	}
}

func TestHistoryAndLiveFilters(t *testing.T) {
	var db memory
	bad := []Message{msg(13), msg(12), msg(11), msg(5), msg(4), msg(3), msg(2), msg(1)}
	bad[0].Bot = true
	bad[1].Embeds = true
	bad[2].Text = "!cmd"
	bad[3].Text = "??cmd"
	bad[4].Text = "a ```go"
	bad[5].Text = "  "
	bad[6].Channel = "3"
	bad[7].Guild = "4"
	var cursors []string
	h := fetch(func(_ context.Context, g, c, b string, n int) ([]Message, error) {
		if g != "1" || c != "2" || n > 100 || n <= 0 {
			t.Fatal(g, c, n)
		}
		cursors = append(cursors, b)
		switch b {
		case "":
			return []Message{bad[2], bad[0], bad[1]}, nil
		case "11":
			return append([]Message{msg(9)}, bad[3:]...), nil
		case "1":
			return nil, nil
		default:
			t.Fatalf("unexpected cursor %q", b)
			return nil, nil
		}
	})
	s := New(&db, h, Config{Limit: 10, Prefixes: []string{"!", "??"}})
	enable(t, s)
	if err := s.Import(t.Context(), "1"); err != nil {
		t.Fatal(err)
	}
	for _, m := range append(bad, msg(9), msg(10)) {
		if out, err := s.Learn(t.Context(), m); err != nil || out != "" {
			t.Fatal(out, err)
		}
	}
	if !slices.Equal(cursors, []string{"", "11", "1"}) || !slices.Equal(db.rows, []Sentence{{"9", "lua azul", 9000}, {"10", "lua azul", 10000}}) {
		t.Fatal(cursors, db.rows)
	}
}

func TestRestoreResumesAndStopsAtLimit(t *testing.T) {
	db := memory{chain: Chain{1, "1", "2", true}, rows: []Sentence{{"5", "lua azul", 5000}, {"6", "lua azul", 6000}}}
	calls := 0
	h := fetch(func(_ context.Context, g, c, b string, n int) ([]Message, error) {
		calls++
		if b != "5" {
			t.Fatal(b)
		}
		return []Message{msg(3), msg(4)}, nil
	})
	for range 2 {
		s := New(&db, h, Config{Limit: 3})
		if err := s.Load(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.Backfill(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 || len(db.rows) != 3 || db.rows[2].ID != "4" {
		t.Fatal(calls, db.rows)
	}
}

func TestDisableDuringImportInvalidatesEvenReusedID(t *testing.T) {
	var db memory
	started, release := make(chan struct{}), make(chan struct{})
	h := fetch(func(ctx context.Context, g, c, b string, n int) ([]Message, error) {
		close(started)
		<-release
		if ctx.Err() == nil {
			t.Error("fetch not canceled")
		}
		return []Message{msg(1)}, nil
	})
	s := New(&db, h, Config{Limit: 1})
	enable(t, s)
	done := make(chan error, 1)
	go func() { done <- s.Import(t.Context(), "1") }()
	<-started
	if c, err := s.Toggle(t.Context(), "1", "2"); err != nil || c.Enabled {
		t.Fatal(c, err)
	}
	enable(t, s)
	close(release)
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(db.batches) != 0 {
		t.Fatal(db.batches)
	}
}

func TestReadinessProbabilityAndFailure(t *testing.T) {
	var db memory
	s := New(&db, nil, Config{Limit: 10, MinWords: 2, MaxWords: 2, MinIncrease: 5, MaxIncrease: 15})
	s.now = func() time.Time { return time.Unix(0, 0) }
	s.random = func() float64 { return .5 }
	enable(t, s)
	for i := 1; i <= 10; i++ {
		if i == 9 {
			db.fail = errors.New("write")
			if out, err := s.Learn(t.Context(), msg(i)); !errors.Is(err, db.fail) || out != "" {
				t.Fatal(out, err)
			}
			db.fail = nil
		}
		out, err := s.Learn(t.Context(), msg(i))
		if err != nil || (i == 9) != (out != "") {
			t.Fatal(i, out, err)
		}
	}
}

func TestDailyLocalMinute(t *testing.T) {
	var db memory
	s := New(&db, nil, Config{Limit: 1, MinWords: 2, MaxWords: 2})
	s.random = func() float64 { return .99 }
	enable(t, s)
	for i, minute := range []int{19, 20, 20, 21, 20 + 1440} {
		s.now = func() time.Time { return time.Date(2026, 1, 1, 19, minute, 0, 0, time.UTC) }
		out, err := s.Learn(t.Context(), msg(i+1))
		if err != nil || (i == 1 || i == 4) != (out == "lua azul") {
			t.Fatal(i, out, err)
		}
	}
}

func TestImportRetryAndRepeatedPage(t *testing.T) {
	var db memory
	failure := errors.New("fetch")
	calls := 0
	h := fetch(func(_ context.Context, g, c, b string, n int) ([]Message, error) {
		calls++
		switch calls {
		case 1:
			return nil, failure
		case 2, 3:
			return []Message{msg(4), msg(4), msg(3)}, nil
		default:
			t.Fatal("did not stop on repeated page")
			return nil, nil
		}
	})
	s := New(&db, h, Config{Limit: 10})
	enable(t, s)
	if err := s.Import(t.Context(), "1"); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	if err := s.Import(t.Context(), "1"); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || !slices.Equal(db.batches, []int{2}) {
		t.Fatal(calls, db.batches)
	}
}

func TestRandomIncreaseAndRoll(t *testing.T) {
	for _, tc := range []struct {
		increase, roll float64
		reply          bool
	}{
		{.1, .5, false}, {.9, .5, true}, {.9, .99, false},
	} {
		var db memory
		s := New(&db, nil, Config{Limit: 1, MinIncrease: 10, MaxIncrease: 90})
		s.now = func() time.Time { return time.Unix(0, 0) }
		draws := []float64{tc.increase, tc.roll}
		s.random = func() float64 {
			if len(draws) == 0 {
				return .5
			}
			v := draws[0]
			draws = draws[1:]
			return v
		}
		enable(t, s)
		out, err := s.Learn(t.Context(), msg(1))
		if err != nil || (out != "") != tc.reply {
			t.Fatal(tc, out, err)
		}
	}
}

func TestOldEventCannotSeedFromEvictedText(t *testing.T) {
	var db memory
	s := New(&db, nil, Config{Limit: 1, MinWords: 2, MaxWords: 2, MinIncrease: 100})
	s.random = func() float64 { return 0 }
	enable(t, s)
	if _, err := s.Learn(t.Context(), msg(2)); err != nil {
		t.Fatal(err)
	}
	stale := msg(1)
	stale.Text = "antigo"
	if out, err := s.Learn(t.Context(), stale); err != nil || out != "" {
		t.Fatal(out, err)
	}
}

func TestGenerationTransitionsAndLength(t *testing.T) {
	s := New(nil, nil, Config{MinWords: 4, MaxWords: 5})
	s.random = func() float64 { return .75 }
	if got := s.generate([]Sentence{{Text: "um dois tres"}, {Text: "zero dois quatro"}}, ""); got != "zero dois quatro zero dois" {
		t.Fatal(got)
	}
	if got := s.generate([]Sentence{{Text: "lua azul"}}, ""); got != "lua azul lua azul" {
		t.Fatal(got)
	}
	s.random = func() float64 { return 0 }
	if got := s.generate([]Sentence{{Text: "lua azul"}}, "azul"); got != "azul lua azul lua azul" {
		t.Fatal(got)
	}
}

type guildStores map[string]*memory

func (stores guildStores) Toggle(ctx context.Context, g, c string) (Chain, error) {
	return stores[g].Toggle(ctx, g, c)
}
func (stores guildStores) Append(ctx context.Context, c Chain, b []Sentence, n int) error {
	return stores[c.Guild].Append(ctx, c, b, n)
}
func (stores guildStores) Enabled(context.Context) ([]Chain, error) { panic("unexpected restore") }
func (stores guildStores) SentencesAsync(context.Context, int64, int) func() ([]Sentence, error) {
	panic("unexpected restore")
}

func TestGuildsHaveIndependentDailyRepliesAndVocabulary(t *testing.T) {
	stores := guildStores{"1": {}, "3": {}}
	s := New(stores, nil, Config{Limit: 2, MinWords: 2, MaxWords: 2})
	s.now = func() time.Time { return time.Date(2026, 1, 1, 19, 20, 0, 0, time.UTC) }
	s.random = func() float64 { return .99 }
	enable(t, s)
	if _, err := s.Toggle(t.Context(), "3", "4"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		a, b := msg(i), msg(i+10)
		b.Guild, b.Channel, b.Text = "3", "4", "sol verde"
		for _, m := range []Message{a, b} {
			want := ""
			if i == 2 {
				want = m.Text
			}
			if got, err := s.Learn(t.Context(), m); err != nil || got != want {
				t.Fatalf("guild %s got %q, %v", m.Guild, got, err)
			}
		}
	}
}

func TestLiveDuringImportDeduplicatesAndBoundsWrites(t *testing.T) {
	var db memory
	started, release := make(chan struct{}), make(chan struct{})
	h := fetch(func(ctx context.Context, g, c, b string, n int) ([]Message, error) {
		page := make([]Message, 0, n)
		start := 201
		if b == "" {
			close(started)
			<-release
		} else if b == "102" {
			start = 101
		} else {
			return nil, fmt.Errorf("unexpected cursor %s", b)
		}
		for i := range n {
			page = append(page, msg(start-i))
		}
		return page, nil
	})
	s := New(&db, h, Config{Limit: 120})
	enable(t, s)
	done := make(chan error, 1)
	go func() { done <- s.Import(t.Context(), "1") }()
	<-started
	_, err := s.Learn(t.Context(), msg(201))
	close(release)
	if importErr := <-done; err != nil || importErr != nil {
		t.Fatal(err, importErr)
	}
	if !slices.Equal(db.batches, []int{1, 99, 20}) || db.rows[119].ID != "82" {
		t.Fatal(db.batches)
	}
}

func TestFilteredMessagesAccumulateChanceOnlyInEnabledChannel(t *testing.T) {
	var db memory
	s := New(&db, nil, Config{Limit: 1, MinIncrease: 30, MaxIncrease: 30})
	enable(t, s)
	s.now = func() time.Time { return time.Unix(0, 0) }
	s.random = func() float64 { return .5 }
	filtered := msg(1)
	filtered.Text = "!help"
	other := filtered
	other.Channel = "3"
	bot := filtered
	bot.Bot = true
	for _, m := range []Message{other, bot, filtered} {
		if out, err := s.Learn(t.Context(), m); err != nil || out != "" {
			t.Fatal(out, err)
		}
	}
	if len(db.rows) != 0 || s.state("1").chance != 30 {
		t.Fatal("invalid probability or learned filtered content")
	}
	if out, err := s.Learn(t.Context(), msg(2)); err != nil || out == "" {
		t.Fatal(out, err)
	}
}

func TestRestoreFullWindowAndInvalidateOldJobs(t *testing.T) {
	db := memory{chain: Chain{1, "1", "2", true}, rows: []Sentence{{"1", "old", 1000}}}
	s := New(&db, nil, Config{Limit: 1, MinWords: 1, MaxWords: 1, MinIncrease: 100})
	if err := s.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, release, ok := s.MessageContext(t.Context(), "1", "2")
	if !ok {
		t.Fatal("full cache missing before backfill")
	}
	defer release()
	m := msg(2)
	m.Text = "new"
	db.fail = errors.New("rollback")
	if _, err := s.Learn(ctx, m); !errors.Is(err, db.fail) {
		t.Fatal(err)
	}
	g := s.state("1")
	if g.contains("2") || !g.contains("1") || g.model.generate(s, "") != "old" {
		t.Fatal("uncommitted message published")
	}
	db.fail = nil
	if out, err := s.Learn(ctx, m); err != nil || out != "new" || g.contains("1") || !g.contains("2") {
		t.Fatal(out, err)
	}
	if _, err := s.Toggle(t.Context(), "1", "2"); err != nil {
		t.Fatal(err)
	}
	enable(t, s)
	if ctx.Err() != context.Canceled || len(g.ids) != 0 || len(g.model.next) != 0 {
		t.Fatal("stale model or delivery")
	}
	if _, err := s.Learn(ctx, msg(3)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
