# Releases and updates

## Publish

In GitHub Actions, select **Release** and run it on the default branch. The first tag is `v1.0.0`. Later runs use the selected patch, minor or major increment.

The workflow builds Linux AMD64 and ARM64 archives and signs their provenance with GitHub artifact attestations. The repository needs access to GitHub-hosted runners for both architectures and artifact attestations. Restrict who can change the default branch, release workflow and version tags.

## Install

Follow the [README](../README.md) as an unprivileged user with a systemd user session. If the old bot ran in a container, point `LEGACY` at a directory containing its actual `.env` and `runtime/db/`, including any SQLite journal files.

By default the installer uses the checkout's GitHub origin for updates. To choose the trusted source explicitly, use `make install REPO=OWNER/REPO`.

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
