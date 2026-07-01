# Recall

Local-first search over coding-agent transcript history, written in Go.

This starts the local milestone from the design note:

- import Claude Code JSONL transcripts from `~/.claude/projects`
- import Codex JSONL transcripts from `~/.codex/sessions`
- respect `CLAUDE_CONFIG_DIR` when Claude stores data elsewhere
- store normalized sessions, events, chunks, files, commands, command runs, and ingest cursors in SQLite
- index chunk text with SQLite FTS5
- open a Bubble Tea TUI by default, following the same shell-first shape as `../ticketsolve/sleuth`
- keep scriptable CLI commands for import, move, brief, context, agent bootstrap, teleport, sessions, commands, failures, files, search, show, doctor, daemon, and hook
- run a simple polling daemon or hook-triggered import
- sync local recall records through a small Atuin-style HTTP API

The current importer supports Claude Code and Codex transcripts. Semantic search, `sqlite-vec`, and embeddings are not implemented yet.

## Build

### Prerequisites

- Go 1.26 or newer (see `go.mod`)
- A C compiler (`gcc` or `clang`) with cgo enabled

Recall links against SQLite through `mattn/go-sqlite3`, which is a cgo package
that compiles a bundled SQLite amalgamation. A C toolchain is therefore
required and `CGO_ENABLED` must be `1` (the default for native builds). This is
also why plain `GOOS=... go build` cross-compilation does not work without a
cross C toolchain.

### Build a binary

FTS5 must be enabled through the `sqlite_fts5` build tag. Without it the binary
still compiles, but full-text search fails at runtime.

```bash
go build -tags sqlite_fts5 -o bin/recall ./cmd/recall
```

This produces `./bin/recall` (the `bin/` directory is git-ignored). Verify the
build, including that FTS5 is compiled in:

```bash
./bin/recall doctor   # look for: sqlite_fts5: ok
```

### Install onto your PATH

To install the `recall` command into `$(go env GOPATH)/bin`:

```bash
go install -tags sqlite_fts5 ./cmd/recall
```

## Run From Source

FTS5 is enabled through the SQLite driver build tag:

```bash
go run -tags sqlite_fts5 ./cmd/recall
go run -tags sqlite_fts5 ./cmd/recall doctor
go run -tags sqlite_fts5 ./cmd/recall import --all
go run -tags sqlite_fts5 ./cmd/recall brief "checkout retries" --format json
go run -tags sqlite_fts5 ./cmd/recall agent bootstrap "checkout retries" --scope app/services/checkout
go run -tags sqlite_fts5 ./cmd/recall search "checkout retries" --json
go run -tags sqlite_fts5 ./cmd/recall teleport here <session-id>
go run -tags sqlite_fts5 ./cmd/recall sessions
go run -tags sqlite_fts5 ./cmd/recall commands rspec
go run -tags sqlite_fts5 ./cmd/recall failures rspec
go run -tags sqlite_fts5 ./cmd/recall files app/services
go run -tags sqlite_fts5 ./cmd/recall search "path:app/services timeout payment"
go run -tags sqlite_fts5 ./cmd/recall show <session-id> --around <chunk-id>
```

The default database path is:

```text
~/.local/share/recall/recall.sqlite3
```

Override it with `--db` or `RECALL_DB`. Legacy `RECLAUDE_DB` and `CLAUDE_RECALL_DB` are still accepted.

## Commands

```bash
recall
recall doctor
recall import --all
recall import --source codex --all
recall move /old/project/path /new/project/path
recall rename /old/project/path /new/project/path --dry-run
recall import --path ~/.claude/projects/<project>/<session-id>.jsonl
recall import --source codex --path ~/.codex/sessions/<year>/<month>/<day>/rollout-*.jsonl
recall brief "checkout retries" --format json
recall context <session-id> --format agent-md
recall agent bootstrap "checkout retries" --budget brief --format agent-md
recall search "checkout retries" --json
recall show <session-id>
recall teleport here <session-id> --topic "checkout retries"
recall teleport pack <session-id> --topic "checkout retries" --format json
recall teleport resume handoff.json --cwd /path/to/repo
recall sessions
recall sessions payments --json
recall commands rspec
recall failures rspec --json
recall files app/services --json
recall search "path:app/services timeout payment"
recall show <session-id>
recall daemon --source both --interval 10
recall sync --server https://recall.example.com --token "$RECALL_SYNC_TOKEN"
recall server --listen 127.0.0.1:8765 --token "$RECALL_SYNC_TOKEN"
recall key
recall hook --source auto stop
```

Codex imports also read `~/.codex/state_5.sqlite` in read-only mode when it
exists, enriching imported sessions with titles, previews, model/provider,
agent metadata, git metadata, archive state, and thread spawn edges.

`move`/`rename` rewrites Recall's indexed project paths, moves the matching
Claude transcript project directory when present, and updates matching Codex
`state_5.sqlite` thread cwd values unless `--index-only` or
`--codex-state=false` is used.

`daemon` and `hook` use the same adapter-driven source model as `import`.
Use `--source claude`, `--source codex`, or `--source both`; hook defaults to
`--source auto`, which honors a payload `source` field when present and
otherwise refreshes both local transcript stores.

