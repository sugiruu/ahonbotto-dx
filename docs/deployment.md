# Deployment

## Requirements

Linux AMD64 or ARM64, systemd, glibc, C++ runtime, unprivileged user namespaces and `/usr/bin/{ffmpeg,bwrap,prlimit,unshare}`. FFmpeg needs libopus.

Source builds also need Go 1.27, CGO, a C compiler, Make, pkg-config, curl, unzip, cmp and sha256sum.

## Download

Run `gh auth login` as the bot user. In an empty directory, set your trusted repository, tag and architecture (`amd64` or `arm64`).

```bash
(
  set -eu
  repo=OWNER/REPO
  tag=v1.0.0
  arch=amd64
  file="ahonbotto-$tag-linux-$arch.tar.gz"
  branch=$(gh api "repos/$repo" --jq .default_branch)
  commit=$(gh api "repos/$repo/git/ref/tags/$tag" --jq .object.sha)
  gh release download "$tag" --repo "$repo" --pattern "$file"
  gh attestation verify "$file" --repo "$repo" --deny-self-hosted-runners \
    --signer-workflow "$repo/.github/workflows/release.yml" \
    --source-ref "refs/heads/$branch" --source-digest "$commit"
  tar -xzf "$file"
)
```

## Install

After verification succeeds, follow the [migration steps](../README.md#migrate-from-typescript). For a fresh install, create a private [`.env`](../.env.example) with `DISCORD_TOKEN` and optional `YOUTUBE_TOKEN`, then start at step 4.

## Update

Keep `gh` authenticated for the service user. Choose manual or daily updates.

```sh
ctl="$HOME/.local/share/ahonbotto-dx/current/bin/ahonctl"
"$ctl" update       # Install now
"$ctl" auto-update  # Enable daily checks
```

## Publish

Run **Actions → Release** on the default branch. Tags start at `v1.0.0`, then follow your patch, minor or major selection.
