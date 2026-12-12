package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestValidRepo(t *testing.T) {
	for _, s := range []string{"Owner-1/project_name.dx", "x/.github"} {
		if !ValidRepo(s) {
			t.Errorf("rejected %q", s)
		}
	}
	for _, s := range []string{"", "x", "/x", "x/", "-a/b", "a/..", "a/.", "a/b/c", "a/b?x", "a/b#", "a/b\n", "a:b/c", "a/ %"} {
		if ValidRepo(s) {
			t.Errorf("accepted %q", s)
		}
	}
}

const fakeGH = `#!/bin/sh
set -eu
case "$*" in
 "api repos/org/bot") printf '{"full_name":"org/bot","private":%s,"default_branch":"stable"}' "$PRIVATE";;
 "api repos/org/bot/releases/latest") printf '{"tag_name":"%s","draft":false,"prerelease":%s,"assets":[{"name":"ahonbotto-v1.10.0-linux-%s.tar.gz","id":42}]}' "$TAG" "$PRE" "$ARCH";;
 "api repos/org/bot/git/ref/tags/v1.10.0") printf '{"ref":"%s","object":{"type":"%s","sha":"%s"}}' "$REF" "$KIND" "$SHA";;
 "api repos/org/bot/releases/assets/42 -H Accept: application/octet-stream") /bin/cat "$FIXTURE";;
 "attestation verify "*)
 [ "$3" = "${3%/*}/ahonbotto-v1.10.0-linux-$ARCH.tar.gz" ]
 /usr/bin/cmp "$FIXTURE" "$3"
 shift 3
 [ "$*" = "--repo org/bot --signer-workflow org/bot/.github/workflows/release.yml --source-digest 0123456789012345678901234567890123456789 --source-ref refs/heads/stable --deny-self-hosted-runners" ]
 exit "$VERIFY";;
 *) exit 99;;
esac
`

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) string {
	dir := t.TempDir()
	check(t, os.WriteFile(filepath.Join(dir, "gh"), []byte(fakeGH), 0700))
	t.Setenv("PATH", dir)
	t.Setenv("FIXTURE", filepath.Join(dir, "bundle"))
	t.Setenv("ARCH", runtime.GOARCH)
	t.Setenv("TAG", "v1.10.0")
	t.Setenv("REF", "refs/tags/v1.10.0")
	t.Setenv("KIND", "commit")
	t.Setenv("SHA", "0123456789012345678901234567890123456789")
	t.Setenv("VERIFY", "0")
	t.Setenv("PRE", "false")
	t.Setenv("PRIVATE", "false")
	return filepath.Join(dir, "dest")
}

func bundle(t *testing.T, change func(*tar.Header, *string)) []byte {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	w := tar.NewWriter(gz)
	for _, name := range []string{"./", "./bin/", "./bin/ahonbotto", "bin/ahonctl", ".deps/lib/libdave.so", "VERSION", "LICENSE", "licenses/dave.txt"} {
		body := "data"
		h := &tar.Header{Name: name, Mode: 07777, Typeflag: tar.TypeReg}
		if name[len(name)-1] == '/' {
			h.Typeflag = tar.TypeDir
			body = ""
		}
		if name == "VERSION" {
			body = "v1.10.0\n"
		}
		h.Size = int64(len(body))
		if change != nil {
			change(h, &body)
		}

		check(t, w.WriteHeader(h))
		if h.Size > 0 {
			_, err := w.Write([]byte(body))
			check(t, err)
		}
	}
	check(t, w.Close())
	check(t, gz.Close())
	return b.Bytes()
}

