package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"ahonbotto-dx/internal/markov"
	"gorm.io/gorm"
)

func openTest(t testing.TB, path string) *Store {
	t.Helper()
	s, err := Open(path)
	check(t, err)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestCache(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "db ?#", "sqlite.db")
	s := openTest(t, path)
	key := "dx-" + strings.Repeat("a", 64)
	const deadline = 1700000000
	hit := func(want bool) {
		t.Helper()
		got, err := s.Complete(ctx, key)
		check(t, err)
		if got != want {
			t.Fatalf("hit %v, want %v", got, want)
		}
	}
	expired := func(at int64, want ...string) {
		t.Helper()
		got, err := s.Expired(ctx, at)
		check(t, err)
		if !slices.Equal(got, want) {
			t.Fatalf("expired %v, want %v", got, want)
		}
	}
	hit(false)
	check(t, s.Begin(ctx, key))
	hit(false)
	check(t, s.Finish(ctx, key))
	hit(true)
	check(t, s.Release(ctx, key, deadline))
	check(t, s.Close())
	s = openTest(t, path)
	expired(deadline - 1)
	expired(deadline, key)
	hit(true)
	expired(deadline)
	check(t, s.Release(ctx, key, deadline))
	check(t, s.Begin(ctx, key))
	expired(deadline)
	hit(false)
	check(t, s.Release(ctx, key, deadline))
	hit(false)
	expired(deadline, key)
	check(t, s.Forget(ctx, key))
	expired(deadline)
	check(t, s.Begin(ctx, key))
	check(t, s.Finish(ctx, key))
	check(t, s.Forget(ctx, key))
	hit(false)
}

func toggle(t testing.TB, s *Store, guild, channel string) markov.Chain {
	t.Helper()
	c, err := s.Toggle(t.Context(), guild, channel)
	check(t, err)
	return c
}

func sentences(t *testing.T, s *Store, c markov.Chain, n int, want ...markov.Sentence) {
	t.Helper()
	got, err := s.Sentences(t.Context(), c.ID, n)
	check(t, err)
	if !slices.Equal(got, want) {
		t.Fatalf("sentences %v, want %v", got, want)
	}
}

func TestRetentionAndToggle(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), DefaultPath)
	s := openTest(t, path)
	a := toggle(t, s, "1", "2")
	b := toggle(t, s, "3", "4")
	if !a.Enabled || !b.Enabled || a.ID == b.ID {
		t.Fatal(a, b)
	}
	rows := []markov.Sentence{
		{ID: "9", Text: "first", Timestamp: 1700000000001},
		{ID: "10", Text: "second", Timestamp: 1700000000001},
		{ID: "11", Text: "third", Timestamp: 1700000000002},
	}
	check(t, s.Append(ctx, a, rows, 3))
	sentences(t, s, a, 2, rows[1:]...)
	other := markov.Sentence{ID: "12", Text: "other", Timestamp: 1}
	check(t, s.Append(ctx, b, []markov.Sentence{other, rows[1]}, 3))
	check(t, s.Append(ctx, a, []markov.Sentence{{ID: "10", Text: "duplicate", Timestamp: 0}, {ID: "1", Text: "old", Timestamp: 1}}, 2))
	check(t, s.Close())
	s = openTest(t, path)
	sentences(t, s, a, 10, rows[1:]...)
	off := toggle(t, s, "1", "5")
	if off.Enabled || off.ID != a.ID {
		t.Fatal(off)
	}
	if err := s.Append(ctx, a, rows, 3); !errors.Is(err, ErrStaleChain) {
		t.Fatal(err)
	}
	sentences(t, s, a, 10)
	chains, err := s.Enabled(ctx)
	check(t, err)
	if !slices.Equal(chains, []markov.Chain{b}) {
		t.Fatal(chains)
	}
	next := toggle(t, s, "1", "5")
	if !next.Enabled || next.ID != a.ID || next.Channel != "5" {
		t.Fatal(next)
	}
	for _, bad := range []markov.Chain{a, off, {ID: next.ID, Guild: "3", Channel: "5", Enabled: true}, {ID: b.ID, Guild: "1", Channel: "5", Enabled: true}} {
		if err := s.Append(ctx, bad, rows, 3); !errors.Is(err, ErrStaleChain) {
			t.Fatal(bad, err)
		}
	}
	sentences(t, s, next, 3)
	sentences(t, s, b, 3, other)
	check(t, s.Append(ctx, next, rows, 0))
	sentences(t, s, next, 3)
}

