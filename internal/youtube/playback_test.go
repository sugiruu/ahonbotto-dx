package youtube

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAudioPlayerParameters(t *testing.T) {
	p := fixture(t, audio, nil)
	base := p.client.Transport
	posts := 0
	p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			posts++
			defer r.Body.Close()
			var player struct{ Params string }
			if err := json.NewDecoder(r.Body).Decode(&player); err != nil || player.Params != "2AMB" {
				t.Fatalf("unexpected player params %q, err=%v", player.Params, err)
			}
		}
		return base.RoundTrip(r)
	})
	if _, err := p.Resolve(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	s, err := p.Stream(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if posts != 2 {
		t.Fatalf("player requests=%d", posts)
	}
}

const playbackPath = "/videoplayback?id=media&itag=251&clen=4&lmt=123&sig=a%2Fb+z"
const cdnTarget = "https://rr2.googlevideo.com" + playbackPath

func TestAudioCDNRedirects(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		wantCalls    int
		ok           bool
	}{
		{"same stream", cdnTarget, 2, true},
		{"new signature", "https://rr2.googlevideo.com/videoplayback?sig=z%2Ba%2Fb&clen=4&lmt=123&itag=251&id=media", 2, true},
		{"external", "https://googlevideo.com.example.org" + playbackPath, 1, false},
		{"downgrade", "http://rr2.googlevideo.com" + playbackPath, 1, false},
		{"credentials", "https://user@rr2.googlevideo.com" + playbackPath, 1, false},
		{"port", "https://rr2.googlevideo.com:444" + playbackPath, 1, false},
		{"different path", "https://rr2.googlevideo.com/other" + playbackPath, 1, false},
		{"different media", strings.Replace(cdnTarget, "id=media", "id=other", 1), 1, false},
		{"different format", strings.Replace(cdnTarget, "itag=251", "itag=140", 1), 1, false},
		{"different length", strings.Replace(cdnTarget, "clen=4", "clen=5", 1), 1, false},
		{"different version", strings.Replace(cdnTarget, "lmt=123", "lmt=456", 1), 1, false},
		{"duplicate", cdnTarget + "&id=media", 1, false},
		{"missing", strings.Replace(cdnTarget, "id=media&", "", 1), 1, false},
		{"second hop leaves CDN", cdnTarget, 2, false},
		{"loop", cdnTarget, 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			format := strings.Replace(audio, ".com/a", ".com"+playbackPath, 1)
			p := fixture(t, format, nil)
			base := p.client.Transport
			p.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "www.youtube.com" {
					return base.RoundTrip(r)
				}
				calls++
				if calls > tc.wantCalls {
					t.Fatal("unexpected request")
				}
				if r.Header.Get("Range") != "bytes=0-3" || r.Header.Get("Referer") != "" || r.Header.Get("X-Goog-Api-Key") != "" {
					t.Fatal("incorrect media headers")
				}
				if calls == 1 {
					return redirectTo(tc.target), nil
				}
				if r.URL.String() != tc.target {
					t.Fatal("modified signed URL")
				}
				if tc.ok {
					return partialResponse("data", "bytes 0-3/4"), nil
				}
				if tc.name == "loop" {
					return redirectTo(cdnTarget), nil
				}
				return redirectTo("https://example.org" + playbackPath), nil
			})
			s, err := p.Stream(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			data, err := io.ReadAll(s)
			if calls != tc.wantCalls || (err == nil) != tc.ok || tc.ok && string(data) != "data" || !tc.ok && len(data) > 0 {
				t.Fatalf("calls=%d bytes=%d err=%v", calls, len(data), err)
			}
		})
	}
}