func TestFetch(t *testing.T) {
	for _, current := range []string{"local", "v1.9.99", "v1.10.0", "v2.0.0"} {
		t.Run(current, func(t *testing.T) {
			dest := setup(t)
			if current == "local" {
				t.Setenv("PRIVATE", "true")
			}
			want := ""
			if current == "local" || current == "v1.9.99" {
				want = "v1.10.0"
				check(t, os.WriteFile(os.Getenv("FIXTURE"), bundle(t, nil), 0600))
			}
			got, err := Fetch(t.Context(), "org/bot", current, dest)
			check(t, err)
			if got != want {
				t.Fatalf("got %q want %q", got, want)
			}
			if want == "" {
				absent(t, dest)
				return
			}
			for _, name := range []string{"bin/ahonbotto", "bin/ahonctl", ".deps/lib/libdave.so", "VERSION", "LICENSE", "licenses/dave.txt"} {
				info, err := os.Stat(filepath.Join(dest, name))
				check(t, err)
				if info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0022) != 0 || (name[:3] == "bin") != (info.Mode()&0100 != 0) {
					t.Errorf("%s mode %v", name, info.Mode())
				}
			}
		})
	}
}

func absent(t *testing.T, dest string) {
	t.Helper()
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatalf("expected absent destination, got %v", err)
	}
}

func TestReject(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"VERIFY", "1"},
		{"PRE", "true"}, {"TAG", "v1.10.0-rc1"}, {"TAG", "v01.10.0"},
		{"KIND", "tag"}, {"REF", "refs/tags/v1.10.01"}, {"SHA", "abcd"},
		{"ARCH", "other"}, {"current", "1.0.0"},
	} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			dest := setup(t)
			check(t, os.WriteFile(os.Getenv("FIXTURE"), bundle(t, nil), 0600))
			t.Setenv(tc.key, tc.value)
			current := "local"
			if tc.key == "current" {
				current = tc.value
			}
			if v, err := Fetch(t.Context(), "org/bot", current, dest); err == nil || v != "" {
				t.Fatalf("got %q %v", v, err)
			}
			absent(t, dest)
		})
	}
}

func TestUnsafeArchive(t *testing.T) {
	for _, bad := range []string{"../escape", "licenses/../../escape", "/absolute", "bin/ahonctl", "extra", "symlink", "missing", "version", "checksum", "trailing"} {
		t.Run(bad, func(t *testing.T) {
			dest := setup(t)
			data := bundle(t, func(h *tar.Header, body *string) {
				if bad == "version" && h.Name == "VERSION" {
					*body = "v1.11.0\n"
				}
				if bad == "missing" && h.Name == "LICENSE" {
					h.Name = "licenses/other"
				}
				if h.Name != "licenses/dave.txt" {
					return
				}
				switch bad {
				case "symlink":
					h.Typeflag = tar.TypeSymlink
					h.Size = 0
					h.Linkname = "../escape"
				case "missing", "checksum", "version", "trailing":
				default:
					h.Name = bad
				}
			})
			switch bad {
			case "checksum":
				data[len(data)-1] ^= 1
			case "trailing":
				data = append(data, data...)
			}
			check(t, os.WriteFile(os.Getenv("FIXTURE"), data, 0600))
			if v, err := Fetch(t.Context(), "org/bot", "local", dest); err == nil || v != "" {
				t.Fatalf("got %q %v", v, err)
			}
			absent(t, dest)
			absent(t, filepath.Join(filepath.Dir(dest), "escape"))
		})
	}
}

func TestExistingDestination(t *testing.T) {
	dest := setup(t)
	check(t, os.WriteFile(os.Getenv("FIXTURE"), bundle(t, nil), 0600))
	check(t, os.Mkdir(dest, 0700))
	sentinel := filepath.Join(dest, "VERSION")
	check(t, os.WriteFile(sentinel, []byte("keep"), 0600))
	if _, err := Fetch(t.Context(), "org/bot", "local", dest); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	got, err := os.ReadFile(sentinel)
	check(t, err)
	if string(got) != "keep" {
		t.Fatal("overwrote existing file")
	}
}

func TestCancellation(t *testing.T) {
	dest := setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Fetch(ctx, "org/bot", "local", dest); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	absent(t, dest)
}

func TestLimits(t *testing.T) {
	var b bytes.Buffer
	w := boundedWriter{&b, 3}
	if _, err := w.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("d")); err == nil || b.String() != "abc" {
		t.Fatal("response exceeded limit")
	}
	if validSize(256<<20+1, 0) || validSize(1, 512<<20) || !validSize(1, 0) {
		t.Fatal("incorrect logical file size bounds")
	}
}
