# Ahonbotto DX

A fully vibe-coded Go rewrite of a hand-crafted [TypeScript Discord bot](https://github.com/skiptirengu/ahonbotto). It keeps the original SQLite database and replaces `!` commands with slash commands. Voice playback supports YouTube and bundled clips.

## Migrate from TypeScript

No Git clone or Go toolchain needed on the server.

1. As the bot user, [download, verify and extract the Linux release](docs/deployment.md#download) into an empty directory.
2. Stop the old bot and keep it stopped. Back up its `.env` and entire `runtime/db/` directory.
3. From the extracted directory, copy the supported settings and SQLite data. Replace the path with the old bot’s directory.

   ```sh
   ./bin/ahonctl migrate --legacy /path/to/ahonbotto
   ```

4. After migration succeeds, replace `OWNER/REPO` with your GitHub repository and install the service. This starts the bot and registers commands globally.

   ```sh
   loginctl enable-linger "$USER"
   ./bin/ahonctl install --repo OWNER/REPO
   systemctl --user status ahonbotto.service
   ```

5. Check `/help` and your saved settings in Discord. You can now remove the old checkout.

**Restrict `/markov`** to trusted users. They can enable history learning or delete the server’s learned sentences.

## Build from source

Use Go 1.27 and the [Linux dependencies](docs/deployment.md#requirements). Run `make build` and `make verify`. For migration, use `make migrate LEGACY=/path/to/ahonbotto` and `make install REPO=OWNER/REPO`.

[Fresh installs and automatic updates](docs/deployment.md#install)
