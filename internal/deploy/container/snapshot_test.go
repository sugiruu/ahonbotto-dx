package container

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
	"time"
)

const id = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
const fixture = "export DISCORD_TOKEN='fake-secret'\n"

// Re-exec the test binary as the only executable on PATH.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) != "docker" {
		os.Exit(m.Run())
	}
	args := os.Args[1:]
	f, err := os.OpenFile(os.Getenv("CALLS"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		panic(err)
	}
	fmt.Fprintln(f, args[0])
	f.Close()
	fmt.Fprintln(os.Stderr, "fake-secret")
	if strings.Contains(os.Getenv("FAIL"), args[0]) {
		os.Exit(1)
	}
	switch args[0] {
	case "inspect":
		if len(args) != 6 || args[1] != "--type" || args[2] != "container" || args[3] != "--format" || strings.Contains(args[4], "secret") || args[5] != "bot_1" {
			os.Exit(2)
		}
		if os.Getenv("BAD") == "malformed" {
			fmt.Println("other-secret")
			return
		}
		labels := map[string]string{"com.docker.compose.service": os.Getenv("SERVICE"), "com.docker.compose.project.working_dir": os.Getenv("PROJECT")}
		data := map[string]any{
			"Id":         id,
			"State":      map[string]any{"Status": os.Getenv("STATUS"), "Running": true},
			"HostConfig": map[string]any{"AutoRemove": os.Getenv("REMOVE") == "true", "RestartPolicy": map[string]string{"Name": os.Getenv("POLICY")}},
			"Config":     map[string]any{"WorkingDir": os.Getenv("WORKDIR"), "Labels": labels, "Env": strings.Split(os.Getenv("CONFIG_ENV"), "\n")},
		}
		tmpl := template.Must(template.New("inspect").Funcs(template.FuncMap{"json": func(v any) string { b, _ := json.Marshal(v); return string(b) }}).Option("missingkey=error").Parse(args[4]))
		if err := tmpl.Execute(os.Stdout, data); err != nil {
			os.Exit(6)
		}
		fmt.Println()
	case "stop", "start":
		if len(args) != 2 || args[1] != id {
			os.Exit(3)
		}
	case "cp":
		if len(args) != 3 || args[1] != id+":/opt/ahonbotto/runtime/db" || args[2] != "-" {
			os.Exit(4)
		}
		if os.Getenv("BAD") == "hang" {
			time.Sleep(10 * time.Second)
		}
		w := tar.NewWriter(os.Stdout)
		w.WriteHeader(&tar.Header{Name: "db/", Typeflag: tar.TypeDir})
		for _, name := range []string{"sqlite.db", "sqlite.db-wal", "sqlite.db-shm", "sqlite.db-journal"} {
			h := &tar.Header{Name: "db/" + name, Mode: 0777, Typeflag: tar.TypeReg, Size: int64(len(name))}
			if name == "sqlite.db" {
				switch os.Getenv("BAD") {
				case "link":
					h.Typeflag = tar.TypeSymlink
					h.Linkname = "../../fake-secret"
					h.Size = 0
				case "fifo":
					h.Typeflag = tar.TypeFifo
					h.Size = 0
				case "escape":
					h.Name = "db/../../fake-secret"
				case "missing":
					continue
				case "duplicate":
					h.Name = "db/sqlite.db-wal"
				}
			}
			if err := w.WriteHeader(h); err != nil {
				panic(err)
			}
			if h.Size > 0 {
				w.Write([]byte(name))
			}
		}
		w.Close()
	default:
		os.Exit(5)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T) (string, string) {
	dir := t.TempDir()
	exe, err := os.Executable()
	must(t, err)
	must(t, os.Symlink(exe, dir+"/docker"))
	must(t, os.WriteFile(dir+"/calls", nil, 0600))
	must(t, os.WriteFile(dir+"/.env", []byte(fixture), 0600))
	t.Setenv("PATH", dir)
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	t.Setenv("CALLS", dir+"/calls")
	t.Setenv("SERVICE", "ahonbotto")
	t.Setenv("PROJECT", dir)
	t.Setenv("STATUS", "running")
	t.Setenv("REMOVE", "false")
	t.Setenv("POLICY", "no")
	t.Setenv("WORKDIR", "/opt/ahonbotto")
	t.Setenv("CONFIG_ENV", "OTHER=ignore\nDISCORD_TOKEN=fake-secret")
	t.Setenv("DISCORD_TOKEN", "other-secret")
	t.Setenv("BAD", "")
	t.Setenv("FAIL", "")
	return dir, dir + "/snapshot"
}

func calls(t *testing.T, want string) {
	t.Helper()
	b, err := os.ReadFile(os.Getenv("CALLS"))
	must(t, err)
	if got := strings.Join(strings.Fields(string(b)), " "); got != want {
		t.Fatalf("calls %q, want %q", got, want)
	}
}

func TestSnapshot(t *testing.T) {
	legacy, dest := setup(t)
	t.Setenv("POLICY", "unless-stopped")
	must(t, os.Symlink(legacy, legacy+"/project alias"))
	t.Setenv("PROJECT", legacy+"/project alias/.")
	restore, err := Snapshot(t.Context(), legacy, "bot_1", dest)
	must(t, err)
	calls(t, "inspect stop cp")
	for _, name := range []string{".env", "runtime/db/sqlite.db", "runtime/db/sqlite.db-wal", "runtime/db/sqlite.db-shm", "runtime/db/sqlite.db-journal"} {
		p := filepath.Join(dest, name)
		info, err := os.Stat(p)
		must(t, err)
		b, err := os.ReadFile(p)
		must(t, err)
		want := filepath.Base(name)
		if name == ".env" {
			want = fixture
		}
		if string(b) != want || info.Mode() != 0600 {
			t.Errorf("incorrect contents or mode for %s", name)
		}
	}
	must(t, restore(context.Background()))
	calls(t, "inspect stop cp start")
}

func TestPreflight(t *testing.T) {
	for _, name := range []string{"", "-f", "a:b", "bot;echo", "a/b", "bot\n"} {
		legacy, dest := setup(t)
		if _, err := Snapshot(t.Context(), legacy, name, dest); err == nil {
			t.Errorf("accepted %q", name)
		}
		calls(t, "")
	}
}
func TestDeploymentMismatch(t *testing.T) {
	for _, tc := range []struct{ name, key, value string }{
		{"stopped", "STATUS", "exited"},
		{"auto remove", "REMOVE", "true"},
		{"policy", "POLICY", "always"},
		{"workdir", "WORKDIR", "/wrong"},
		{"wrong service", "SERVICE", "other"},
		{"missing service", "SERVICE", ""},
		{"wrong project", "PROJECT", t.TempDir()},
		{"missing project", "PROJECT", ""},
		{"relative project", "PROJECT", "."},
		{"missing token", "CONFIG_ENV", "OTHER_DISCORD_TOKEN=fake-secret"},
		{"empty token", "CONFIG_ENV", "DISCORD_TOKEN="},
		{"process override", "CONFIG_ENV", "DISCORD_TOKEN=other-secret"},
		{"duplicate token", "CONFIG_ENV", "DISCORD_TOKEN=fake-secret\nDISCORD_TOKEN=fake-secret"},
		{"malformed", "BAD", "malformed"},
		{"inspect failure", "FAIL", "inspect"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacy, dest := setup(t)
			t.Setenv(tc.key, tc.value)
			restore, err := Snapshot(t.Context(), legacy, "bot_1", dest)
			if restore != nil || err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatal("expected a redacted preflight failure")
			}
			calls(t, "inspect")
			if _, err := os.Lstat(dest); !os.IsNotExist(err) {
				t.Fatal("partial snapshot left behind")
			}
		})
	}
}

