package smoke

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestCheck(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if err := Check(); err != nil {
		t.Fatal(err)
	}
	assertEmpty(t, tmp)
}

func TestIgnoresUntrustedPath(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("PATH", t.TempDir())
	if err := Check(); err != nil {
		t.Fatal(err)
	}
	assertEmpty(t, tmp)
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}

func TestCorruptClip(t *testing.T) {
	err := transcode(t.Context(), []byte("invalid WebM"))
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		t.Fatalf("expected FFmpeg to reject corrupt input, got %v", err)
	}
}

func TestNoInheritedFFReport(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FFREPORT", "file="+dir+"/report.log")
	if err := CheckMedia(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertEmpty(t, dir)
}

func TestCanceledMediaPreflight(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := CheckMedia(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("preflight returned %v", err)
	}
}
