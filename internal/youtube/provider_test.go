package youtube

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"ahonbotto-dx/internal/media"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestSearch(t *testing.T) {
	p := New("fake-key", 0)
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		if r.URL.Host != "www.googleapis.com" || r.URL.Path != "/youtube/v3/search" || q.Get("q") != "a & b" || q.Get("type") != "video" || q.Get("part") != "snippet" || q.Get("maxResults") != "6" || q.Get("safeSearch") != "none" || q.Get("videoSyndicated") != "true" || q.Has("key") || strings.Contains(r.URL.String(), "fake-key") || r.Header.Get("X-Goog-Api-Key") != "fake-key" {
			t.Fatal("unexpected search request")
		}
		return response(200, `{"items":[
 {"id":{"videoId":"abcdefghijk"},"snippet":{"liveBroadcastContent":"live"}},
 {"id":{"videoId":"abcdefghijk"},"snippet":{"liveBroadcastContent":"upcoming"}},
 {"id":{"videoId":"abcdefghijk"},"snippet":{"liveBroadcastContent":"none","title":"A &amp; B","channelTitle":"C &amp; D"}}
 ]}`), nil
	})
	tracks, err := p.Search(t.Context(), "a & b")
	if err != nil || len(tracks) != 1 || tracks[0].Title != "A & B" || tracks[0].Author != "C & D" || tracks[0].ID != "abcdefghijk" {
		t.Fatal(tracks, err)
	}
}

const id = "abcdefghijk"
const signed = "https://rr1.googlevideo.com/play?n=a%2Fb&sig=abc+xyz"
const audio = `{"mimeType":"audio/mp4","bitrate":256000,"url":"https://rr1.googlevideo.com/a","contentLength":"4"}`

func fixture(t *testing.T, formats string, download roundTrip) *Provider {
	t.Helper()
	body := `{"playabilityStatus":{"status":"OK"},"videoDetails":{"title":"Song","author":"Artist","lengthSeconds":"123"},"streamingData":{"adaptiveFormats":[` + formats + `]}}`
	p := New("", 0)
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-Goog-Api-Key") != "" {
			t.Fatal("leaked key")
		}
		switch {
		case r.URL.Host == "rr1.googlevideo.com" && download != nil:
			return download(r)
		case r.URL.Host == "www.youtube.com" && r.URL.Path == "":
			return response(200, ""), nil
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/player"):
			return response(200, body), nil
		case r.URL.Path == "/watch":
			return response(200, "var ytInitialPlayerResponse = "+body+";"), nil
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})
	return p
}

func partialResponse(body, contentRange string) *http.Response {
	resp := response(http.StatusPartialContent, body)
	resp.Header.Set("Content-Range", contentRange)
	return resp
}

func TestResolveAndStream(t *testing.T) {
	formats := audio + `,{"mimeType":"audio/webm; codecs=\"opus\"","bitrate":128000,"url":"` + signed + `","contentLength":"2097155"}`
	first := strings.Repeat("a", 2<<20)
	calls := 0
	p := fixture(t, formats, func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != signed {
			t.Fatal("changed URL")
		}
		calls++
		switch r.Header.Get("Range") {
		case "bytes=0-2097151":
			return partialResponse(first, "bytes 0-2097151/2097155"), nil
		case "bytes=2097152-2097154":
			return partialResponse("end", "bytes 2097152-2097154/2097155"), nil
		default:
			t.Fatal("wrong range")
			return nil, nil
		}
	})
	track, err := p.Resolve(t.Context(), id)
	if err != nil || track.ID != id || track.Title != "Song" || track.Author != "Artist" || track.Duration != 123*time.Second {
		t.Fatal(track, err)
	}
	s, err := p.Stream(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	data, err := io.ReadAll(s)
	if err != nil || string(data) != first+"end" || calls != 2 {
		t.Fatal(len(data), calls, err)
	}
}