func TestInvalidLegacyToken(t *testing.T) {
	for _, content := range []string{"OTHER=fake-secret", "DISCORD_TOKEN=", fixture + fixture} {
		legacy, dest := setup(t)
		t.Setenv("DISCORD_TOKEN", "fake-secret")
		must(t, os.WriteFile(legacy+"/.env", []byte(content), 0600))
		if _, err := Snapshot(t.Context(), legacy, "bot_1", dest); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("expected a redacted file validation failure")
		}
		calls(t, "")
	}
}

func TestUnsafePaths(t *testing.T) {
	for _, kind := range []string{"legacy", "env", "parent", "hidden", "existing"} {
		legacy, dest := setup(t)
		switch kind {
		case "env":
			must(t, os.Rename(legacy+"/.env", legacy+"/data"))
			must(t, os.Symlink("data", legacy+"/.env"))
		case "legacy":
			must(t, os.Symlink(legacy, legacy+"/link"))
			legacy += "/link"
		case "hidden":
			must(t, os.Symlink(legacy, legacy+"/link"))
			dest = legacy + "/link/../out"
		case "parent":
			must(t, os.Symlink(legacy, legacy+"/link"))
			dest = legacy + "/link/out"
		case "existing":
			must(t, os.Mkdir(dest, 0700))
		}
		if _, err := Snapshot(t.Context(), legacy, "bot_1", dest); err == nil {
			t.Errorf("accepted %s", kind)
		}
		calls(t, "")
	}
}

func TestRecovery(t *testing.T) {
	for _, kind := range []string{"stop", "cp", "cp start", "link", "fifo", "escape", "duplicate", "missing"} {
		t.Run(kind, func(t *testing.T) {
			legacy, dest := setup(t)
			t.Setenv("FAIL", kind)
			t.Setenv("BAD", kind)
			restore, err := Snapshot(t.Context(), legacy, "bot_1", dest)
			if err == nil || strings.Contains(err.Error(), "fake-secret") {
				t.Fatalf("unexpected error %v", err)
			}
			if _, err := os.Lstat(dest); !os.IsNotExist(err) {
				t.Fatal("partial snapshot left behind")
			}
			if kind == "stop" {
				calls(t, "inspect stop start")
			} else {
				calls(t, "inspect stop cp start")
			}
			if kind == "cp start" {
				if restore == nil || !strings.Contains(err.Error(), "start") {
					t.Fatal("missing recovery failure")
				}
				t.Setenv("FAIL", "")
				must(t, restore(t.Context()))
			}
		})
	}
}

func TestCancelledCopyRestarts(t *testing.T) {
	legacy, dest := setup(t)
	t.Setenv("BAD", "hang")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := Snapshot(ctx, legacy, "bot_1", dest); done <- err }()
	for {
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected cancellation, got %v", err)
			}
			calls(t, "inspect stop cp start")
			return
		case <-time.After(time.Millisecond):
			data, err := os.ReadFile(legacy + "/calls")
			must(t, err)
			if strings.Contains(string(data), "cp\n") {
				cancel()
			}
		}
	}
}
