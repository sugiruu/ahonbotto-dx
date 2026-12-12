package migrate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
)

func TestStopSystemd(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("LOG", dir+"/log")
	check(t, os.WriteFile(dir+"/systemctl", []byte(`#!/bin/sh
echo "$*" >> "$LOG"
if [ "$2" = show ]; then
 echo WorkingDirectory="$WORK"
 echo "ExecStart={ path=/usr/bin/node ; argv[]=/usr/bin/node $SCRIPT ; ignore_errors=no ; }"
 echo LoadState=loaded
 echo ActiveState="$ACTIVE"
 echo UnitFileState="$ENABLED"
fi
[ "$2" != "$FAIL" ]
`), 0700))
	for _, supervisor := range []string{"", "systemd:", "systemd:--all", "systemd:*.service", "systemd:../unit", "unknown"} {
		if _, err := Stop(t.Context(), dir, supervisor); err == nil {
			t.Fatal(supervisor)
		}
	}
	restore, err := Stop(t.Context(), dir, "stopped")
	check(t, err)
	check(t, restore(t.Context()))
	if _, err = os.Stat(dir + "/log"); !os.IsNotExist(err) {
		t.Fatal("unexpected service invocation")
	}
	t.Setenv("ACTIVE", "active")
	t.Setenv("ENABLED", "enabled")
	t.Setenv("FAIL", "")
	for _, invalid := range [][2]string{{dir + "-other", "dist/index.js"}, {dir, "other/dist/index.js"}, {dir, "other.js dist/index.js"}} {
		t.Setenv("WORK", invalid[0])
		t.Setenv("SCRIPT", invalid[1])
		if _, err = Stop(t.Context(), dir, "systemd:legacy"); err == nil || strings.Contains(read(t, dir+"/log"), "--user disable") {
			t.Fatal("unrelated service modified")
		}
	}
	t.Setenv("WORK", dir)
	t.Setenv("SCRIPT", "dist/index.js")
	for _, tc := range []struct{ enabled, active, fail, actions string }{
		{"enabled", "active", "", "disable stop enable start"},
		{"enabled", "active", "stop", "disable stop enable start"},
		{"disabled", "active", "", "stop start"},
		{"enabled", "inactive", "", "disable stop enable"},
		{"disabled", "inactive", "", "stop"},
	} {
		check(t, os.WriteFile(dir+"/log", nil, 0600))
		t.Setenv("ACTIVE", tc.active)
		t.Setenv("ENABLED", tc.enabled)
		t.Setenv("FAIL", tc.fail)
		restore, err := Stop(t.Context(), dir, "systemd:legacy")
		if tc.fail != "" {
			if err == nil {
				t.Fatal("failed stop reported success")
			}
		} else {
			check(t, err)
			check(t, restore(t.Context()))
		}
		want := "--user show --property=LoadState,ActiveState,UnitFileState,WorkingDirectory,ExecStart legacy.service\n"
		for _, a := range strings.Fields(tc.actions) {
			want += "--user " + a + " legacy.service\n"
		}
		if got := read(t, dir+"/log"); got != want {
			t.Fatalf("unexpected service calls %q", got)
		}
	}
}

func TestStopForever(t *testing.T) {
	for _, scenario := range []string{"exact", "none", "multiple", "cancel", "lost"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("FOREVER_ROOT", dir)
			check(t, os.MkdirAll(dir+"/node_modules/.bin", 0700))
			check(t, os.Mkdir(dir+"/dist", 0700))
			check(t, os.Mkdir(dir+"/sock", 0700))
			check(t, os.WriteFile(dir+"/dist/index.js", nil, 0600))
			check(t, os.WriteFile(dir+"/node_modules/.bin/forever", []byte("#!/bin/sh\necho \"$*\" >> restarted\n"), 0700))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stopped := make(chan string, 5)
			workers := map[string]func(net.Conn){}
			fake := func(id, cwd, file string) {
				path := dir + "/sock/worker." + id + ".sock"
				check(t, os.WriteFile(path, nil, 0600))
				workers[path] = func(c net.Conn) {
					defer c.Close()
					rd := bufio.NewReader(c)
					if line, _ := rd.ReadString('\n'); line != "[\"data\",null]\n" {
						return
					}
					fmt.Fprintf(c, "[\"data\",{\"spawnWith\":{\"cwd\":%q},\"sourceDir\":%q,\"file\":%q}]\n", cwd, cwd, file)
					if line, _ := rd.ReadString('\n'); line != "[\"stop\",null]\n" {
						return
					}
					stopped <- id
					if scenario == "cancel" || scenario == "lost" {
						cancel()
					}
					if scenario == "lost" {
						os.Remove(path)
						return
					}
					fmt.Fprintln(c, `["stop","ok",null]`)
				}
			}
			dial := func(ctx context.Context, network, path string) (net.Conn, error) {
				client, server := net.Pipe()
				go workers[path](server)
				return client, nil
			}
			fake("foreign", dir+"-other", "dist/index.js")
			fake("wrong", dir, "other/dist/index.js")
			if scenario != "none" {
				fake("exact", dir, "dist/index.js")
			}
			if scenario == "multiple" {
				fake("duplicate", dir, dir+"/dist/index.js")
			}
			restore, err := stopWorker(ctx, dir, dial)
			switch scenario {
			case "none", "multiple":
				if err == nil || len(stopped) != 0 {
					t.Fatal("unsafe selection")
				}
				return
			case "exact":
				check(t, err)
				check(t, restore(t.Context()))
			default:
				if !errors.Is(err, context.Canceled) || restore != nil {
					t.Fatalf("cancellation: %v", err)
				}
			}
			if len(stopped) != 1 || <-stopped != "exact" || read(t, dir+"/restarted") != "start -m 50 dist/index.js\n" {
				t.Fatal("incorrect stop or restore")
			}
		})
	}
}
