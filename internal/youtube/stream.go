package youtube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	yt "github.com/kkdai/youtube/v2"
)

const chunkSize = 2 << 20

type stream struct {
	ctx     context.Context
	cancel  context.CancelFunc
	client  *http.Client
	format  yt.Format
	offset  int64
	pending []byte
}

// Stream opens a range reader for a canonical video ID. The caller must close
// the reader to cancel outstanding requests. Each partial response must match
// the requested byte range and the total size from the video metadata.
func (p *Provider) Stream(ctx context.Context, id string) (io.ReadCloser, error) {
	_, f, err := p.video(ctx, id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	client := *p.client
	client.CheckRedirect = checkAudioRedirect
	return &stream{ctx: ctx, cancel: cancel, client: &client, format: f}, nil
}

// checkAudioRedirect allows CDN routing only for the original media and
// encoding. Compare decoded fields without rewriting either signed URL.
func checkAudioRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 3 || req.Method != http.MethodGet || !trusted(req.URL.String()) {
		return http.ErrUseLastResponse
	}
	original := via[0].URL
	if original.EscapedPath() != "/videoplayback" || req.URL.EscapedPath() != "/videoplayback" {
		return http.ErrUseLastResponse
	}
	from, err := url.ParseQuery(original.RawQuery)
	if err != nil {
		return http.ErrUseLastResponse
	}
	to, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil {
		return http.ErrUseLastResponse
	}
	for _, key := range []string{"id", "itag", "clen", "lmt"} {
		if len(from[key]) != 1 || len(to[key]) != 1 || from.Get(key) == "" || from.Get(key) != to.Get(key) {
			return http.ErrUseLastResponse
		}
	}
	// net/http otherwise sends the previous signed URL as the referrer.
	req.Header.Del("Referer")
	return nil
}

func (s *stream) Close() error { s.cancel(); return nil }

func (s *stream) Read(b []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	if len(b) == 0 {
		return 0, nil
	}
	if len(s.pending) == 0 {
		if s.offset == s.format.ContentLength {
			return 0, io.EOF
		}
		data, err := s.chunk()
		if err != nil {
			return 0, err
		}
		s.pending = data
	}
	n := copy(b, s.pending)
	s.pending = s.pending[n:]
	s.offset += int64(n)
	return n, nil
}

// Read and verify one range before exposing it to the cache. Keep the signed
// query intact and bypass the SDK stream path, which runs player JavaScript.
func (s *stream) chunk() ([]byte, error) {
	total := s.format.ContentLength
	size := min(int64(chunkSize), total-s.offset)
	end := s.offset + size - 1
	req, err := http.NewRequestWithContext(s.ctx, http.MethodGet, s.format.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", s.offset, end))
	req.Header.Set("User-Agent", yt.AndroidClient.UserAgent)
	req.Header.Set("Origin", "https://youtube.com")
	resp, err := s.client.Do(req)
	if err != nil {
		if s.ctx.Err() != nil {
			return nil, s.ctx.Err()
		}
		return nil, errors.New("YouTube audio request failed")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		if s.offset != 0 || size != total {
			return nil, errors.New("YouTube ignored audio range request")
		}
	case http.StatusPartialContent:
		// Require an explicit range even when the request covers the whole file.
	default:
		return nil, fmt.Errorf("YouTube audio returned HTTP %d", resp.StatusCode)
	}
	ranges := resp.Header.Values("Content-Range")
	if resp.StatusCode == http.StatusPartialContent || len(ranges) != 0 {
		want := fmt.Sprintf("bytes %d-%d/%d", s.offset, end, total)
		if len(ranges) != 1 || ranges[0] != want {
			return nil, errors.New("unexpected YouTube audio range")
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) < size {
		return nil, io.ErrUnexpectedEOF
	}
	if int64(len(data)) > size {
		return nil, errors.New("oversized YouTube audio range")
	}
	return data, nil
}
