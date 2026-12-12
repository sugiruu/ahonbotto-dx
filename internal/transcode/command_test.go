package transcode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"ahonbotto-dx/resources"
)

func TestSandbox(t *testing.T) {
	t.Setenv("BOT_TEST_SECRET", "must not leak")
	cmd := sandbox(t.Context(), "/usr/bin/bash", "-ec", `
		test -z "${BOT_TEST_SECRET+x}"
		test ! -e /etc
		test ! -e /home
		test ! -e /proc
		test ! -e /usr/bin/env
		test -r /usr/lib
		test "$(ulimit -Hv)" = 1048576
		test "$(ulimit -Ht)" = 600
		test "$(ulimit -Hn)" = 64
		test "$(ulimit -Hc)" = 0
		test "$(ulimit -Hf)" = 0
		echo isolated
	`)
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "isolated\n" {
		t.Fatalf("sandbox probe: %v, %s", err, out)
	}
}

// Expose procfs only in these probes to inspect the sandbox from within.
func TestNamespaceAndMounts(t *testing.T) {
	var host syscall.Stat_t
	if err := syscall.Stat("/proc/self/ns/net", &host); err != nil {
		t.Fatal(err)
	}
	probe := func(binary string, args ...string) string {
		t.Helper()
		cmd := sandbox(t.Context(), binary, args...)
		i := slices.Index(cmd.Args, "--remount-ro")
		cmd.Args = slices.Insert(cmd.Args, i, "--proc", "/proc")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	ns := probe("/usr/bin/stat", "-Lc", "%i", "/proc/self/ns/net")
	if strings.TrimSpace(ns) == fmt.Sprint(host.Ino) {
		t.Fatal("shared host network namespace")
	}
	mounts := probe("/usr/bin/bash", "-ec", "while read -r line; do echo \"$line\"; done </proc/self/mountinfo")
	seen := map[string]bool{}
	var libraryMount bool
	for line := range strings.Lines(mounts) {
		f := strings.Fields(line)
		if f[4] == "/proc" || strings.HasPrefix(f[4], "/proc/") {
			continue
		}
		if !slices.Contains(strings.Split(f[5], ","), "ro") {
			t.Errorf("writable mount %s", line)
		}
		seen[f[4]] = true
		if f[4] == "/usr/lib" || strings.HasPrefix(f[4], "/usr/lib/") {
			libraryMount = true
		}
	}
	if !libraryMount {
		t.Error("missing library mounts")
	}
	for _, path := range []string{"/", "/usr/bin/bash"} {
		if !seen[path] {
			t.Errorf("missing mount %s", path)
		}
	}
}

func TestCancelSandboxTree(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := sandbox(ctx, "/usr/bin/bash", "-ec", `
        exec 3<&0
        (trap '' TERM; echo ready; read -r line <&3) &
        wait
    `)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	group, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil || group != cmd.Process.Pid {
		t.Errorf("wrapper lacks private process group: %d %v", group, err)
	}
	r := bufio.NewReader(out)
	if line, err := r.ReadString('\n'); err != nil || line != "ready\n" {
		cancel()
		cmd.Wait()
		t.Fatalf("child startup: %q %v", line, err)
	}
	cancel()
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, r)
		if waitErr := cmd.Wait(); waitErr == nil {
			err = fmt.Errorf("unexpected successful exit")
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("descendant retained stdout or wrapper failed to exit")
	}
}

func TestSandboxedOggSerial(t *testing.T) {
	clip, err := resources.FS.ReadFile("audio/jeff.webm")
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command(t.Context(), 1)
	cmd.Stdin = bytes.NewReader(clip)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if len(out) < 27 || string(out[:4]) != "OggS" {
		t.Fatal("missing Ogg page header")
	}
	if serial := binary.LittleEndian.Uint32(out[14:18]); serial != 1 {
		t.Fatalf("expected deterministic first stream serial 1, got %d", serial)
	}
}
