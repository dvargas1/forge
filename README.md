# Forge

A single Go binary that installs, configures and maintains
[Grafana Alloy](https://grafana.com/docs/alloy/latest/) on a machine, and from
v1.5 centralizes that configuration across a fleet.

> **Status: v1 local CLI implemented.** Full v1 technical details live in
> [docs/v1-spec.md](docs/v1-spec.md) and architecture decisions in
> [STATUS.md](STATUS.md). Fleet server mode (`forge server`) is planned for v1.5.

## The problem

Alloy is powerful, but it is configured in River, a full configuration language
with components, expressions and cross-references. Managing one host is fine.
Managing twenty means editing files by hand on each one, or writing your own
Ansible roles, and either way nothing tells you which machine diverged from what
you intended.

Forge makes Alloy manageable at both ends of that scale: a single host with a
standalone binary (v1), and a fleet with a central server (v1.5).

## What Forge does

### Local mode (v1)

- Detect an existing Alloy install, or install and upgrade it from the official
  Grafana `apt` / `rpm` repositories (`forge alloy status|install|upgrade`).
- Conservatively adopt an existing `/etc/alloy/config.alloy` (`forge adopt`),
  preserving unrecognized or cross-referenced blocks verbatim as opaque text.
- Maintain reusable Destinations (`prometheus`, `loki`, `otlp`), four catalog
  integration types (`host-metrics`, `metrics-scrape`, `logs`, `otlp-receiver`),
  and raw River escape-hatch blocks (`forge raw`).
- Store credentials only as `0600` files under `/etc/alloy/secrets/` (never in
  SQLite or inline in River).
- Validate in two layers (`grafana/alloy/syntax` + `alloy validate` when
  available), back up before writing, atomically update, hot-reload/restart,
  health-check, and automatically roll back on reload failure.
- Track drift via SHA-256 and refuse `forge apply` on divergence unless you run
  `forge adopt` or pass `--force`.
- Record immutable revisions in SQLite with lossless `forge rollback`.

### Server mode (v1.5, planned)

- `remotecfg` listener so hosts running Alloy pull their composed config.
- Fleet inventory learned from `remotecfg` polls.
- Embedded server-rendered web portal sharing `internal/engine`.
- Join script for bootstrapping new hosts.

## Build

Requires Go 1.24+. No CGO or runtime dependencies required.

```bash
go build -o forge ./cmd/forge
```

Static cross-compilation for v1 targets:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o forge-linux-amd64 ./cmd/forge
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o forge-linux-arm64 ./cmd/forge
```

## Quickstart

All system paths are overridable via flags (`--config`, `--state-dir`,
`--secrets-dir`, `--alloy-bin`, `--alloy-addr`) or environment variables
(`FORGE_CONFIG`, `FORGE_STATE_DIR`, `FORGE_SECRETS_DIR`, `FORGE_ALLOY_BIN`,
`FORGE_ALLOY_ADDR`).

```bash
# Detect or preview installing Alloy
forge alloy status
forge alloy install --dry-run

# Conservatively adopt an existing config (never rewrites disk)
forge adopt

# Add a reusable destination (secret via stdin, file, or interactive prompt)
printf '%s' "$MY_TOKEN" | forge destination add prom \
  --type prometheus \
  --url https://mimir.example.com/api/v1/push \
  --auth bearer \
  --secret-stdin

# Add catalog integrations
forge integration add host --type host-metrics --destination prom --interval 30s
forge integration add syslogs --type logs --destination loki --source journal

# Preview, validate, and apply
forge diff
forge validate
forge apply

# Inspect state, history, or roll back (secrets are never reverted)
forge status --json
forge history
forge rollback
```

## Tests

```bash
go vet ./...
CGO_ENABLED=0 go test -v ./...
```

## Roadmap

| Version | Scope |
|---|---|
| v1 | Local CLI: install/upgrade Alloy, conservative adopt, CRUD destinations/integrations/raw blocks, 2-layer validate, diff, safe apply with auto-rollback, immutable history & rollback. Linux only, systemd. |
| v1.5 | `forge server`: remotecfg listener, fleet inventory, portal, join script. |
| later | Pluggable SQL storage, declarative catalog recipes for third parties, TUI, opt-in drift reconcile, staged rollout. |

## License

[Apache-2.0](LICENSE). Chosen for compatibility with the `grafana/alloy` syntax
package and the `grafana/alloy-remote-config` protocol definitions that Forge
builds on.

## Not affiliated with Grafana Labs

Forge is an independent project. It is not affiliated with, endorsed by, or
sponsored by Grafana Labs. Grafana and Alloy are trademarks of Grafana Labs and
are used here only to describe interoperability.