Running `recall` with no subcommand opens the TUI. The first screen offers:

- `sessions`: browse recent coding-agent work, then open timelines, context packs, teleport packs, or rescue plans
- `search`: enter a local FTS query, browse results, and open session context
- `commands`: search recorded shell commands with nearby file context
- `failures`: search failed shell commands indexed from tool results
- `files`: browse sessions by touched or discussed paths
- `import`: backfill or refresh Claude, Codex, or both local transcript stores into SQLite
- `doctor`: inspect database counts, transcript root, and FTS availability

In the sessions scene, `/` edits the filter, `enter` opens the selected timeline,
`c` opens an agent context pack with budget/topic controls, `t` builds a teleport
continuation pack, and `r` opens the additive rescue planner.

`search` supports lightweight filters:

- `project:<text>`
- `path:<text>`
- `session:<id-prefix>`
- `kind:<event-kind>`
- `tool:<tool-name>`
- `after:<iso-date>`
- `before:<iso-date>`

## Agent Evidence Packs

`brief` and `agent bootstrap` produce bounded Evidence Pack v0 output for coding agents:

```bash
recall brief "Snowflake" --format json --budget brief
recall context <session-id> --format agent-md
recall agent bootstrap "Snowflake" --format agent-md --scope db/scripts/snowflake
```

Evidence packs are explicit historical context, not current truth. They include:

- cited evidence handles like `recall://session/<id>/event/<turn>/chunk/<chunk-id>`
- relevant snippets, files, and observed commands
- required live checks before acting
- local-only and raw-transcript-excluded notices
- basic agent-default redaction of secret-looking values

`failures` uses command outcome indexing. Existing databases get observed command rows backfilled automatically, but pass/fail outcomes are captured when transcripts are imported or refreshed after this schema exists.

## Teleport

`teleport` is the agent-friendly continuation workflow for “find where we worked on X, then resume it on this machine.”

For the common target-machine flow, sync first, use top-level search to identify a session, inspect it if needed, then pass an explicit session id into the continuation command:

```bash
recall sync --server https://recall.example.com --token "$RECALL_SYNC_TOKEN"
recall search "Snowflake query executor" --json
recall show <session-id>
recall teleport here <session-id> --topic "Snowflake query executor" --format agent-md
```

Top-level `search --json` returns results with session ids, titles, projects, snippets, files, commands, evidence handles, and a suggested teleport command. `teleport here` then resolves the selected session id or unique prefix, captures the current repo fingerprint, validates this machine, and prints an agent-ready continuation with required live checks.

For a source-to-target handoff, create a JSON capsule on machine A and validate it on machine B:

```bash
recall search "checkout retries" --json
recall teleport pack <session-id> --topic "checkout retries" --format json > handoff.json
recall teleport resume handoff.json --cwd /path/to/repo --format agent-md
```

Teleport capsules are context checkpoints. They do not move a live Claude process, unsaved editor state, environment variables, or uncommitted working tree changes. The resume check compares repo branch/commit/remote where available, warns on dirty target state, and embeds the historical Evidence Pack for the next agent.

## Sync

The sync implementation follows Atuin's v2 shape: each local database builds an append-only record log, the client compares stream status with the server, uploads local tails, downloads remote tails, and rebuilds searchable local projections after applying downloaded records.

Run a local development server:

```bash
recall server --listen 127.0.0.1:8765 --token "$RECALL_SYNC_TOKEN"
```

Print the local sync encryption key and copy it to another machine:

```bash
recall key
```

Run a one-shot client sync:

```bash
recall sync --server http://127.0.0.1:8765 --token "$RECALL_SYNC_TOKEN"
```

For anything beyond localhost, use HTTPS. The client accepts `http://127.0.0.1` and `http://localhost` for local development or local tunnel origins; non-loopback `http://` endpoints require `--allow-insecure-http`.

The expected hosted setup is to run the binary on localhost and put a TLS-terminating proxy in front of it. Cloudflare Tunnel works well for this:

```bash
recall server --listen 127.0.0.1:8765 --token "$RECALL_SYNC_TOKEN"
cloudflared tunnel --url http://127.0.0.1:8765
recall sync --server https://your-cloudflare-hostname.example --token "$RECALL_SYNC_TOKEN"
```

You can also run HTTPS directly with a certificate and key:

```bash
recall server \
  --listen 0.0.0.0:8765 \
  --token "$RECALL_SYNC_TOKEN" \
  --tls-cert /path/to/fullchain.pem \
  --tls-key /path/to/privkey.pem

recall sync --server https://recall.example.com:8765 --token "$RECALL_SYNC_TOKEN"
```

Security boundary: HTTPS protects auth tokens and record metadata in transit, the token authenticates clients, and record payloads are encrypted client-side before upload. The server stores stream metadata plus encrypted payload envelopes; it cannot read transcript text, file paths, or commands without the shared sync key.

## Privacy Boundary

Local search/import does not send transcript text, file paths, commands, or embeddings to any service. Sync sends record payloads to the configured sync server, so use your own server and HTTPS for non-local deployments.
