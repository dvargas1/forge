# Forge v1 Technical Specification (Local CLI)

Forge v1 is a standalone, statically linked Go CLI (`CGO_ENABLED=0`, Linux
`amd64`/`arm64`) that installs, updates, validates, and manages Grafana Alloy on
a single host. The core engine (`internal/engine`) is UI-agnostic so the v1.5
web portal (`forge server`) can share it directly.

## CLI Command Tree

Global persistent flags (all overridable via env vars):

| Flag | Env Var | Default |
|---|---|---|
| `--config` | `FORGE_CONFIG` | Auto-detected from `/etc/default/alloy` or `/etc/sysconfig/alloy`, else `/etc/alloy/config.alloy` |
| `--state-dir` | `FORGE_STATE_DIR` | `/var/lib/forge` |
| `--secrets-dir` | `FORGE_SECRETS_DIR` | `/etc/alloy/secrets` |
| `--alloy-bin` | `FORGE_ALLOY_BIN` | `alloy` from `PATH` |
| `--alloy-addr` | `FORGE_ALLOY_ADDR` | Auto-detected `--server.http.listen-addr`, else `127.0.0.1:12345` |
| `--json` | — | `false` (machine-readable output on read/preview commands) |

Commands:

- `forge version` — print Forge version.
- `forge status` — Alloy detection, health, drift state, counts, last revision.
- `forge adopt [--yes]` — conservatively analyze existing config, preview what will be adopted vs preserved verbatim as opaque, and record baseline in SQLite without rewriting disk.
- `forge destination add|list|show|edit|remove|rotate-secret` — manage reusable `prometheus`, `loki`, and `otlp` destinations. Secrets are accepted only via `--secret-stdin`, `--secret-file`, or interactive hidden prompt (never literal flags).
- `forge integration types|add|list|show|edit|remove` — manage catalog integrations via typed flags or `--params-json` / `--params-file`.
- `forge raw add|list|show|remove` — manage raw River escape-hatch blocks (from `--file` or stdin).
- `forge diff` — show unified diff between disk config and desired rendered config (plus drift diff when diverged).
- `forge validate` — run 2-layer validation (`alloy/syntax` + `alloy validate` when available).
- `forge apply [--yes] [--force] [--no-reload] [-m msg]` — refuse on drift/unadopted config unless `--force`; validate, back up, atomic-write, hot-reload/restart, health-check, and auto-rollback on failure.
- `forge history [--limit N]` — list immutable revisions.
- `forge rollback [revision-id] [--yes] [--force] [--no-reload]` — restore a revision's structured snapshot and disk config through the safe apply pipeline (defaults to previous applied revision; never reverts secrets).
- `forge alloy status|install|upgrade [--version V] [--dry-run]` — detect/install/upgrade Alloy from official Grafana `apt`/`rpm` repos.

## SQLite Schema (`<state-dir>/forge.db`)

Managed behind `internal/store.Store` (`modernc.org/sqlite`, WAL mode, foreign keys on):

- `schema_migrations(version, applied_at)`
- `meta(key, value)` — stores `last_applied_revision_id`, `last_applied_sha256`
- `destinations(id, name, river_label, type, url, protocol, auth_type, username, secret_path, secret_sha256, tls_insecure, headers_json, created_at, updated_at)`
- `integrations(id, name, type, enabled, target_expr, params_json, created_at, updated_at)`
- `raw_blocks(id, name, enabled, target_expr, content, created_at, updated_at)`
- `opaque_blocks(id, position, content, source_note, updated_at)`
- `revisions(id, created_at, action, status, message, rendered_config, sha256, snapshot_json, backup_path, error_message)`

Plaintext secrets are **never** stored in SQLite.

## Disk Layout & Compilation

Single file (default `/etc/alloy/config.alloy`):

1. All `opaque_blocks` emitted verbatim in `position` order (never re-printed through the AST printer).
2. Managed section wrapped in markers:
   ```alloy
   // --- forge:managed:begin ---
   // Managed by Forge. Manual edits will be flagged as drift.
   // ... Destinations (sorted by name) ...
   // ... Enabled Integrations (sorted by name) ...
   // ... Enabled Raw Blocks (sorted by name, preceded by // forge:raw:<name>) ...
   // --- forge:managed:end ---
   ```
