// Package transcode builds isolated FFmpeg processes for untrusted audio.
package transcode

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Command reads WebM or MP4 from stdin and writes stereo Ogg Opus to stdout.
// The caller supplies the linear gain and owns the pipes and process lifetime.
func Command(ctx context.Context, gain int) *exec.Cmd {
	// FFmpeg names the WebM and MP4 demuxer families matroska and mov.
	return sandbox(ctx, ffmpeg,
		"-nostdin", "-v", "error", "-xerror", "-abort_on", "empty_output",
		"-cpucount", "2", "-filter_threads", "1", "-threads", "1",
		"-protocol_whitelist", "pipe", "-format_whitelist", "matroska,mov",
		"-i", "pipe:0", "-map", "0:a:0", "-map_metadata", "-1", "-map_chapters", "-1",
		"-af", fmt.Sprintf("volume=%d", gain), "-ar", "48000", "-ac", "2",
		"-c:a", "libopus", "-b:a", "96k", "-frame_duration", "20",
		// Avoid the random Ogg serial. With no /dev/urandom, older ARM64
		// FFmpeg builds can trap while reading the CPU cycle counter.
		"-fflags", "+bitexact", "-serial_offset", "1",
		"-f", "opus", "-page_duration", "20000", "pipe:1")
}

// sandbox sets hard limits before any helper can fork. Create the network
// namespace separately so loopback stays down and no netlink setup is needed.
func sandbox(ctx context.Context, binary string, args ...string) *exec.Cmd {
	wrapper := []string{
		"--as=1073741824", "--cpu=600", "--nofile=64", "--core=0", "--fsize=0", "--",
		"/usr/bin/unshare", "--user", "--map-current-user", "--net",
		"/usr/bin/bwrap", "--unshare-user", "--unshare-pid", "--unshare-ipc", "--unshare-uts",
		"--disable-userns", "--new-session", "--die-with-parent",
	}
	var mounts []string
	var err error
	if binary == ffmpeg {
		mounts, err = ffmpegLibraries()
	} else {
		mounts, err = libraryMounts(binary)
	}
	if err != nil {
		return &exec.Cmd{Err: err}
	}
	wrapper = append(wrapper, mounts...)
	wrapper = append(wrapper, "--ro-bind", binary, binary, "--remount-ro", "/", "--", binary)
	cmd := exec.CommandContext(ctx, "/usr/bin/prlimit", append(wrapper, args...)...)
	cmd.Env = []string{"LANG=C"}
	cmd.Dir = "/"
	// Kill wrappers together. bwrap's separate session is covered by
	// --die-with-parent and teardown of its private PID namespace.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	return cmd
}
