package youtube

import (
	"net/http"
	"testing"
)

func redirectTo(target string) *http.Response {
	resp := response(http.StatusFound, "")
	resp.Header.Set("Location", target)
	return resp
}

func TestResolveMetadataRedirects(t *testing.T) {
	for _, tc := range []struct {
		name, path, target string
		hops, wantFollowed int
		ok                 bool
	}{
		{"visitor", "", "https://m.youtube.com/", 1, 1, true},
		{"watch", "/watch", "https://m.youtube.com/watch?v=" + id, 3, 3, true},
		{"loop", "/watch", "/watch", 4, 3, false},
		{"player POST", "/youtubei/v1/player", "https://www.youtube.com/watch", 1, 0, false},
		{"downgrade", "", "http://m.youtube.com/", 1, 0, false},
		{"credentials", "", "https://user@m.youtube.com/", 1, 0, false},
		{"port", "", "https://www.youtube.com:8080/", 1, 0, false},
		{"suffix", "", "https://www.youtube.com.example.org/", 1, 0, false},
		{"unlisted", "", "https://other.youtube.com/", 1, 0, false},
		{"local", "", "https://127.0.0.1/", 1, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := fixture(t, audio, nil)
			base := p.client.Transport
			started := false
			followed := 0
			p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if !started && r.URL.Path == tc.path {
					started = true
					return redirectTo(tc.target), nil
				}
				if r.Response != nil {
					followed++
					if followed > tc.wantFollowed {
						t.Fatal("followed forbidden redirect")
					}
					if followed < tc.hops {
						return redirectTo(tc.target), nil
					}
					if tc.path == "" {
						return response(200, ""), nil
					}
				}
				return base.RoundTrip(r)
			})
			track, err := p.Resolve(t.Context(), id)
			if !started || followed != tc.wantFollowed || (err == nil) != tc.ok || tc.ok && track.Title != "Song" {
				t.Fatalf("started=%v followed=%d track=%v err=%v", started, followed, track, err)
			}
		})
	}
}

func TestSearchRejectsYouTubeRedirect(t *testing.T) {
	p := New("fake-key", 0)
	calls := 0
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		return redirectTo("https://www.youtube.com/"), nil
	})
	if _, err := p.Search(t.Context(), "song"); err == nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestResolveChecksEveryRedirect(t *testing.T) {
	p := New("", 0)
	calls := 0
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return redirectTo("https://m.youtube.com/"), nil
		}
		if calls == 2 && r.URL.Host == "m.youtube.com" {
			return redirectTo("https://example.org/"), nil
		}
		t.Fatal("unexpected destination")
		return nil, nil
	})
	if _, err := p.Resolve(t.Context(), id); err == nil || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestStreamRejectsRedirectToSameHost(t *testing.T) {
	calls := 0
	p := fixture(t, audio, func(*http.Request) (*http.Response, error) {
		calls++
		return redirectTo("/another-stream"), nil
	})
	s, err := p.Stream(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n, err := s.Read(make([]byte, 4)); err == nil || n != 0 || calls != 1 {
		t.Fatalf("calls=%d bytes=%d err=%v", calls, n, err)
	}
}
