# STATUS — Forge

A single Go binary that wraps Grafana Alloy: installs and updates it, reads and
maintains its configuration, and (from v1.5) centralizes the configuration of
many machines through Alloy's native `remotecfg`.

- **License:** Apache-2.0
- **Repo:** `github.com/dvargas1/forge` (public)
- **Language of the project:** English (code, CLI, docs, UI)

## Decisions (initial grilling, 2026-10)

### Shape
- **Stack:** Go, single static binary. No runtime dependencies on the target host.
- **Targets (v1):** Linux only, x86_64 and arm64, systemd.
- **Surfaces:** CLI + embedded web portal (server-rendered templates, no frontend
  build step). TUI explicitly out of v1.
- **Modes:** `forge` (local, standalone) and `forge server` (fleet). Same binary.

### Configuration model
- The user-facing unit is an **integration**: a high-level object (type +
  parameters) that Forge validates and **compiles to River**.
- **Destination** is a separate, reusable entity: endpoint + credentials for a
  Prometheus/Mimir, Loki, or OTLP collector. One destination is reused by many
  integrations across many machines.
- An integration carries a **target expression** (labels/attributes) selecting
  which machines it applies to.
- **Escape hatch:** raw River blocks can be attached when the catalog does not
  cover a case.

### Existing configuration
- Parse with `github.com/grafana/alloy/syntax` (parser / ast / printer).
  Known the API is not stable and the printer is not byte-perfect.
- **Adopt** recognized patterns into the structured model; everything else is
  preserved **verbatim as opaque text** and re-injected untouched.
- **Never reprint a block Forge did not understand.** Backup the original file
  before every write.

### Catalog
- Integration **types are Go code**, registered in a catalog. Each type declares
  its parameter schema and its River render function.
- v1 catalog (4 types):
  1. metrics scrape (`prometheus.exporter.*` + `prometheus.scrape` + `remote_write`)
  2. logs (`loki.source.*` + `loki.write`)
  3. OTLP receiver (`otelcol.receiver.otlp` + exporters)
  4. host metrics (`prometheus.exporter.unix`)

### Secrets
- Least plumbing: a credential exists **only when the destination needs one**.
- When needed, the generated River references a file (`password_file`,
  `bearer_token_file`, `credentials_file`) under `/etc/alloy/secrets/` (0600,
  owned by `alloy`), never an inline literal. `password_file` / `credentials_file`
  are confirmed as supported by Alloy's shared HTTP client config.
- **The master value lives only on the Forge server**, marked **write-only** in the
  portal (Forge writes it and never reads it back).
- **Every host that authenticates needs its own copy of the file**, because Alloy
  reads it locally, on the machine running the pipeline. The server provisions it
  over SSH at join time and on rotation. Unavoidable in any design: the credential
  material must exist on the authenticating host, inline or in a file.
- Why a file beats inline in fleet mode: an inline secret is re-sent over the wire
  and rewritten to disk on every config change; a file is pushed once and rotation
  is decoupled from config rendering (Alloy re-reads the file).
- Rotation: the server rewrites the file on every host using that destination,
  over the same SSH channel used for lifecycle, reporting success or failure per
  host in the portal.

### State
- State lives on the **Forge server**, in embedded **SQLite** behind a storage
  interface, so a standalone SQL server (Postgres) can be plugged in later.
- Local mode keeps its own SQLite on the host.

### Drift
- Config is hash-checked on every read. Divergent config is flagged in the portal
  with a visible diff and **never overwritten automatically**. Adopt-back or
  re-apply is an explicit human choice.

### Auth
- **Portal:** single admin token (env var / flag) + cookie session. Listens on
  localhost by default; TLS required when exposed.
- **remotecfg:** static bearer token over TLS.

### Topology and fleet
- Remote lifecycle operations run over **SSH from the server**. No Forge agent on
  managed hosts: only Alloy runs there.
- The server's inventory of machines **is learned from the remotecfg polls**
  (`RegisterCollector` / `GetConfig` carrying id + attributes), not hand-entered.
- Joined hosts keep a **minimal local config**: the `remotecfg` block plus the
  `attributes` that identify the machine. Everything else is composed server-side
  and delivered as one full config file per machine.
- Bootstrap: the portal generates a **join script** (apt/rpm detection, installs
  Alloy from the official Grafana repo, writes the `remotecfg` block, enables
  systemd) tied to a single-use token with expiry, plus a
  "download and inspect before running" variant.

### Licensing note
Apache-2.0 chosen for compatibility with the imported `grafana/alloy` syntax
package and the `grafana/alloy-remote-config` proto.

## Decisions (v1 implementation grill, 2026-12)

### Scope & workflow
- **v1 is 100% CLI.** The embedded web portal moves strictly to v1.5 (`forge server`), keeping `internal/engine` UI-agnostic so both CLI and portal share the same core.
- **Staged workflow (Terraform-style):** CRUD commands write desired state to SQLite; `forge diff`, `forge validate`, and `forge apply` preview, validate, and apply changes to Alloy.

