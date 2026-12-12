# Ahonbotto DX

This is a **fully vibe-coded** migration of a previously hand-crafted TypeScript Discord bot to Go. It has 20 slash commands, plays audio in voice channels, and uses the original SQLite database format.

## Build and test

Use Linux AMD64 or ARM64 with Go 1.27, CGO, a C compiler, the C++ runtime, Make, pkg-config, curl, unzip, cmp and sha256sum.

Playback needs glibc, unprivileged user namespaces and `ffmpeg` with libopus, `bwrap`, `prlimit` and `unshare` in `/usr/bin`. The bot tests the sandbox before connecting to Discord.

```sh
make build
make verify
```

Make verifies Go modules, bundled media and Discord's libdave before building. Keep `.deps/lib/libdave.so` alongside the project. Tests and `bin/ahonbotto check` run without Discord or credentials.

## Migrate from TypeScript

Stop the old bot and keep it stopped. Back up its files. From a clean Go checkout, before creating `.env`, run

```sh
make migrate
```

This copies supported settings and the SQLite database from `../ahonbotto` into `.env` and `runtime/db/sqlite.db`. Use `make migrate LEGACY=/path/to/old` for another location. It leaves the original files and services alone and refuses to overwrite existing data. After success you can remove the old checkout. Keep the backup until you verify the new installation.

## Run

For a fresh install, copy `.env.example` to `.env`. Set `DISCORD_TOKEN` and, for search and autoplay, `YOUTUBE_TOKEN`.

Invite the bot with the `bot` and `applications.commands` scopes. Enable Message Content for Markov. Allow messages, embeds, attachments, history, voice connection and speaking.

As the bot user, enable startup at boot and install the systemd service. Installation starts the bot and registers commands globally. Add `SCOPE=GUILD_ID` to limit registration to one server.

```sh
loginctl enable-linger "$USER"
make install
systemctl --user status ahonbotto.service
```

[Signed releases and optional daily updates](docs/deployment.md)

To run manually instead, use `make build`, `bin/ahonbotto register GUILD_ID` and `bin/ahonbotto run`.

Use `/help` for commands. Search and playback replies are private. Controls follow the bot when it moves voice channels. Disconnecting the bot clears the queue.

Only the five bundled clips and YouTube videos with direct WebM or MP4 audio are supported. Downloads default to 96 MiB and cannot exceed 512 MiB. Keep `runtime/http-cache` private (mode `0700`). The bot clears its cached audio on restart and streams without caching when space runs out.

**Anyone with access to `/markov` can enable channel history learning or delete the guild's learned sentences by disabling it.** Restrict the command in Discord if needed.

[Migration plan and SDK comparison](docs/superpowers/plans/2026-12-12-rewrite.md)