func TestRollback(t *testing.T) {
	ctx := t.Context()
	s := openTest(t, ":memory:")
	c := toggle(t, s, "1", "2")
	first := markov.Sentence{ID: "1", Text: "first", Timestamp: 1}
	check(t, s.Append(ctx, c, []markov.Sentence{first}, 2))
	_, err := s.db.Exec(`CREATE TRIGGER block_purge BEFORE DELETE ON markov_chain_sentences
 BEGIN SELECT RAISE(ABORT,'blocked'); END;`)
	check(t, err)
	if err := s.Append(ctx, c, []markov.Sentence{{ID: "2", Text: "new", Timestamp: 2}}, 1); err == nil {
		t.Fatal("trim succeeded")
	}
	sentences(t, s, c, 10, first)
	if _, err := s.Toggle(ctx, "1", "2"); err == nil {
		t.Fatal("disable succeeded")
	}
	chains, err := s.Enabled(ctx)
	check(t, err)
	if !slices.Equal(chains, []markov.Chain{c}) {
		t.Fatal(chains)
	}
	sentences(t, s, c, 10, first)
}

func TestConcurrentDisable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sqlite.db")
	s := openTest(t, path)
	writer := openTest(t, path)
	c := toggle(t, s, "1", "2")
	ctx := t.Context()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 20 {
		wg.Go(func() {
			<-start
			err := writer.Append(ctx, c, []markov.Sentence{{ID: fmt.Sprint(i), Text: "test"}}, 20)
			if err != nil && !errors.Is(err, ErrStaleChain) {
				t.Error(err)
			}
		})
	}
	close(start)
	off := toggle(t, s, "1", "2")
	wg.Wait()
	if off.Enabled {
		t.Fatal(off)
	}
	sentences(t, s, c, 20)
}

func TestErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid")
	check(t, os.WriteFile(path, []byte("not a database"), 0600))
	if s, err := Open(path); err == nil {
		s.Close()
		t.Fatal("accepted invalid database")
	}
	s := openTest(t, ":memory:")
	c := toggle(t, s, "1", "2")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Append(ctx, c, nil, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.Toggle(ctx, "1", "2"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.Complete(ctx, "key"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Append(t.Context(), c, nil, -1); err == nil {
		t.Fatal("negative retention")
	}
	if _, err := s.Sentences(t.Context(), c.ID, -1); err == nil {
		t.Fatal("negative limit")
	}
}

func TestUnreleased(t *testing.T) {
	s := openTest(t, ":memory:")
	ctx := t.Context()
	_, err := s.db.Exec("INSERT INTO media VALUES ('partial',NULL,0),('hit',NULL,1),('released',1,1),(NULL,NULL,0)")
	check(t, err)
	got, err := s.Unreleased(ctx)
	check(t, err)
	if !slices.Equal(got, []string{"hit", "partial"}) {
		t.Fatal(got)
	}
}

// BenchmarkAppend3500 measures live and bulk appends to a full 3,500-row
// window. Each iteration inserts fresh IDs and evicts the same number of rows.
func BenchmarkAppend3500(b *testing.B) {
	const limit = 3500
	for _, size := range []int{1, limit} {
		b.Run(fmt.Sprintf("batch=%d", size), func(b *testing.B) {
			s := openTest(b, ":memory:")
			c := toggle(b, s, "1", "2")
			batch := make([]markov.Sentence, limit)
			const firstID int64 = 1_000_000_000_000_000_000
			id := firstID
			appendBatch := func() {
				for i := range batch {
					id++
					batch[i] = markov.Sentence{ID: strconv.FormatInt(id, 10), Text: "synthetic", Timestamp: 1700000000000 + (id-firstID)/4}
				}
				check(b, s.Append(b.Context(), c, batch, limit))
			}
			appendBatch()
			batch = batch[:size]
			for b.Loop() {
				appendBatch()
			}
			rows, err := s.Sentences(b.Context(), c.ID, limit+1)
			check(b, err)
			if len(rows) != limit || rows[limit-1] != batch[size-1] {
				b.Fatal("incorrect retained window")
			}
		})
	}
}

func TestReenableRollback(t *testing.T) {
	s := openTest(t, ":memory:")
	_, err := s.db.Exec(`
 INSERT INTO markov_chain VALUES(1,'12','34',0);
 INSERT INTO markov_chain_sentences VALUES('123','stale',1,1);
 CREATE TRIGGER block_purge BEFORE DELETE ON markov_chain_sentences
 BEGIN SELECT RAISE(ABORT,'blocked'); END;`)
	check(t, err)
	if _, err := s.Toggle(t.Context(), "12", "56"); err == nil {
		t.Fatal("reenabled despite failed purge")
	}
	var channel string
	var enabled bool
	check(t, s.db.QueryRow("SELECT channel,enabled FROM markov_chain WHERE id=1").Scan(&channel, &enabled))
	if channel != "34" || enabled {
		t.Fatalf("channel=%s enabled=%v", channel, enabled)
	}
	sentences(t, s, markov.Chain{ID: 1}, 10, markov.Sentence{ID: "123", Text: "stale", Timestamp: 1})
}

func TestRetentionPlan(t *testing.T) {
	s := openTest(t, ":memory:")
	query := s.orm.ToSQL(func(tx *gorm.DB) *gorm.DB { return trimSentences(tx, 1, 3500) })
	t.Log(query)
	rows, err := s.db.Query("EXPLAIN QUERY PLAN " + query)
	check(t, err)
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var detail string
		check(t, rows.Scan(new(int), new(int), new(int), &detail))
		plan = append(plan, detail)
	}
	check(t, rows.Err())
	details := strings.Join(plan, "\n")
	t.Log(details)
	if !strings.Contains(details, "idx_markov_chain_sentences_newest") || strings.Contains(details, "TEMP B-TREE") {
		t.Fatalf("expected indexed retention without sorting:\n%s", details)
	}
}

func TestAppendFullWindow(t *testing.T) {
	const limit = 3500
	s := openTest(t, ":memory:")
	c := toggle(t, s, "1", "2")
	rows := make([]markov.Sentence, limit)
	for i := range rows {
		rows[i] = markov.Sentence{ID: strconv.Itoa(i + 1), Text: "synthetic", Timestamp: 1700000000000}
	}
	batch := slices.Clone(rows)
	slices.Reverse(batch)
	check(t, s.Append(t.Context(), c, batch, limit))
	newestRow := markov.Sentence{ID: "18446744073709551614", Text: "new", Timestamp: rows[0].Timestamp}
	check(t, s.Append(t.Context(), c, []markov.Sentence{newestRow, rows[0]}, limit))
	sentences(t, s, c, limit+1, append(rows[1:], newestRow)...)
}

func TestAppendChunkRollback(t *testing.T) {
	s := openTest(t, ":memory:")
	c := toggle(t, s, "1", "2")
	_, err := s.db.Exec(`CREATE TRIGGER block_last BEFORE INSERT ON markov_chain_sentences
 WHEN NEW.id='101' BEGIN SELECT RAISE(ABORT,'blocked'); END;`)
	check(t, err)
	batch := make([]markov.Sentence, 101)
	for i := range batch {
		batch[i] = markov.Sentence{ID: strconv.Itoa(i + 1), Text: "synthetic", Timestamp: int64(i)}
	}
	if err := s.Append(t.Context(), c, batch, len(batch)); err == nil {
		t.Fatal("inserted blocked sentence")
	}
	sentences(t, s, c, len(batch))
}
