package release

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

const (
	maxEntries  = 1024
	maxExpanded = 512 << 20
	maxFile     = 256 << 20
)

// Sparse tar entries can write more bytes than the gzip stream contains.
func validSize(size, total int64) bool {
	return size >= 0 && size <= maxFile && size <= maxExpanded-total
}

func extract(ctx context.Context, file, dest, tag string) error {
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	src := bufio.NewReader(f)
	gz, err := gzip.NewReader(src)
	if err != nil {
		return err
	}
	defer gz.Close()
	gz.Multistream(false)
	// Include headers and padding in the expansion budget.
	stream := &io.LimitedReader{R: gz, N: maxExpanded + 1}
	tr := tar.NewReader(stream)
	seen := make(map[string]bool)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if !validSize(h.Size, total) {
			return errors.New("archive exceeds file size limits")
		}
		total += h.Size
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
			if h.Name == "./" {
				name = "."
			}
		}
		if len(seen) >= maxEntries || len(name) > 512 || !fs.ValidPath(name) || strings.Contains(name, "\\") || seen[name] {
			return fmt.Errorf("invalid or duplicate entry %.512q", name)
		}
		seen[name] = true
		if err := writeEntry(root, tr, h, name); err != nil {
			return err
		}
	}
	// Consume through the gzip checksum, allowing only tar zero padding.
	var padding [4096]byte
	for {
		n, err := stream.Read(padding[:])
		for _, b := range padding[:n] {
			if b != 0 {
				return errors.New("unexpected data after tar archive")
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if _, err := src.ReadByte(); err != io.EOF || stream.N == 0 {
		return errors.New("oversized or trailing archive data")
	}
	for _, name := range []string{"bin/ahonbotto", "bin/ahonctl", ".deps/lib/libdave.so", "LICENSE", "VERSION"} {
		if !seen[name] {
			return fmt.Errorf("missing %s", name)
		}
	}
	data, err := root.ReadFile("VERSION")
	if err != nil {
		return err
	}
	if strings.TrimSuffix(string(data), "\n") != tag {
		return errors.New("VERSION does not match release tag")
	}
	return ctx.Err()
}

func writeEntry(root *os.Root, tr *tar.Reader, h *tar.Header, name string) error {
	license := strings.HasPrefix(name, "licenses/")
	if h.Typeflag == tar.TypeDir {
		switch name {
		case ".", "bin", ".deps", ".deps/lib", "licenses":
		default:
			if !license {
				return fmt.Errorf("unexpected directory %q", name)
			}
		}
		if h.Size != 0 {
			return errors.New("nonempty directory header")
		}
		return root.MkdirAll(name, 0755)
	}
	if h.Typeflag != tar.TypeReg || h.Size == 0 {
		return fmt.Errorf("invalid file %q", name)
	}
	mode := fs.FileMode(0644)
	switch name {
	case "bin/ahonbotto", "bin/ahonctl":
		mode = 0755
	case ".deps/lib/libdave.so", "LICENSE":
	case "VERSION":
		if h.Size > 129 {
			return errors.New("oversized VERSION")
		}
	default:
		if !license {
			return fmt.Errorf("unexpected file %q", name)
		}
	}
	if err := root.MkdirAll(path.Dir(name), 0755); err != nil {
		return err
	}
	dst, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.CopyN(dst, tr, h.Size)
	return errors.Join(err, dst.Close())
}
