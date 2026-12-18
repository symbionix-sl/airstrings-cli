# AirStrings CLI

Command-line interface for the AirStrings remote string management platform. Manages projects, strings, locales, sections, bundles, and imports via the AirStrings API.

## Quick Reference

```
airstrings <command> [options] [--json]
```

Binary: `cmd/airstrings/main.go` — single entry point, no subpackage commands.
Config: `.airstrings/config.json` — per-project workspace with credentials and active env.

## Architecture

```
cmd/airstrings/main.go     # CLI entry point, command routing, all handlers
cmd/airstrings-mcp/        # MCP server (JSON-RPC 2.0 over stdio)
  main.go                  # Server loop, stdin/stdout protocol
  protocol.go              # JSON-RPC + MCP types
  tools.go                 # Tool definitions and handlers
internal/
  bundlepull/               # bundles pull: download, verify, mirror, manifest
    bundlepull.go           # Pull flow, Ed25519 + canonical JSON verification
  catalog/                  # Cached string listing for pull, strings ls, shared ls
    catalog.go              # Sync via string-changes, CDN first download, listing order and paging
  client/                   # HTTP API client (zero external deps)
    client.go               # Base client, request/response, error handling, MaskKey
    projects.go             # Project, environment, locale, bundle operations
    strings.go              # String CRUD, sections, ListAllStrings
    changes.go              # string-changes pages
    imports.go              # CSV import, status polling
    apikeys.go              # API key list/create/rotate/revoke
    cliauth.go              # Login endpoints (device code, loopback grant), org key revoke, GET /v1/org
    promotions.go           # Promote preview/apply
    releases.go             # Release list, rollback preview/apply
    variants.go             # A/B experiments
  doctor/                   # doctor: bundled-fallback integration checks + ignore list
  guide/                    # Environment-guidance wording + SDK snippets shared by CLI and MCP
  output/                   # Terminal output (table, JSON, errors)
    output.go               # Table via tabwriter, JSON mode, Success/Errorf
  workspace/                # Workspace management (.airstrings/ folder)
    csv.go                  # Pure CSV read/write/edit operations
    workspace.go            # Init, Find, LoadConfig, credentials, ResolveClient
    setup.go                # Setup: shared by CLI init and MCP airstrings_init
    resolve.go              # Key precedence (ResolveAuth, OrgAuth, Resolve), --project
    login.go                # Browser login: device-code polling + 127.0.0.1 loopback listener
    credstore.go            # ~/.config/airstrings/credentials.json (org keys)
    rotate.go               # Workspace key rotation
    sync.go                 # Push/pull + single-key push helpers (bridges local CSVs and API client)
```

All command handlers live in `main.go`. No command framework — plain `switch` on `os.Args`. This is intentional; do not introduce cobra, urfave/cli, or similar.

## Conventions

### Go Style

- **Go 1.26.1**, module path `github.com/symbionix-sl/airstrings-cli`
- **Zero external dependencies.** stdlib only. Do not add third-party packages
- **No interfaces unless you need two implementations.** Concrete types everywhere
- **Errors exit immediately** via `output.Errorf()` which prints to stderr and calls `os.Exit(1)`
- **No global state** except `output.JSONMode` and `workspace.ProjectFlag` (set once at startup from `--json` / `--project`)
- **context.Context only where needed** (cancellation in `bundlepull`). Don't thread it through elsewhere

### Command Pattern

Every command follows the same structure:

1. Parse args (manual, no flag package for subcommands)
2. Call `mustClient()` to get an authenticated API client
3. Call one client method
4. Output: `--json` → `output.JSON(v)`, otherwise formatted text or `output.Table()`
5. Errors: `output.Errorf("verb noun: %s", err)`

Local-first commands (`strings set/rm`) skip step 2 unless `--push` is given — `mustClient()` is called per-subcommand, never upfront, so offline mutations need only a workspace, not credentials.

When adding a new command:
1. Add the case to the `switch` in `main()`
2. Write a `handleX(args []string)` function in `main.go`
3. Add the API method to the appropriate file in `internal/client/`
4. Add usage line to `printUsage()` and an entry to `commandHelp` (per-command `--help`)

### API Client

- Auth via `X-API-Key` header (not Bearer)
- All requests go through `client.do(method, path, query, body, result)`
- Paths are built with `envPath()` (environment-scoped) or `projectPath()` (project-scoped)
- API errors are typed as `*APIError` with status code and structured body
- Base URL defaults to `https://api.airstrings.com`, overridable per credential

### Config

- Stored per-project in `.airstrings/config.json`; org logins in `~/.config/airstrings/credentials.json`
- Workspace is found by walking up from cwd (like `.git`)
- `init [<api-key>]` creates the workspace; with no key it logs in (org key stored in `~/.config/airstrings/credentials.json`) and creates the project
- Each workspace is self-contained: credentials, active env, project info
- `env use` switches active environment within the workspace
- Config dir created with `0700` permissions, files with `0600`

### Output

- `--json` flag works with every command (parsed globally before routing)
- Tables use `text/tabwriter` for aligned columns
- Success messages prefixed with `✓`
- Error messages go to stderr, then `os.Exit(1)` — no error returns from handlers

