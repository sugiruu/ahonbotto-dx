package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"ahonbotto-dx/internal/player"
)

const id = "abcdefgh-_1"

type upstream struct {
	tracks []player.Track
	stream io.Reader
	opens  int
}

func (p *upstream) Search(context.Context, string) ([]player.Track, error) { return p.tracks, nil }
func (p *upstream) Resolve(_ context.Context, key string) (player.Track, error) {
	for _, t := range p.tracks {
		if t.ID == key {
			return t, nil
		}
	}
	return player.Track{}, ErrVideo
}
func (p *upstream) Stream(context.Context, string) (io.ReadCloser, error) {
	p.opens++
	if p.stream != nil {
		return io.NopCloser(p.stream), nil
	}
	return io.NopCloser(strings.NewReader("opus")), nil
}

func TestVideoID(t *testing.T) {
	for _, in := range []string{id, " https://youtu.be/" + id + "?t=12 ", "http://m.youtube.com/watch?v=" + id, "https://www.youtube.com/shorts/" + id, "https://youtube.com/embed/" + id} {
		if got, err := VideoID(in); got != id || err != nil {
			t.Errorf("%q got %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", id + "1", "../abcdefgh", "https://youtube.com.evil/watch?v=" + id, "https://user@youtube.com/watch?v=" + id, "ftp://youtu.be/" + id, "https://youtube.com/live/" + id, "https://youtube.com/playlist?list=" + id, "https://youtu.be/" + id + "?list=PL", "https://youtube.com/watch?v=" + id + "&v=" + id, "https://youtu.be/" + id + "/extra"} {
		if _, err := VideoID(in); !errors.Is(err, ErrVideo) {
			t.Errorf("accepted %q", in)
		}
	}
}

func TestSearchSelectRelated(t *testing.T) {
	ctx := t.Context()
	first := player.Track{ID: id, Title: "title"}
	p := &upstream{tracks: []player.Track{{ID: "bad"}, {ID: "12345678901", Local: "clip"}, first, first}}
	for n := 1; n <= 7; n++ {
		p.tracks = append(p.tracks, player.Track{ID: fmt.Sprintf("%011d", n)})
	}
	s := New(p, nil, "", 0, 0)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	tracks, err := s.Search(ctx, "1", "2", "query")
	if err != nil || len(tracks) != 6 || tracks[0] != first || tracks[5].ID != "00000000005" {
		t.Fatalf("search %v %v", tracks, err)
	}
	tracks[0] = player.Track{}
	for _, a := range []audience{{"2", "2"}, {"1", "3"}} {
		if _, err := s.Select(ctx, a.guild, a.user, 1); !errors.Is(err, ErrSelection) {
			t.Fatal(err)
		}
	}
	for _, i := range []int{-1, 0, 7} {
		if _, err := s.Select(ctx, "1", "2", i); !errors.Is(err, ErrSelection) {
			t.Fatal(err)
		}
	}
	got, err := s.Related(ctx, first)
	if err != nil || got.ID != "00000000001" {
		t.Fatalf("related %v %v", got, err)
	}
	now = now.Add(119 * time.Second)
	got, err = s.Select(ctx, "1", "2", 1)
	if err != nil || got != first {
		t.Fatalf("selection %v %v", got, err)
	}
	now = now.Add(time.Second)
	if _, err := s.Select(ctx, "1", "2", 1); !errors.Is(err, ErrSelection) {
		t.Fatal(err)
	}
	if _, err := s.Resolve(ctx, "12345678901"); !errors.Is(err, ErrVideo) {
		t.Fatal("allowed provider to set local filename")
	}
}

func TestRelatedDuration(t *testing.T) {
	current := player.Track{ID: id, Title: "song", Duration: 2 * time.Minute}
	short := player.Track{ID: "00000000002", Duration: time.Minute}
	p := &upstream{tracks: []player.Track{current, {ID: "00000000001", Duration: 3 * time.Minute}, {ID: "00000000003"}, short}}
	s := New(p, nil, "", 0, 0)
	got, err := s.Related(t.Context(), current)
	check(t, err)
	if got != short {
		t.Fatal(got)
	}
}

func TestUnusedSearchExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(&upstream{tracks: []player.Track{{ID: id}}}, nil, "", 0, 0)
		search := func(user string) { _, err := s.Search(t.Context(), "1", user, "query"); check(t, err) }
		search("a")
		search("b")
		time.Sleep(time.Minute)
		search("b")
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(s.searches) != 1 {
			t.Fatal(s.searches)
		}
		_, err := s.Select(t.Context(), "1", "b", 1)
		check(t, err)
	})
}

type snippets struct{ *upstream }

func (p snippets) Search(context.Context, string) ([]player.Track, error) {
	return []player.Track{{ID: "00000000001"}, {ID: "00000000002"}, {ID: "00000000003"}}, nil
}
func TestRelatedResolvesMissingDurations(t *testing.T) {
	p := snippets{&upstream{tracks: []player.Track{{ID: "00000000001", Duration: 4 * time.Minute}, {ID: "00000000002", Duration: time.Minute}}}}
	s := New(p, nil, "", 0, 0)
	current := player.Track{ID: id, Title: "song", Duration: 2 * time.Minute}
	for range 20 {
		got, err := s.Related(t.Context(), current)
		if err != nil || got.ID != "00000000002" {
			t.Fatal(got, err)
		}
	}
	p.tracks = p.tracks[:1]
	got, err := s.Related(t.Context(), current)
	if err != nil || got.ID != "00000000001" {
		t.Fatal(got, err)
	}
}

func TestCanonicalYouTubeID(t *testing.T) {
	for _, raw := range []string{id, " " + id, "https://youtu.be/" + id, "", "file://clip", "abc.defghij"} {
		if IsVideoID(raw) != (raw == id) {
			t.Errorf("unexpected canonical ID decision for %q", raw)
		}
	}
}
