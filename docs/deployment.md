# Deployment

## Requirements

Linux AMD64 or ARM64, systemd, glibc, C++ runtime, unprivileged user namespaces and `/usr/bin/{ffmpeg,bwrap,prlimit,unshare}`. FFmpeg needs libopus.

Source builds also need Go 1.27, CGO, a C compiler, Make, pkg-config, curl, unzip, cmp and sha256sum.

## Download

For this public repo, use a fine-grained GitHub token with **Public repositories (read-only)**. In an empty directory, set the tag and architecture (`amd64` or `arm64`).

```bash
(
  set -eu
  read -rs -p "GitHub token: " GH_TOKEN
  export GH_TOKEN
  repo=sugiruu/ahonbotto-dx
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

For unattended updates, save `GH_TOKEN=...` in `~/.config/ahonbotto-update.env` (mode `0600`). Run `systemctl --user edit ahonbotto-update.service` and add

```ini
[Service]
EnvironmentFile=%h/.config/ahonbotto-update.env
```

```sh
systemctl --user start ahonbotto-update.service  # Update now
~/.local/share/ahonbotto-dx/current/bin/ahonctl auto-update  # Daily
```

After rolling back the player upgrade, run `ahonbotto register <scope>` with the previous binary for each affected guild ID or `global`. Then delete only the new `/play` and `/player` commands in that scope.

## Publish

Run **Actions → Release** on the default branch. Tags start at `v1.0.0`, then follow your patch, minor or major selection.