### Workspace

Local workspace for AI-friendly string management. Initialized via `airstrings init`.

```
.airstrings/                  # Created by `airstrings init` in project root
  config.json                 # Workspace config (credentials, project, active env)
  .gitignore                  # Ignores config.json and doctor.json
  doctor.json                 # Ignored doctor checks (optional, written by doctor's interactive prompt)
  strings.csv                 # Unsectioned strings (flat mode)
  home/home.csv               # Section "home" strings
  login/login.csv             # Section "login" strings
```

- `init [<api-key>]` creates workspace with credentials and section dirs (`workspace.Setup`, shared with MCP `airstrings_init`)
- `strings set/rm` manipulate CSVs locally without API calls; `--push` also syncs that single key to the API immediately (`workspace.PushKey`/`PushKeyRemoval`: upsert via `UpsertString` — creating the section remotely if needed — full-key removal via `DeleteString`, locale-only removal via nil-value upsert)
- `strings ls --local` lists local workspace strings offline (no client constructed); reads workspace CSVs via `listLocalStrings`
- `push` uploads all local strings to API in bulk via the import endpoint (creates sections remotely if needed)
- `pull` downloads all remote strings into organized CSVs (overwrites local state)
- Workspace is found by walking up from cwd (like `.git`). `workspace.Find()` handles this
- CSV format: `key,locale,value,format` — one row per key+locale pair
- Key precedence: `AIRSTRINGS_ORG_API_KEY` > `AIRSTRINGS_API_KEY` > workspace key > stored login (`workspace.ResolveAuth`). `workspace.Resolve` builds every client (CLI `mustClient`/`clientFor`, MCP via `ResolveClient`); org-scoped ops use `workspace.OrgAuth`. Exit 9 = login pending. See [AGENTS.md](AGENTS.md) for the agent-facing contract

### MCP Server

Separate binary (`cmd/airstrings-mcp/`) exposing workspace operations as MCP tools via JSON-RPC 2.0 over stdio. Imports the same `internal/` packages as the CLI.

Build: `go build -o airstrings-mcp ./cmd/airstrings-mcp`

Configure in Claude Desktop or any MCP client:
```json
{
  "mcpServers": {
    "airstrings": {
      "command": "/path/to/airstrings-mcp"
    }
  }
}
```

Tools: `airstrings_login`, `airstrings_init`, `airstrings_status`, `airstrings_env_list`, `airstrings_strings_set`, `airstrings_strings_rm`, `airstrings_strings_ls`, `airstrings_push`, `airstrings_pull`, `airstrings_publish`, `airstrings_promote_preview`, `airstrings_releases`, `airstrings_rollback_preview`, `airstrings_rollback`, `airstrings_sdk_config`, `airstrings_variant_set`, `airstrings_variant_start`, `airstrings_variant_stop`, `airstrings_variant_status`, `airstrings_variant_promote`. `airstrings_strings_set`/`airstrings_strings_rm` accept an optional boolean `push` mirroring the CLI `--push` flag (syncs that single key to the API after the local write).

## Non-Negotiables

1. **No secrets in source.** API keys only in `.airstrings/config.json` (0600). Never log or print full keys — use `client.MaskKey` (first 12 + last 4 chars)
2. **No external dependencies.** stdlib is sufficient for this CLI. If you think you need a dep, you're wrong
3. **No command framework.** The switch-based routing is deliberate. It keeps the binary small and the code greppable
4. **Exit on error.** Handlers do not return errors. `output.Errorf()` (exit 1) and `output.Fail(code, ...)` are the error paths. Exit codes (`output.Exit*`): 1 generic, 2 usage, 3 auth, 4 not-found, 5 network, 6 rate-limited, 7 environment protected, 8 plan limit, 9 login pending. `output.FailNext` adds the one next step. Classify API/network failures with `failAPI()`; use `output.Fail(output.ExitUsage, ...)` for bad input. `output.Check`/`Success` drop ANSI when stdout is not a TTY or `NO_COLOR` is set
5. **Validate at boundaries.** Check args before calling the API client. The API provides structured errors for everything else
6. **Config permissions matter.** Dir: 0700, files: 0600. The config contains API keys

## Testing

Run tests:
```bash
go test ./...
```

Tests should:
- Use the stdlib `testing` package only — no test dependencies
- Test client methods with httptest servers, not mocks
- Test config load/save with temp directories
- Test output formatting with captured stdout

## Building

```bash
go build -o airstrings ./cmd/airstrings
go build -o airstrings-mcp ./cmd/airstrings-mcp
```

No Makefile, no build tags, no CGO. Static binaries.

## API Spec

The OpenAPI 3.1 spec is at `../../api/openapi.yaml` (relative to this repo root). Consult it when adding or modifying API client methods.

## String Formats

Two formats: `text` (plain text) and `icu` (ICU MessageFormat). No other values valid. `--format` is required on `strings set` — there is no default; an unspecified or invalid format is rejected before the local CSV write. A `text` value containing a `{…}` placeholder triggers a non-fatal warning (printed to stderr, and included as a `warning` field in `--json` output) suggesting `icu` — the write still proceeds, since braces can be legitimate in plain text.
