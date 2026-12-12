package migrate

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
)

var errWAL = errors.New("damaged or incomplete SQLite WAL")

// SQLite recovery silently stops at a damaged frame. Check the active
// generation before letting SQLite open and checkpoint the staged database.
func validateWAL(ctx context.Context, path string, size int64) error {
	if size == 0 {
		return nil
	}
	f, err := os.Open(path + "-wal")
	if err != nil {
		return err
	}
	defer f.Close()
	var header [32]byte
	if _, err = io.ReadFull(f, header[:]); err != nil {
		return errWAL
	}
	u32 := binary.BigEndian.Uint32
	magic, page := u32(header[:]), u32(header[8:])
	if magic&^1 != 0x377f0682 || u32(header[4:]) != 3007000 || page < 512 || page > 65536 || page&(page-1) != 0 || (size-32)%int64(24+page) != 0 {
		return errWAL
	}
	db, err := os.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	var h [20]byte
	if _, err = io.ReadFull(db, h[:]); err != nil {
		return errWAL
	}
	dbPage := uint32(binary.BigEndian.Uint16(h[16:]))
	if dbPage == 1 {
		dbPage = 65536
	}
	if page != dbPage || h[18] != 2 || h[19] != 2 {
		return errWAL
	}

	// WAL checksum inputs use the byte order indicated by the magic number.
	// The stored checksums themselves are always big endian.
	word := binary.LittleEndian.Uint32
	if magic&1 != 0 {
		word = u32
	}
	var a, b uint32
	update := func(data []byte) {
		for len(data) > 0 {
			a += word(data) + b
			b += word(data[4:]) + a
			data = data[8:]
		}
	}
	update(header[:24])
	if a != u32(header[24:]) || b != u32(header[28:]) {
		return errWAL
	}
	frame := make([]byte, 24+page)
	committed, stale := true, false
	for left := size - 32; left > 0; left -= int64(len(frame)) {
		if err = ctx.Err(); err != nil {
			return err
		}
		if _, err = io.ReadFull(f, frame); err != nil {
			return errWAL
		}
		if !bytes.Equal(frame[8:16], header[16:24]) {
			// RESTART increments salt-1 and the checkpoint sequence. A
			// shorter new generation may leave several older tails in place.
			age := u32(header[16:]) - u32(frame[8:])
			if age == 0 || age > u32(header[12:]) {
				return errWAL
			}
			stale = true
			continue
		}
		if stale || u32(frame) == 0 {
			return errWAL
		}
		update(frame[:8])
		update(frame[24:])
		if a != u32(frame[16:]) || b != u32(frame[20:]) {
			return errWAL
		}
		committed = u32(frame[4:]) != 0
	}
	if !committed {
		return errWAL
	}
	return nil
}
