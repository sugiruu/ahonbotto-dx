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

func TestPlayInput(t *testing.T) {
	for _, query := range []string{" " + id + " ", "https://youtu.be/" + id + "?t=10", "https://music.youtube.com/watch?v=" + id} {
		if got, err := PlayInput(query); got != id || err != nil {
			t.Errorf("%q got %q %v", query, got, err)
		}
	}
	for _, query := range []string{"song", "  AC/DC live ", "Artist: title", "100% música", "will.i.am songs", "playlist de rock"} {
		if got, err := PlayInput(query); got != "" || err != nil {
			t.Errorf("%q got %q %v", query, got, err)
		}
	}
	for _, query := range []string{
		"  ", "https://youtu.be/bad", "https://youtube.com/playlist?list=PL",
		"https://youtube.com/watch?v=" + id + "&list=PL", "https://youtu.be/" + id + "?listType=playlist",
		"https://youtube.com/embed/videoseries", "https://youtube.com/embed/" + id + "?playlist=abcdefghijk",
		"https://example.com/music", "ftp://youtu.be/" + id, "file:///tmp/song",
		"//youtube.com/watch?v=" + id, "youtu.be/" + id, "WWW.YOUTUBE.COM/playlist?list=PL",
		"open.spotify.com/track/song", "spotify:track:song", "http:/bad", "https://%",
	} {
		if got, err := PlayInput(query); got != "" || !errors.Is(err, ErrVideo) {
			t.Errorf("%q got %q %v", query, got, err)
		}
	}
}

func TestFindFiltersAndLimitsResults(t *testing.T) {
	ctx := t.Context()
	first := player.Track{ID: id, Title: "title", Author: "channel"}
	p := &upstream{tracks: []player.Track{
		{ID: "bad"}, {ID: "12345678901", Local: "clip"}, {ID: id, Duration: -1}, first, first,
	}}
	for n := 1; n <= 7; n++ {
		p.tracks = append(p.tracks, player.Track{ID: fmt.Sprintf("%011d", n)})
	}
	s := New(p, nil, "", 0, 0)
	tracks, err := s.Find(ctx, "query")
	if err != nil || len(tracks) != 6 || tracks[0] != first || tracks[5].ID != "00000000005" {
		t.Fatalf("find %v %v", tracks, err)
	}
	tracks[0] = player.Track{}
	again, err := s.Find(ctx, "query")
	if err != nil || len(again) != 6 || again[0] != first {
		t.Fatalf("second find %v %v", again, err)
	}
}

func TestRelatedExcludesCurrentTrack(t *testing.T) {
	ctx := t.Context()
	first := player.Track{ID: id, Title: "title"}
	p := &upstream{tracks: []player.Track{first, {ID: "00000000001"}}}
	s := New(p, nil, "", 0, 0)
	got, err := s.Related(ctx, first)
	if err != nil || got.ID != "00000000001" {
		t.Fatalf("related %v %v", got, err)
	}
}

func TestResolveRejectsLocalTrack(t *testing.T) {
	s := New(&upstream{tracks: []player.Track{{ID: id, Local: "clip"}}}, nil, "", 0, 0)
	if _, err := s.Resolve(t.Context(), id); !errors.Is(err, ErrVideo) {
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

type searchOnly struct {
	Provider
	search func(context.Context, string) ([]player.Track, error)
}

func (p searchOnly) Search(ctx context.Context, query string) ([]player.Track, error) {
	return p.search(ctx, query)
}

func TestFindOverlappingQueries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		p := searchOnly{search: func(_ context.Context, query string) ([]player.Track, error) {
			if query == "first" {
				<-release
			}
			return []player.Track{{ID: id, Title: query}}, nil
		}}
		s := New(p, nil, "", 0, 0)
		find := func(query string) {
			tracks, err := s.Find(t.Context(), query)
			if err != nil || len(tracks) != 1 || tracks[0].Title != query {
				t.Errorf("%q got %v %v", query, tracks, err)
			}
		}
		go find("first")
		synctest.Wait()
		find("second")
		close(release)
		synctest.Wait()
	})
}

func TestFindQueryAndErrors(t *testing.T) {
	failure := errors.New("search failed")
	p := searchOnly{search: func(ctx context.Context, query string) ([]player.Track, error) {
		switch query {
		case "invalid":
			return []player.Track{{ID: "bad"}}, nil
		case "error":
			return nil, failure
		case "song":
			return []player.Track{{ID: id}}, nil
		default:
			t.Fatalf("unexpected query %q", query)
			return nil, nil
		}
	}}
	s := New(p, nil, "", 0, 0)
	for query, want := range map[string]error{" ": ErrNoResults, "invalid": ErrNoResults, "error": failure} {
		if tracks, err := s.Find(t.Context(), query); len(tracks) != 0 || !errors.Is(err, want) {
			t.Errorf("%q got %v %v", query, tracks, err)
		}
	}
	if tracks, err := s.Find(t.Context(), " song "); err != nil || len(tracks) != 1 || tracks[0].ID != id {
		t.Fatal(tracks, err)
	}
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
