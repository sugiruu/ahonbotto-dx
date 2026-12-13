// Package youtube provides search and direct audio streams for media.
// Search responses are limited to 1 MiB and each video metadata response to
// 8 MiB. These limits are independent of the audio stream limit.
package youtube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	yt "github.com/kkdai/youtube/v2"
)

const (
	searchLimit   = 1 << 20
	metadataLimit = 8 << 20
)

var _ media.Provider = (*Provider)(nil)

// Provider searches YouTube and resolves direct audio formats for playback.
type Provider struct {
	token    string
	maxBytes int64
	client   *http.Client
}

// New creates a provider with a per-stream byte limit. A nonpositive maxBytes
// defaults to 100 MiB. Only search requires a YouTube Data API token.
func New(token string, maxBytes int64) *Provider {
	if maxBytes <= 0 {
		maxBytes = 100 << 20
	}
	return &Provider{token: token, maxBytes: maxBytes, client: &http.Client{
		Timeout:   30 * time.Second,
		Transport: http.DefaultTransport,
		// Search must never forward its API key to a redirect target.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Search returns up to six video results, excluding live and upcoming broadcasts.
// Use [Provider.Resolve] to check playback availability and obtain the duration.
func (p *Provider) Search(ctx context.Context, query string) ([]player.Track, error) {
	if p.token == "" {
		return nil, errors.New("YouTube search key is missing")
	}
	params := url.Values{
		"q": {query}, "part": {"snippet"}, "type": {"video"},
		"maxResults": {"6"}, "safeSearch": {"none"}, "videoSyndicated": {"true"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.googleapis.com/youtube/v3/search?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Goog-Api-Key", p.token)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("YouTube search returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		Items []struct {
			ID      struct{ VideoID string }
			Snippet struct{ Title, ChannelTitle, LiveBroadcastContent string }
		}
	}
	data, err := readMetadata(resp, searchLimit)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	var tracks []player.Track
	for _, item := range result.Items {
		id := item.ID.VideoID
		if media.IsVideoID(id) && item.Snippet.LiveBroadcastContent == "none" {
			tracks = append(tracks, player.Track{
				ID:     id,
				Title:  html.UnescapeString(item.Snippet.Title),
				Author: html.UnescapeString(item.Snippet.ChannelTitle),
			})
		}
	}
	return tracks, nil
}

// readMetadata checks the full body even when the length is unknown or
// understated. One extra byte distinguishes an exact fit from truncation.
func readMetadata(resp *http.Response, limit int64) ([]byte, error) {
	if resp.ContentLength > limit {
		return nil, media.ErrVideo
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, media.ErrVideo
	}
	return data, nil
}

// The pinned client creates its visitor ID request with a background context.
// Apply the same cancellation and deadline to every metadata request.
type metadataTransport struct {
	ctx  context.Context
	base http.RoundTripper
}

// checkMetadataRedirect limits HTML lookups to three hops between YouTube's
// desktop and mobile sites. Search and audio have separate redirect policies.
func checkMetadataRedirect(req *http.Request, via []*http.Request) error {
	u := req.URL
	if len(via) > 3 || u.Scheme != "https" || u.User != nil {
		return http.ErrUseLastResponse
	}
	switch strings.ToLower(u.Host) {
	case "www.youtube.com", "m.youtube.com":
		return nil
	default:
		return http.ErrUseLastResponse
	}
}

func (m metadataTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := m.ctx.Err(); err != nil {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, err
	}
	resp, err := m.base.RoundTrip(r.WithContext(m.ctx))
	if err != nil {
		return nil, err
	}
	// Let net/http validate redirects before reading HTML. A player POST
	// must never be replayed or converted into a GET.
	if r.Method == http.MethodGet && resp.Header.Get("Location") != "" {
		switch resp.StatusCode {
		case 301, 302, 303, 307, 308:
			return resp, nil
		}
	}
	defer resp.Body.Close()
	// The SDK accepts partial responses for downloads. Metadata needs a
	// complete response, and error bodies need never reach the SDK.
	if resp.StatusCode != http.StatusOK {
		return nil, yt.ErrUnexpectedStatusCode(resp.StatusCode)
	}
	data, err := readMetadata(resp, metadataLimit)
	if err != nil {
		return nil, err
	}

	// v2.10.8 drops the live flags when converting the player JSON to Video.
	// Only player POSTs contain JSON. Visitor and watch GETs return HTML.
	if r.Method == http.MethodPost {
		var flags struct {
			VideoDetails struct{ IsLive, IsLiveContent, IsUpcoming bool }
		}
		if json.Unmarshal(data, &flags) != nil || flags.VideoDetails.IsLive || flags.VideoDetails.IsLiveContent || flags.VideoDetails.IsUpcoming {
			return nil, media.ErrVideo
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp, nil
}

// video requests fresh metadata for each lookup so signed stream URLs do not
// expire in the queue. It prefers direct Opus audio within the size limit.
func (p *Provider) video(ctx context.Context, id string) (*yt.Video, yt.Format, error) {
	if !media.IsVideoID(id) {
		return nil, yt.Format{}, media.ErrVideo
	}
	ctx, cancel := context.WithTimeout(ctx, p.client.Timeout)
	defer cancel()
	httpClient := *p.client
	httpClient.CheckRedirect = checkMetadataRedirect
	httpClient.Transport = metadataTransport{ctx, p.client.Transport}
	// The SDK's Android default can return valid metadata but HTTP 403
	// on the first audio range. Use its documented media playback params.
	client := yt.Client{HTTPClient: &httpClient, PlayerParams: "2AMB"}
	v, err := client.GetVideoContext(ctx, id)
	if err != nil {
		if errors.Is(err, media.ErrVideo) {
			return nil, yt.Format{}, media.ErrVideo
		}
		if ctx.Err() != nil {
			return nil, yt.Format{}, ctx.Err()
		}
		return nil, yt.Format{}, err
	}
	if v.Duration <= 0 || v.HLSManifestURL != "" {
		return nil, yt.Format{}, media.ErrVideo
	}
	best := yt.Format{}
	bestRank := 0
	reason := media.ErrVideo
	for _, f := range v.Formats {
		kind, params, err := mime.ParseMediaType(f.MimeType)
		if err != nil || (kind != "audio/webm" && kind != "audio/mp4") || f.Cipher != "" || f.ContentLength <= 0 || !trusted(f.URL) {
			continue
		}
		if f.ContentLength > p.maxBytes {
			reason = media.ErrTooLarge
			continue
		}
		rank := 1
		if strings.EqualFold(params["codecs"], "opus") {
			rank = 2
		}
		if rank > bestRank || rank == bestRank && f.Bitrate > best.Bitrate {
			best, bestRank = f, rank
		}
	}
	if bestRank == 0 {
		return nil, yt.Format{}, reason
	}
	return v, best, nil
}

func trusted(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return false
	}
	host := strings.ToLower(u.Host)
	return host == "googlevideo.com" || strings.HasSuffix(host, ".googlevideo.com")
}

// Resolve checks that id has a usable audio format and returns its track metadata.
func (p *Provider) Resolve(ctx context.Context, id string) (player.Track, error) {
	v, _, err := p.video(ctx, id)
	if err != nil {
		return player.Track{}, err
	}
	return player.Track{ID: id, Title: v.Title, Author: v.Author, Duration: v.Duration}, nil
}
