package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0700); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sandbox(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home+"/config")
	t.Setenv("PATH", home)
	t.Setenv("LINGER", "yes")
	t.Setenv("FAIL", "")
	write(t, home+"/calls", "")
	write(t, home+"/systemctl", `#!/bin/sh
echo "$*" >> "$HOME/calls"
if [ "$2" = "$FAIL" ]; then echo unavailable >&2; exit 1; fi
echo Version=262
`)
	write(t, home+"/loginctl", `#!/bin/sh
[ "$1" = show-user ] || exit 2
echo "$LINGER"
`)
	return home + "/config/systemd/user"
}

func TestCheck(t *testing.T) {
	sandbox(t)
	m := Manager{}
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LINGER", "no")
	if err := m.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "loginctl enable-linger") {
		t.Fatalf("linger: %v", err)
	}
	t.Setenv("FAIL", "show")
	if err := m.Check(t.Context()); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("manager: %v", err)
	}
}

func TestLifecycle(t *testing.T) {
	dir := sandbox(t)
	m := Manager{}
	for _, fn := range []func(context.Context) error{m.Install, m.Start, m.Restart, m.Stop, m.EnableUpdates, m.Uninstall, m.Uninstall} {
		if err := fn(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(t, os.Getenv("HOME")+"/calls"); got != `--user daemon-reload
--user enable ahonbotto.service
--user start ahonbotto.service
--user restart ahonbotto.service
--user stop ahonbotto.service
--user enable --now ahonbotto-update.timer
--user disable --now ahonbotto-update.timer
--user stop ahonbotto-update.service
--user disable --now ahonbotto.service
--user daemon-reload
` {
		t.Fatal(got)
	}
	assertGone(t, dir)
}

func assertGone(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"ahonbotto.service", "ahonbotto-update.service", "ahonbotto-update.timer"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s remains: %v", name, err)
		}
	}
}

func TestConflict(t *testing.T) {
	dir := sandbox(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := dir + "/ahonbotto-update.timer"
	write(t, path, "foreign")
	m := Manager{}
	if err := m.Install(t.Context()); err == nil {
		t.Fatal("accepted conflict")
	}
	if err := m.Uninstall(t.Context()); err != nil {
		t.Fatal(err)
	}
	if read(t, path) != "foreign" || read(t, os.Getenv("HOME")+"/calls") != "" {
		t.Fatal("touched existing installation")
	}
}

func TestRollbackFailure(t *testing.T) {
	dir := sandbox(t)
	t.Setenv("FAIL", "enable")
	if err := (Manager{}).Install(t.Context()); err == nil {
		t.Fatal("ignored failure")
	}
	assertGone(t, dir)
}

func TestPreserveChangedFiles(t *testing.T) {
	dir := sandbox(t)
	m := Manager{}
	if err := m.Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := dir + "/ahonbotto.service"
	body := read(t, path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write(t, path, body)
	write(t, dir+"/ahonbotto-update.timer", "edited")
	if err := m.Uninstall(t.Context()); err == nil {
		t.Fatal("missing warning")
	}
	if read(t, path) != body || read(t, dir+"/ahonbotto-update.timer") != "edited" || strings.Contains(read(t, os.Getenv("HOME")+"/calls"), "disable") {
		t.Fatal("affected modified units")
	}
}

func TestVerifyUnits(t *testing.T) {
	tool, err := exec.LookPath("systemd-analyze")
	if err != nil {
		t.Skip(err)
	}
	dir := sandbox(t)
	if err := (Manager{}).Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	home := os.Getenv("HOME")
	bin := home + "/.local/share/ahonbotto-dx/current/bin"
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ahonbotto", "ahonctl"} {
		write(t, bin+"/"+name, "#!/bin/sh\nexit 1\n")
	}
	write(t, dir+"/basic.target", "[Unit]\nDescription=Test\nDefaultDependencies=no\n")
	if err := os.Chmod(dir+"/basic.target", 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), tool, "--user", "--generators=no", "--man=no", "verify", dir+"/ahonbotto.service", dir+"/ahonbotto-update.service", dir+"/ahonbotto-update.timer")
	cmd.Env = []string{"HOME=" + home, "XDG_RUNTIME_DIR=" + home, "SYSTEMD_UNIT_PATH=" + dir, "SYSTEMD_LOG_LEVEL=warning"}
	out, err := cmd.CombinedOutput()
	if err != nil && strings.Contains(string(out), "SO_PASSCRED on handoff timestamp socket: Operation not permitted") {
		t.Skipf("sandbox prevents offline verification: %s", out)
	}
	if err != nil || len(out) > 0 {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestFailedReloadDoesNotControlUnloadedUnits(t *testing.T) {
	dir := sandbox(t)
	t.Setenv("FAIL", "daemon-reload")
	if err := (Manager{}).Install(t.Context()); err == nil {
		t.Fatal("ignored reload failure")
	}
	assertGone(t, dir)
	if strings.Contains(read(t, os.Getenv("HOME")+"/calls"), "ahonbotto") {
		t.Fatal("acted on names before successful reload")
	}
}
