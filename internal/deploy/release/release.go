// Package release fetches attested Linux release bundles from GitHub.
package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var (
	repository = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,37}[A-Za-z0-9])?/[A-Za-z0-9_.-]{1,100}$`)
	stable     = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	commit     = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ValidRepo reports whether repo is a GitHub owner/name suitable for gh.
func ValidRepo(repo string) bool {
	owner, name, _ := strings.Cut(repo, "/")
	return repository.MatchString(repo) && !strings.Contains(owner, "--") && name != "." && name != ".."
}

// Compare validated decimal components without machine integer limits.
func newer(tag, current string) bool {
	a, b := strings.Split(tag[1:], "."), strings.Split(current[1:], ".")
	for i, x := range a {
		y := b[i]
		if len(x) != len(y) {
			return len(x) > len(y)
		}
		if x != y {
			return x > y
		}
	}
	return false
}

// Fetch installs the latest attested stable release into a new directory dest.
// Use "local" for an initial migration, otherwise pass a canonical vX.Y.Z.
// An equal or older release returns ("", nil) and leaves dest untouched.
// The caller must supply a trusted parent directory and wait for success
// before using dest.
func Fetch(ctx context.Context, repo, current, dest string) (version string, err error) {
	if !ValidRepo(repo) || current != "local" && !stable.MatchString(current) {
		return "", errors.New("invalid repository or current version")
	}
	base := "repos/" + repo
	var project struct {
		Name    string `json:"full_name"`
		Private *bool
		Branch  string `json:"default_branch"`
	}
	if err := metadata(ctx, base, &project); err != nil {
		return "", err
	}
	if !strings.EqualFold(project.Name, repo) || project.Private == nil || *project.Private || project.Branch == "" {
		return "", errors.New("expected public repository with default branch")
	}
	var latest struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease *bool
		Assets            []struct {
			Name string
			ID   int64
		}
	}
	if err := metadata(ctx, base+"/releases/latest", &latest); err != nil {
		return "", err
	}
	tag := latest.Tag
	if len(tag) > 128 || !stable.MatchString(tag) || latest.Draft == nil || *latest.Draft || latest.Prerelease == nil || *latest.Prerelease {
		return "", errors.New("expected published stable vX.Y.Z release")
	}
	if current != "local" && !newer(tag, current) {
		return "", nil
	}
	var ref struct {
		Ref    string
		Object struct{ Type, SHA string }
	}
	if err := metadata(ctx, base+"/git/ref/tags/"+tag, &ref); err != nil {
		return "", err
	}
	if ref.Ref != "refs/tags/"+tag || ref.Object.Type != "commit" || !commit.MatchString(ref.Object.SHA) {
		return "", errors.New("expected exact lightweight release tag pointing to a commit")
	}
	name := "ahonbotto-" + tag + "-linux-" + runtime.GOARCH + ".tar.gz"
	var id int64
	for _, asset := range latest.Assets {
		if asset.Name == name {
			if id != 0 || asset.ID <= 0 {
				return "", fmt.Errorf("invalid or ambiguous asset %s", name)
			}
			id = asset.ID
		}
	}
	if id == 0 {
		return "", fmt.Errorf("missing asset %s", name)
	}
	tmp, err := os.MkdirTemp("", "ahon-release-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	file := filepath.Join(tmp, name)
	f, err := os.Create(file)
	if err != nil {
		return "", err
	}
	err = api(ctx, f, 128<<20, fmt.Sprintf("%s/releases/assets/%d", base, id), "-H", "Accept: application/octet-stream")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return "", errors.Join(err, closeErr)
	}
	if err := gh(ctx, nil, "attestation", "verify", file, "--repo", repo,
		"--signer-workflow", repo+"/.github/workflows/release.yml",
		"--source-digest", ref.Object.SHA, "--source-ref", "refs/heads/"+project.Branch,
		"--deny-self-hosted-runners"); err != nil {
		return "", err
	}
	if err := os.Mkdir(dest, 0700); err != nil {
		return "", err
	}
	if err := extract(ctx, file, dest, tag); err != nil {
		return "", errors.Join(fmt.Errorf("extract %s: %w", name, err), os.RemoveAll(dest))
	}
	return tag, nil
}

func metadata(ctx context.Context, endpoint string, out any) error {
	var buf bytes.Buffer
	if err := api(ctx, &buf, 4<<20, endpoint); err != nil {
		return err
	}
	return json.Unmarshal(buf.Bytes(), out)
}

type boundedWriter struct {
	dst  io.Writer
	left int
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	if len(p) > w.left {
		return 0, errors.New("GitHub response too large")
	}
	w.left -= len(p)
	return w.dst.Write(p)
}

func api(ctx context.Context, dst io.Writer, limit int, args ...string) error {
	return gh(ctx, &boundedWriter{dst, limit}, append([]string{"api"}, args...)...)
}

func gh(ctx context.Context, out io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = append(os.Environ(), "GH_HOST=github.com", "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("gh %s %s: %w", args[0], args[1], err)
	}
	return nil
}
