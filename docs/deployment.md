# Releases and updates

## Publish

In GitHub Actions, select **Release** and run it on the default branch. The first tag is `v1.0.0`. Later runs use the selected patch, minor or major increment.

The workflow builds Linux AMD64 and ARM64 archives and signs their provenance with GitHub artifact attestations. The repository needs access to GitHub-hosted runners for both architectures and artifact attestations. Restrict who can change the default branch, release workflow and version tags.

## Requirements

Use Linux AMD64 or ARM64 with systemd, glibc, the C++ runtime and unprivileged user namespaces. Playback needs FFmpeg with libopus, `bwrap`, `prlimit` and `unshare` in `/usr/bin`.

Source builds also need Go 1.27, CGO, a C compiler, Make, pkg-config, curl, unzip, cmp and sha256sum.

## Download

Use a recent GitHub CLI and sign in with `gh auth login`. In an empty directory, set the trusted repository, published tag and architecture (`amd64` or `arm64`). Run this in Bash. Continue only if verification succeeds.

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

For migration, follow the [README](../README.md#migrate-from-typescript). If the old bot ran in a container, point `--legacy` at a directory containing its actual `.env` and `runtime/db/`, including any SQLite journal files.

For a fresh install, create a private `.env` using [the example](../.env.example). Set `DISCORD_TOKEN` and, for search and autoplay, `YOUTUBE_TOKEN`. Skip the migration command and follow the service steps in the README. Add `--scope GUILD_ID` to the install command to limit registration to one server.

Invite the bot with the `bot` and `applications.commands` scopes. Enable Message Content for Markov. Allow messages, embeds, attachments, history, voice connection and speaking.

The service restarts 15 seconds after a crash. Its files live under `~/.local/share/ahonbotto-dx/`. Edit `state/.env` there and run `systemctl --user restart ahonbotto.service` to apply changes. Back up `state/` with the service stopped. Keep the checkout's copy of your credentials private.

## Update

Install a recent GitHub CLI with `gh attestation verify`. Run `gh auth login` as the bot user and ensure the user service can access those credentials without prompting. Check the trusted `Repo` in `~/.local/share/ahonbotto-dx/settings.json`.

To check for a release and install it now, run

```sh
ctl="$HOME/.local/share/ahonbotto-dx/current/bin/ahonctl"
"$ctl" update
```

Use `"$ctl" auto-update` to enable daily checks. Disable them with `systemctl --user disable --now ahonbotto-update.timer`.

A local build accepts the latest stable release on its first update. Later updates require a newer stable version. The updater checks the archive against the trusted workflow, default branch and tagged commit, then runs offline checks. It stops the bot briefly to save `backup/sqlite.db` and switch builds.

If startup or registration fails, the updater attempts to restore the old build. It preserves the live database. Discord may retain partial command changes. After an interrupted switch, run `"$ctl" update` again to recover. Check logs with `journalctl --user -u ahonbotto.service -u ahonbotto-update.service`.
