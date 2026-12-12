package audio

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"

	"ahonbotto-dx/internal/media"
	"ahonbotto-dx/internal/player"
	"ahonbotto-dx/resources"
)

// validSource accepts exactly one origin before joining a voice channel.
// The embedded audio directory contains only explicitly listed clips.
func validSource(t player.Track) bool {
	if t.Local != "" {
		if t.ID != "" || strings.Contains(t.Local, "/") {
			return false
		}
		info, err := fs.Stat(resources.FS, "audio/"+t.Local)
		return err == nil && info.Mode().IsRegular()
	}
	return media.IsVideoID(t.ID)
}

func (b *Backend) open(ctx context.Context, guild string, track player.Track) (io.ReadCloser, error) {
	if track.Local != "" {
		return resources.FS.Open("audio/" + track.Local)
	}
	if b.source == nil {
		return nil, errors.New("missing remote audio source")
	}
	return b.source.Open(ctx, guild, track)
}