func TestRejectFormats(t *testing.T) {
	for _, raw := range []string{"http://rr1.googlevideo.com/a", "https://xgooglevideo.com", "https://googlevideo.com.invalid", "https://foo@rr1.googlevideo.com", "https://rr1.googlevideo.com:8080"} {
		if trusted(raw) {
			t.Error(raw)
		}
	}
	for _, format := range []string{
		strings.Replace(audio, "{", `{"signatureCipher":"cipher",`, 1),
		strings.Replace(audio, "audio", "video", 1),
		strings.Replace(audio, "audio/mp4", "audio/unknown", 1),
		strings.Replace(audio, "googlevideo.com", "invalid", 1),
		strings.Replace(audio, `"4"`, `"0"`, 1),
	} {
		p := fixture(t, format, nil)
		if _, err := p.Stream(t.Context(), id); !errors.Is(err, media.ErrVideo) {
			t.Fatalf("%s: %v", format, err)
		}
	}
	p := fixture(t, audio, nil)
	p.maxBytes = 3
	if _, err := p.Resolve(t.Context(), id); !errors.Is(err, media.ErrTooLarge) {
		t.Fatal(err)
	}
}

func TestBadRange(t *testing.T) {
	redirect := response(302, "abcd")
	redirect.Header.Set("Location", "https://invalid.example")
	const full = "bytes 0-3/4"
	duplicate := partialResponse("abcd", full)
	duplicate.Header.Add("Content-Range", "bytes 1-4/5")
	for name, resp := range map[string]*http.Response{
		"short":       partialResponse("abc", full),
		"oversized":   response(200, "abcde"),
		"forbidden":   response(403, "abcd"),
		"redirect":    redirect,
		"missing":     response(206, "abcd"),
		"duplicate":   duplicate,
		"wrong start": partialResponse("abcd", "bytes 1-3/4"),
		"wrong end":   partialResponse("abcd", "bytes 0-2/4"),
		"wrong total": partialResponse("abcd", "bytes 0-3/5"),
	} {
		t.Run(name, func(t *testing.T) {
			p := fixture(t, audio, func(*http.Request) (*http.Response, error) { return resp, nil })
			s, err := p.Stream(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			data, err := io.ReadAll(s)
			if err == nil || len(data) != 0 {
				t.Fatal(data, err)
			}
		})
	}
}

func TestOKRequiresFullDownload(t *testing.T) {
	first := strings.Repeat("a", chunkSize)
	large := strings.Replace(audio, `"4"`, `"2097155"`, 1)
	for _, tc := range []struct {
		name, format, body, want string
		wantErr                  bool
	}{
		{"full", audio, "abcd", "abcd", false},
		{"first chunk", large, first, "", true},
		{"last chunk", large, "end", first, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := fixture(t, tc.format, func(r *http.Request) (*http.Response, error) {
				if tc.want == first && r.Header.Get("Range") == "bytes=0-2097151" {
					return partialResponse(first, "bytes 0-2097151/2097155"), nil
				}
				return response(http.StatusOK, tc.body), nil
			})
			s, err := p.Stream(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			data, err := io.ReadAll(s)
			if (err != nil) != tc.wantErr || string(data) != tc.want {
				t.Fatalf("read %d bytes, error %v", len(data), err)
			}
		})
	}
}

func TestCancellationWithBufferedAudio(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := fixture(t, audio, func(*http.Request) (*http.Response, error) {
		return partialResponse("abcd", "bytes 0-3/4"), nil
	})
	s, err := p.Stream(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var b [1]byte
	if n, err := s.Read(b[:]); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	cancel()
	if n, err := s.Read(b[:]); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal(n, err)
	}
}

func TestCancellation(t *testing.T) {
	for _, mode := range []string{"metadata", "read", "close"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := cancel
			block := roundTrip(func(r *http.Request) (*http.Response, error) {
				stop()
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-time.After(time.Second):
					return nil, errors.New("request still running")
				}
			})
			p := fixture(t, audio, block)
			if mode == "metadata" {
				p.client.Transport = block
			}
			s, err := p.Stream(ctx, id)
			if err == nil {
				defer s.Close()
				if mode == "close" {
					stop = func() { s.Close() }
				}
				_, err = io.ReadAll(s)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

func TestLiveMetadata(t *testing.T) {
	p := fixture(t, audio, nil)
	base := p.client.Transport
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			return response(200, `{"playabilityStatus":{"status":"OK"},"videoDetails":{"isLiveContent":true,"lengthSeconds":"123"},"streamingData":{"adaptiveFormats":[`+audio+`]}}`), nil
		}
		return base.RoundTrip(r)
	})
	if _, err := p.Resolve(t.Context(), id); !errors.Is(err, media.ErrVideo) {
		t.Fatal(err)
	}
	if _, err := p.Stream(t.Context(), id); !errors.Is(err, media.ErrVideo) {
		t.Fatal(err)
	}
}
