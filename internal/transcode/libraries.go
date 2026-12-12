package transcode

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const ffmpeg = "/usr/bin/ffmpeg"

func linuxLoader(arch string) string {
	switch arch {
	case "amd64":
		return "/lib64/ld-linux-x86-64.so.2"
	case "arm64":
		return "/lib/ld-linux-aarch64.so.1"
	default:
		return ""
	}
}

var ffmpegLibraries = sync.OnceValues(func() ([]string, error) { return libraryMounts(ffmpeg) })

// libraryMounts asks the system loader to list the dependencies of a fixed
// system executable. No media or bot configuration enters this process.
func libraryMounts(binary string) ([]string, error) {
	loader := linuxLoader(runtime.GOARCH)
	if loader == "" {
		return nil, fmt.Errorf("unsupported architecture %s", runtime.GOARCH)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, loader, "--list", binary)
	cmd.Dir = "/"
	cmd.Env = []string{"LANG=C"}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list shared libraries: %w", err)
	}
	args := []string{"--ro-bind", loader, loader, "--setenv", "LD_LIBRARY_PATH", "/usr/lib"}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != "=>" {
			continue
		}
		if len(fields) != 4 || filepath.Base(fields[0]) != fields[0] || !strings.Contains(fields[0], ".so") {
			return nil, fmt.Errorf("unexpected library entry for %s", binary)
		}
		path, err := filepath.EvalSymlinks(fields[2])
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(path, "/usr/lib/") && !strings.HasPrefix(path, "/usr/lib64/") && !strings.HasPrefix(path, "/lib/") && !strings.HasPrefix(path, "/lib64/") {
			return nil, fmt.Errorf("non-system dependency %s", fields[0])
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("invalid system library %s", fields[0])
		}
		args = append(args, "--ro-bind", path, "/usr/lib/"+fields[0])
	}
	return args, nil
}