### Disk layout, adoption, and drift
- **Single config file on disk:** default `/etc/alloy/config.alloy` (auto-detected from `/etc/default/alloy` or `/etc/sysconfig/alloy` when present), combining verbatim opaque blocks and a clearly marked Forge-managed section (`// --- forge:managed:begin ---` ... `// --- forge:managed:end ---`).
- **Conservative explicit adoption (`forge adopt`):** adopts clean Destinations (preserving their original `river_label` so opaque blocks referencing them continue to work) and clean isolated pipelines of the 4 v1 catalog types. Any block with unknown cross-references, unsupported attributes/expressions, or inline secrets remains verbatim opaque. Always previews before confirming adoption.
- **Drift protection:** SHA-256 is checked on every read. `forge apply` refuses to proceed on drift or an unadopted existing config file unless the user runs `forge adopt` or explicitly passes `--force`.

### v1 catalog & escape hatch
1. `host-metrics`: `prometheus.exporter.unix` + `prometheus.scrape` -> Prometheus Destination.
2. `metrics-scrape`: generic HTTP `/metrics` scrape (`prometheus.scrape` with static targets, path, interval, scheme, optional auth secret file, extra labels) -> Prometheus Destination.
3. `logs`: file/glob (`local.file_match` + `loki.source.file`) and systemd journal (`loki.source.journal`) -> Loki Destination.
4. `otlp-receiver`: `otelcol.receiver.otlp` (gRPC/HTTP) -> `otelcol.processor.batch` -> OTLP Destination (gRPC `otelcol.exporter.otlp` or HTTP `otelcol.exporter.otlphttp`), with optional bridged routing for metrics (`otelcol.exporter.prometheus` -> Prometheus Destination) and logs (`otelcol.exporter.loki` -> Loki Destination).
- **Escape hatch:** `forge raw add|list|show|remove` manages raw River blocks inside the managed section.

### Local secrets (v1)
- Written directly to `/etc/alloy/secrets/<name>.secret` (`0600`, best-effort `alloy:alloy` ownership when running as root).
- SQLite stores only the file path and SHA-256 digest metadata, never plaintext secret material.
- CLI accepts `--secret-stdin`, `--secret-file`, or a hidden interactive TTY prompt; never literal `--password` or `--token` flags.
- For OTLP basic auth, Alloy's `otelcol.auth.basic` uses `client_auth { username, password_file }`; for OTLP bearer auth, `local.file` (`is_secret = true`) feeds `otelcol.auth.bearer`.

### Validation, apply, rollback, and Alloy lifecycle
- **2-layer validation:** (1) Forge schema + `grafana/alloy/syntax` parse (always), and (2) `alloy validate <tmpfile>` whenever the `alloy` binary is available.
- **Safe apply & reload:** backup original file to `/var/lib/forge/backups/`, atomic write (temp file + fsync + rename), hot-reload (`POST /-/reload` or `systemctl reload alloy`, falling back to `systemctl start`/`restart` if stopped), health-check (`systemctl is-active alloy` + `GET /-/ready`), and immediate auto-rollback to backup if reload or health fails.
- **Immutable history & rollback:** every apply/rollback/adopt records an immutable revision in SQLite (structured `StateSnapshot` JSON, rendered River, SHA-256, backup path, status). `forge rollback` restores both SQLite desired state and disk config through the safe apply pipeline, without versioning or reverting secret files.
- **Install/upgrade:** detects distro via `/etc/os-release` and supports `apt` (Debian/Ubuntu) and `dnf`/`yum` (RHEL/Rocky/AlmaLinux/Fedora) using official Grafana package repositories, with `--version` and `--dry-run`.

### Tech stack
- Go, `CGO_ENABLED=0` static binary (`linux/amd64` and `linux/arm64`).
- `modernc.org/sqlite` (pure Go SQLite), `github.com/grafana/alloy/syntax`, `github.com/spf13/cobra` (`--json` on read/preview commands).
- Default paths (`/var/lib/forge`, `/etc/alloy/config.alloy`, `/etc/alloy/secrets`) are overridable via flags and environment variables for rootless dev and testing.

## Roadmap
- **v1:** local mode only. Detect / install / update Alloy, read existing config,
  CRUD integrations from the catalog, validate, and apply with preview + diff +
  history + rollback.
- **v1.5:** `forge server`, remotecfg listener, portal, join script.
- **Later:** Postgres storage, declarative catalog recipes for third-party
  contributions, TUI, opt-in drift reconcile, staged rollout.

## Local config on a joined host
A joined host keeps exactly three things locally:

1. the `remotecfg` block (url, token, `attributes`),
2. a `logging` block with a configurable level,
3. an optional `local.alloy` escape hatch for machine-local needs that must keep
   working offline.

Everything else, including the base configuration, is composed server-side and
delivered as one full config file per machine. The portal flags `local.alloy`
content as unmanaged, since it bypasses the server as source of truth. The
`attributes` are the one thing the host must declare itself: they are the key the
server uses to tell machines apart. "Minimal" does not mean "empty".

## Access
- Repo: `https://github.com/dvargas1/forge` (`dvargas1/forge`)
- Environment: local CLI development & tests; no prod deployment yet

## References
- [docs/v1-spec.md](docs/v1-spec.md)
- Grafana Alloy official documentation (`https://grafana.com/docs/alloy/latest/`)
- Legacy local notes (not committed): `/home/ubuntu/alloy-remotecfg-reference.md`,
  `/home/ubuntu/alloy-operations-reference.md`, `/home/ubuntu/alloy-config-management-reference.md`
