package youtube

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"ahonbotto-dx/internal/media"
)

type trackedBody struct {
	*strings.Reader
	closed bool
}

func (b *trackedBody) Close() error {
	b.closed = true
	return nil
}

func TestMetadataBounds(t *testing.T) {
	const limit = 8 << 20
	for _, tc := range []struct {
		name, path string
		status     int
	}{
		{"visitor", "", 200},
		{"watch", "/watch", 200},
		{"player", "/youtubei/v1/player", 200},
		{"partial visitor", "", 206},
		{"visitor error", "", 503},
		{"watch error", "/watch", 503},
		{"player error", "/youtubei/v1/player", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := fixture(t, audio, nil)
			base := p.client.Transport
			var body *trackedBody
			p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				resp, err := base.RoundTrip(r)
				if err != nil || r.URL.Path != tc.path {
					return resp, err
				}
				prefix, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				body = &trackedBody{Reader: strings.NewReader(string(prefix) + strings.Repeat(" ", limit+2-len(prefix)))}
				resp.Body = body
				resp.ContentLength = -1
				resp.StatusCode = tc.status
				return resp, nil
			})
			_, err := p.Resolve(t.Context(), id)
			if body == nil || !body.closed {
				t.Fatal("expected response body to be closed")
			}
			if tc.status == 200 {
				if !errors.Is(err, media.ErrVideo) || body.Len() < 1 {
					t.Fatalf("oversized metadata: err=%v unread=%d", err, body.Len())
				}
			} else if err == nil || body.Len() != limit+2 {
				t.Fatalf("HTTP error: err=%v unread=%d", err, body.Len())
			}
		})
	}
}

func TestSearchBodyBounds(t *testing.T) {
	const limit = 1 << 20
	const valid = `{"items":[{"id":{"videoId":"abcdefghijk"},"snippet":{"liveBroadcastContent":"none"}}]}`
	for _, tc := range []struct {
		name, suffix string
		ok           bool
	}{
		{"exact limit", strings.Repeat(" ", limit-len(valid)), true},
		{"oversized", strings.Repeat(" ", limit+2-len(valid)), false},
		{"second value", "{}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := New("fake", 1)
			body := &trackedBody{Reader: strings.NewReader(valid + tc.suffix)}
			p.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: body, ContentLength: -1}, nil
			})
			tracks, err := p.Search(t.Context(), "song")
			if !body.closed || body.Size()-int64(body.Len()) > limit+1 {
				t.Fatal("search did not bound and close the response")
			}
			if tc.ok {
				if err != nil || len(tracks) != 1 || tracks[0].ID != id {
					t.Fatal(tracks, err)
				}
			} else if err == nil || len(tracks) != 0 {
				t.Fatal("accepted invalid search response", tracks, err)
			}
		})
	}
}

func TestMetadataDeclaredSize(t *testing.T) {
	const limit = 8 << 20
	for _, size := range []int{limit, limit + 1} {
		body := &trackedBody{Reader: strings.NewReader(strings.Repeat(" ", size))}
		transport := metadataTransport{ctx: t.Context(), base: roundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: body, ContentLength: int64(size)}, nil
		})}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://www.youtube.com", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := transport.RoundTrip(req)
		if size > limit {
			if !errors.Is(err, media.ErrVideo) || body.Len() != size {
				t.Fatalf("oversized declared length: err=%v unread=%d", err, body.Len())
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			n, err := io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if err != nil || n != limit {
				t.Fatal(n, err)
			}
		}
		if !body.closed {
			t.Fatal("body not closed")
		}
	}
}
