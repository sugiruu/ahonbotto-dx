# Repository Guidelines

## Project Structure

Keep entry points in `cmd/`. The Discord bot lives in `cmd/ahonbotto`, installation and updates in `cmd/ahonctl`, and release tooling in `cmd/releasebuild`.

Keep Discord interactions in `internal/discord`. Put queue logic in `internal/player`, media lookup in `internal/youtube`, and FFmpeg execution in `internal/transcode`. Keep SQLite access in `internal/storage` and migration logic in `internal/deploy/migrate`. Preserve compatibility with the TypeScript bot’s database.

Embedded audio and images live in `resources/`. Update `resources/SHA256SUMS` when changing assets.

## Build and Development

Use Go 1.27 on Linux AMD64 or ARM64 with CGO enabled. See `README.md` for native dependencies. Run commands from the repository root.

- `make build` verifies dependencies and assets, then builds both executables in `bin/`.
- `make check` runs offline checks for SQLite, media, transcoding and voice encryption.
- `make verify` checks formatting, runs tests with and without the race detector, runs `go vet`, and performs offline checks.

For an authorized live session, configure a private `.env` from `.env.example` and run `bin/ahonbotto run`. Registration changes Discord commands. Use a dedicated test guild.

## Go Style

Run `make fmt` to apply official `gofmt` formatting, including tab indentation. Use short lowercase package names and MixedCaps identifiers. Start exported function comments with the function name and explain behavior or constraints. Use generics when they clarify shared logic.

## Testing

Use Go’s `testing` package. Place `*_test.go` files beside the code they cover. Name tests after behavior, such as `TestRouteEnqueueRequiresVoice`. Run `make test` during development and `make race` for concurrency changes.

Add regression tests for fixes. Use temporary SQLite databases and fake Discord or service clients. Keep credentials and production data out of fixtures. No numeric coverage threshold is configured.

## Commits and Pull Requests

Use short imperative commit subjects, such as “Preserve SQLite data during migration”. Keep each commit focused. In pull requests, describe the behavior change, link relevant issues, and report `make verify` results. Flag changes to database compatibility, Discord permissions or deployment steps.