3. Full compiled output is always parsed by `github.com/grafana/alloy/syntax/parser.ParseFile` before returning.

## River Rendering Rules

- **Destinations:**
  - `prometheus` -> `prometheus.remote_write "<river_label>"` (`basic_auth { username, password_file }` or `bearer_token_file`, optional `tls_config { insecure_skip_verify = true }`).
  - `loki` -> `loki.write "<river_label>"` (same endpoint auth/TLS shape).
  - `otlp` -> `otelcol.exporter.otlp` (`grpc`, default) or `otelcol.exporter.otlphttp` (`http`). Basic auth emits `otelcol.auth.basic` with `client_auth { username, password_file }`; bearer auth emits `local.file` (`is_secret = true`) + `otelcol.auth.bearer` referencing `.content`.
- **Integrations:**
  - `host-metrics` -> `prometheus.exporter.unix` + `prometheus.scrape` -> Prometheus Destination.
  - `metrics-scrape` -> `prometheus.scrape` with static target maps, optional auth file/TLS/labels -> Prometheus Destination.
  - `logs` (`file`) -> `local.file_match` + `loki.source.file` -> Loki Destination.
  - `logs` (`journal`) -> `loki.source.journal` -> Loki Destination.
  - `otlp-receiver` -> `otelcol.receiver.otlp` (gRPC and/or HTTP) -> `otelcol.processor.batch` -> OTLP Destination and/or bridged `otelcol.exporter.prometheus` (to Prometheus Destination) and/or `otelcol.exporter.loki` (to Loki Destination).

## Conservative Adoption Rules

- Parse full file with `grafana/alloy/syntax/parser.ParseFile`, building block inventory and reference graph (`inRefs`/`outRefs` from `ast.AccessExpr`).
- Adopt `prometheus.remote_write`, `loki.write`, `otelcol.exporter.otlp`, `otelcol.exporter.otlphttp` only if they have a single endpoint/client block, literal URL, supported auth via secret file (never inline literals), and no unsupported nested blocks. Original `block.Label` is preserved as `river_label` so opaque blocks referencing it keep working.
- Adopt pipelines (`host-metrics`, `metrics-scrape`, `logs` file/journal, `otlp-receiver`) only when member blocks have zero unknown incoming/outgoing cross-references, only supported literal attributes, and forward solely to adopted Destinations.
- Everything else is sliced directly from original source bytes (`SliceComplementOpaque`) and stored untouched in `opaque_blocks`.
- Adoption does **not** rewrite disk; it saves the baseline snapshot and sets `last_applied_sha256` to the current disk hash.

## Drift State Machine

| State | Condition | `forge apply` default |
|---|---|---|
| `not_initialized` | No file on disk and no applied revision | Allowed |
| `unadopted` | File exists on disk, no prior applied/adopted revision | Blocked (use `forge adopt` or `--force`) |
| `drifted` | Disk SHA-256 != `last_applied_sha256` (including missing file after prior apply) | Blocked (use `forge adopt` or `--force`) |
| `in_sync` | Disk SHA-256 == `last_applied_sha256` == `desired_sha256` | Allowed (no-op) |
| `pending_changes` | Disk SHA-256 == `last_applied_sha256` != `desired_sha256` | Allowed |

## Safe Apply, Reload & Auto-Rollback

1. Verify drift gate (unless `--force`).
2. Verify all referenced secret files exist, are non-empty regular files, and have mode `0600` (no group/other bits).
3. Compile River and run 2-layer validation (`alloy/syntax` + `alloy validate` if binary available).
4. Back up existing config to `<state-dir>/backups/config.alloy.<timestamp>.bak`.
5. Atomic write (`temp file -> fsync -> chmod -> rename`).
6. If reload enabled and Alloy is installed/managed:
   - If active: `POST http://<addr>/-/reload` (HTTP 400 fails immediately; connection failure falls back to `systemctl reload alloy`).
   - If inactive: `systemctl start alloy`.
   - Poll `systemctl is-active alloy` + `GET http://<addr>/-/ready` == 200 (default timeout 10s).
7. On reload/health failure: restore backup atomically (or remove newly created file), attempt best-effort reload/restart, record `failed_rolled_back` revision, and return error.
8. On success: record `applied` revision (or `rollback` revision) with full `StateSnapshot` and update `last_applied_revision_id` and `last_applied_sha256`.
