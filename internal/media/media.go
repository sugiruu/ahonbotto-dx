// Package media validates remote tracks and manages audio leases.
package media

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math/rand/v2"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"ahonbotto-dx/internal/player"
)

// Provider must exclude live broadcasts from Search and reject them in Resolve
// and Stream. Only canonical video IDs are passed to Resolve and Stream.
type Provider interface {
	Search(context.Context, string) ([]player.Track, error)
	Resolve(context.Context, string) (player.Track, error)
	Stream(context.Context, string) (io.ReadCloser, error)
}

var (
	// ErrVideo identifies an invalid or unsupported video.
	ErrVideo = errors.New("invalid or unsupported YouTube video")
	// ErrNoResults indicates that a query yielded no eligible tracks.
	ErrNoResults = errors.New("no playable results")
	video        = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
)

// Service searches for remote tracks and shares cached media within a guild.
type Service struct {
	provider Provider
	cache    Cache
	dir      string
	maxBytes int64
	ttl      time.Duration
	now      func() time.Time

	cacheMu   sync.Mutex
	recovered bool
	quota     cacheQuota
	leases    map[string]int // Negative for the sole writer, positive for readers.
	invalid   map[string]bool
	digests   map[string][sha256.Size]byte // Protected by cacheMu, trusted only for this service.
}

// New requires a dedicated, owner-only cache directory. Nonpositive limits default to 100 MiB
// per stream and one hour of retention after the last reader closes.
// Cache capacity is 4 times the stream limit per guild (up to 512 MiB)
// and 16 times globally (up to 2 GiB). Each download reserves the full
// stream limit until close. If either budget is tight, playback continues
// without caching, subject to the same stream limit.
func New(provider Provider, cache Cache, dir string, maxBytes int64, ttl time.Duration) *Service {
	if maxBytes <= 0 {
		maxBytes = 100 << 20
	}
	if ttl <= 0 {
		ttl = time.Hour
	}
	return &Service{
		provider: provider, cache: cache, dir: dir,
		maxBytes: maxBytes, ttl: ttl, now: time.Now,
		quota:   newCacheQuota(maxBytes),
		leases:  make(map[string]int),
		invalid: make(map[string]bool),
		digests: make(map[string][sha256.Size]byte),
	}
}

// IsVideoID reports whether id is a bare YouTube video ID. URLs are only
// accepted at the command boundary through [VideoID].
func IsVideoID(id string) bool { return video.MatchString(id) }

// Recognize common link forms even when the scheme is missing or malformed.
var linkPrefix = regexp.MustCompile(`(?i)^(?://|www\.|(?:https?|ftp|file|spotify|mailto|data):|` +
	`(?:(?:[a-z0-9-]+\.)+[a-z]{2,}|(?:\d+\.){3}\d+)(?:[/?#:]|$))`)

// PlayInput returns a canonical video ID for a supported link or bare ID,
// or an empty ID and nil error for search text. Empty input, playlists and
// unsupported links return [ErrVideo].
func PlayInput(query string) (string, error) {
	query = strings.TrimSpace(query)
	if id, err := VideoID(query); err == nil {
		return id, nil
	}
	if query == "" || linkPrefix.MatchString(query) || strings.Contains(query, "://") {
		return "", ErrVideo
	}
	return "", nil
}

// VideoID accepts bare IDs and single-video YouTube links.
func VideoID(input string) (string, error) {
	input = strings.TrimSpace(input)
	if IsVideoID(input) {
		return input, nil
	}
	u, err := url.Parse(input)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawPath != "" {
		return "", ErrVideo
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || q.Has("list") || q.Has("listType") || q.Has("playlist") || len(q["v"]) > 1 {
		return "", ErrVideo
	}
	var id string
	switch strings.ToLower(u.Host) {
	case "youtu.be", "www.youtu.be":
		id = strings.TrimPrefix(u.Path, "/")
	case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com":
		if u.Path == "/embed/videoseries" {
			return "", ErrVideo
		}
		if u.Path == "/watch" {
			id = q.Get("v")
		} else {
			for _, prefix := range []string{"/shorts/", "/embed/", "/v/"} {
				if strings.HasPrefix(u.Path, prefix) {
					id = strings.TrimPrefix(u.Path, prefix)
				}
			}
		}
	}
	if !IsVideoID(id) || (u.Path != "/watch" && q.Has("v")) {
		return "", ErrVideo
	}
	return id, nil
}

// Resolve validates a video ID or URL and checks that the provider returned
// the requested remote track.
func (s *Service) Resolve(ctx context.Context, input string) (player.Track, error) {
	id, err := VideoID(input)
	if err != nil {
		return player.Track{}, err
	}
	t, err := s.provider.Resolve(ctx, id)
	if err != nil {
		return player.Track{}, err
	}
	if t.ID != id || t.Local != "" || t.Duration < 0 {
		return player.Track{}, ErrVideo
	}
	return t, nil
}

// Find returns up to six distinct remote tracks in provider order. It does
// not retain results or resolve playback metadata. Use [Service.Resolve]
// for the selected ID.
func (s *Service) Find(ctx context.Context, query string) ([]player.Track, error) {
	return s.find(ctx, query, "")
}

func (s *Service) find(ctx context.Context, query, exclude string) ([]player.Track, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, ErrNoResults
	}
	found, err := s.provider.Search(ctx, query)
	if err != nil {
		return nil, err
	}
	tracks := make([]player.Track, 0, 6)
	seen := map[string]bool{exclude: true}
	for _, t := range found {
		if seen[t.ID] || !IsVideoID(t.ID) || t.Local != "" || t.Duration < 0 {
			continue
		}
		seen[t.ID] = true
		tracks = append(tracks, t)
		if len(tracks) == 6 {
			break
		}
	}
	if len(tracks) == 0 {
		return nil, ErrNoResults
	}
	return tracks, nil
}

// Related prefers a random track below 150% of the current duration.
func (s *Service) Related(ctx context.Context, t player.Track) (player.Track, error) {
	if t.Local != "" || !IsVideoID(t.ID) {
		return player.Track{}, ErrVideo
	}
	tracks, err := s.find(ctx, t.Title, t.ID)
	if err != nil {
		return player.Track{}, err
	}
	if t.Duration <= 0 {
		return s.Resolve(ctx, tracks[0].ID)
	}
	// Search snippets do not normally include duration. Resolve candidates in
	// random order and stop at the first short one, keeping a playable fallback.
	rand.Shuffle(len(tracks), func(i, j int) { tracks[i], tracks[j] = tracks[j], tracks[i] })
	var fallback player.Track
	var lastErr error
	for _, candidate := range tracks {
		if err := ctx.Err(); err != nil {
			return player.Track{}, err
		}
		track, err := s.Resolve(ctx, candidate.ID)
		if err != nil {
			lastErr = err
			continue
		}
		if track.Duration > 0 && track.Duration-t.Duration < t.Duration/2 {
			return track, nil
		}
		if fallback.ID == "" {
			fallback = track
		}
	}
	if fallback.ID != "" {
		return fallback, nil
	}
	return player.Track{}, lastErr
}
