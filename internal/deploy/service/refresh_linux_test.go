package service

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func TestActive(t *testing.T) {
	sandbox(t)
	m := Manager{}
	if err := m.Active(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAIL", "is-active")
	if err := m.Active(t.Context()); err == nil {
		t.Fatal("accepted inactive service")
	}
	if got := read(t, os.Getenv("HOME")+"/calls"); got != strings.Repeat("--user is-active --quiet ahonbotto.service\n", 2) {
		t.Fatal(got)
	}
}

func nextBundle() fstest.MapFS {
	bundle := fstest.MapFS{}
	for _, name := range []string{bot, updater, timer} {
		bundle[name] = &fstest.MapFile{Data: []byte("# new " + name)}
	}
	return bundle
}

func TestRefreshVersions(t *testing.T) {
	dir := sandbox(t)
	m := Manager{}
	if err := m.Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := os.Getenv("HOME") + "/calls"
	write(t, calls, "")
	if err := refresh(t.Context(), nextBundle()); err != nil {
		t.Fatal(err)
	}
	for name, file := range nextBundle() {
		if read(t, dir+"/"+name) != string(file.Data) {
			t.Fatal(name)
		}
	}
	if err := m.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name := range nextBundle() {
		if read(t, dir+"/"+name) != read(t, name) {
			t.Fatal(name)
		}
	}
	if got := read(t, calls); got != strings.Repeat("--user daemon-reload\n", 2) {
		t.Fatal(got)
	}
	if err := m.Uninstall(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertGone(t, dir)
}

func TestRefreshRejectsChanges(t *testing.T) {
	for _, kind := range []string{"edit", "replace", "missing checksum"} {
		t.Run(kind, func(t *testing.T) {
			dir := sandbox(t)
			if err := (Manager{}).Install(t.Context()); err != nil {
				t.Fatal(err)
			}
			path := dir + "/" + timer
			switch kind {
			case "edit":
				write(t, path, "custom")
			case "replace":
				write(t, path+".new", read(t, path))
				if err := os.Rename(path+".new", path); err != nil {
					t.Fatal(err)
				}
			case "missing checksum":
				if err := os.Remove(dir + "/.ahonbotto-dx/" + timer + ".sha256"); err != nil {
					t.Fatal(err)
				}
			}
			before := read(t, path)
			calls := os.Getenv("HOME") + "/calls"
			write(t, calls, "")
			if err := refresh(t.Context(), nextBundle()); err == nil {
				t.Fatal("accepted changed installation")
			}
			if read(t, path) != before || read(t, dir+"/"+bot) != read(t, bot) || read(t, dir+"/"+updater) != read(t, updater) || read(t, calls) != "" {
				t.Fatal("modified installation")
			}
		})
	}
}

func TestRefreshFailedReload(t *testing.T) {
	dir := sandbox(t)
	m := Manager{}
	if err := m.Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := os.Getenv("HOME") + "/calls"
	write(t, calls, "")
	t.Setenv("FAIL", "daemon-reload")
	if err := refresh(t.Context(), nextBundle()); err == nil {
		t.Fatal("ignored reload failure")
	}
	if got := read(t, calls); got != strings.Repeat("--user daemon-reload\n", 2) {
		t.Fatal(got)
	}
	for name := range nextBundle() {
		if read(t, dir+"/"+name) != read(t, name) {
			t.Fatal(name)
		}
	}
	t.Setenv("FAIL", "")
	if err := m.Uninstall(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertGone(t, dir)
}

func TestPublishRollsBackPartialRename(t *testing.T) {
	dir := sandbox(t)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	var changes []replacement
	for _, name := range []string{bot, timer} {
		path := dir + "/" + name
		write(t, path, "original")
		write(t, path+".new", "updated")
		if err := os.Link(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		original, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		next, err := os.Stat(path + ".new")
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, replacement{
			path: path, staged: path + ".new", backup: path + ".old",
			original: original, next: next, oldSum: checksum([]byte("original")), newSum: checksum([]byte("updated")),
		})
	}
	// Simulate a concurrent edit after staging but before the second rename.
	write(t, dir+"/"+timer, "custom")
	if err := publish(t.Context(), changes); err == nil {
		t.Fatal("accepted concurrent edit")
	}
	if read(t, dir+"/"+bot) != "original" || read(t, dir+"/"+timer) != "custom" || read(t, os.Getenv("HOME")+"/calls") != "" {
		t.Fatal("failed to restore partial update")
	}
}

func TestUnitSettings(t *testing.T) {
	body := read(t, bot)
	for _, line := range []string{"Environment=AHONBOTTO_MANAGED=1", "TimeoutStartSec=3min"} {
		if !strings.Contains(body, "\n"+line+"\n") {
			t.Errorf("missing %s", line)
		}
	}
	if strings.Contains(read(t, updater), "ExecCondition=") {
		t.Fatal("updater must support interrupted activation recovery")
	}
}
