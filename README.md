# actindo CLI

> [!IMPORTANT]
> The CLI works **only with coreAI**. It does **not** work with Core1 accounts.

`actindo` is the command-line client for **coreAI**, in the style of the AWS, Sentry and GitHub
CLIs. Every command is one call to the coreAI API of your tenant, run as the signed-in user.

It is built for AI agents working on your machine as much as for people: a CLI costs an agent no
context until it is called, output is compact JSON that can be trimmed with `--fields` and `--jq`,
errors are machine-readable, and nothing prompts when no one is at the terminal.

```sh
actindo login https://<prefix>.actindo.com --read-only
actindo materials list --fields sku,name
actindo materials get SKU-12345 --jq .name.default
actindo materials price-lists entries search EUR -d '{"limit":5}'
actindo api GET /api/v1/materials/SKU-12345
```

## Disclaimer

- The CLI is provided "as is", without warranty of any kind, under the Apache License 2.0
  (sections 7 and 8 of the [license](LICENSE)).
- Installing the CLI grants no access to any Actindo system. It needs an account on a coreAI
  tenant and can only do what that account's rights, and the restriction of the login, allow.
- Every command runs as the signed-in user. You are responsible for what you, or an agent you
  run, do with it, including changing and deleting data. For agents, use a read-only or
  restricted login (see [Sign in](#sign-in)).
- Actindo may change, deprecate or discontinue the CLI at any time and has no obligation to
  maintain it, to answer issues or to accept pull requests.
- Use of coreAI itself is governed by your agreement with Actindo.

## Install

macOS and Linux:

```sh
curl -fsSL https://github.com/actindo/actindo-cli/releases/latest/download/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://github.com/actindo/actindo-cli/releases/latest/download/install.ps1 | iex
```

The scripts detect the OS and architecture, download the release archive from GitHub Releases,
check it against the release's SHA-256 checksums, and install the binary without `sudo` to
`~/.actindo/bin` (`%LOCALAPPDATA%\actindo\bin` on Windows). They add that directory to your `PATH`
(pass `--no-modify-path` / `-NoModifyPath` to only print how).

Pin a version:

```sh
curl -fsSL https://github.com/actindo/actindo-cli/releases/latest/download/install.sh | sh -s -- --version 1.4.0
```

```powershell
$env:ACTINDO_VERSION = "1.4.0"; irm https://github.com/actindo/actindo-cli/releases/latest/download/install.ps1 | iex
```

Binaries exist for macOS (Apple silicon and Intel), Linux (amd64) and Windows (amd64). You can also download an archive
from the [releases page](https://github.com/actindo/actindo-cli/releases) and check it with
`sha256sum -c checksums.txt --ignore-missing`.

Update in place, again with checksum verification:

```sh
actindo upgrade                  # latest release
actindo upgrade --version 1.4.0  # a given release
actindo upgrade --check          # only compare versions
```

Release binaries are not yet code-signed or notarized; they are verified by their SHA-256
checksums.

## Sign in

```sh
actindo login https://<prefix>.actindo.com
```

The CLI signs in with OAuth authorization code + PKCE (S256), as the public client `actindo-cli`.
Your browser opens the tenant's normal sign-in (password, TOTP or SSO, as your tenant requires);
the result comes back to the CLI on `http://127.0.0.1:<random port>/callback`.

**No browser on this machine** (SSH, containers, sandboxes):

```sh
actindo login https://<prefix>.actindo.com --no-browser
```

The CLI prints the sign-in URL. Open it anywhere, sign in, and paste the code the page shows (or
the page's whole URL) into the CLI.

**Restricted logins.** A login can have fewer rights than you have:

```sh
actindo login https://<prefix>.actindo.com --read-only
actindo login https://<prefix>.actindo.com --scopes material.materials.read,orders.orders.read
```

`--read-only` admits only reading requests (GET and QUERY); `--scopes` limits the login to those
scopes, intersected with your live rights. Both only preselect: you confirm the restriction on
the consent screen and can narrow it further there, never widen it beyond your own rights. To
change a restriction, sign in again. **Use a restricted login for agents.**

To find the scopes a task needs, name its commands:

```sh
actindo scopes materials get orders orders search    # material.materials.read,orders.orders.read
actindo login https://<prefix>.actindo.com --scopes "$(actindo scopes materials get orders orders search)"
```

`actindo scopes` prints the scopes the API publishes for those commands, comma-separated for
`--scopes`. Where a command accepts one of several scopes, it takes the first, unless another
command already needs one of them. When every command only reads, it also suggests
`--read-only`. With `--json` it lists each command with its scopes.

**Tokens** are stored in the OS keychain (macOS Keychain, Windows Credential Manager, Linux
Secret Service), one entry per profile, and refreshed automatically; refresh tokens rotate.
On a machine without a keychain, set `ACTINDO_TOKEN_STORE=file` to keep them in a file only you
can read (`tokens/<profile>.json` in the config directory).

```sh
actindo auth status   # user, tenant, granted restriction, token expiry, when the login ends
actindo logout        # end the login and remove the tokens from this machine
```

`auth status` asks the tenant about the login (`GET /api/v1/identity/login`): who is signed
in, the restriction granted on the consent screen (read-only, scopes or all your rights), when
the access token expires and when the login ends. It exits with code 3 when the profile is not
signed in or the login has ended. With `--json`, `grantedRestriction` holds `readOnly`, `scopes`
and `allRights`, so an agent can check whether it may write before it tries. A tenant that does
not report the login yet gets the restriction requested at sign-in, as `requestedRestriction`.

`logout` ends the login on the tenant (OAuth token revocation, RFC 7009): it disappears from
**Connected apps** in coreAI. Then it removes the tokens from this machine. If the tenant cannot
be reached or does not offer revocation, the tokens are still removed and the login stays under
Connected apps until it expires; end it there to revoke it at once.

**Profiles** name a tenant, so you can work with several:

```sh
actindo --profile shop-a login https://shop-a.actindo.com
ACTINDO_PROFILE=shop-a actindo materials list
```

The default profile is `default`.

## Commands

The module commands come from the tenant itself: the CLI reads the tenant's module list
(`/docs/modules`: each module's name, description and current view `ETag`) and the OpenAPI
view of the module you call (`/docs/modules/<module>/json`), so the commands always match the API
version the tenant runs. Both are cached per tenant and revalidated at most once a minute: the
module list with its `ETag`, and a cached view needs no request when the list reports it
unchanged. Tenants without `/docs/modules` are read through `/docs/swagger-config`. When you are
not signed in, a snapshot bundled with the CLI serves `--help` only.

```
actindo <module> <resource…> <verb> [arguments] [flags]
```

- **Module**: one of the tenant's API modules (`actindo --help` lists them).
- **Resource**: the literal path segments below `/api/v1/<module>/`, as nested commands
  (`price-lists entries`).
- **Arguments**: the path parameters, in path order (`actindo materials price-lists entries get
  <price-list-key> <sku>`). Values are percent-encoded for you, `/` included.
- **Flags**: query parameters become flags in kebab case (`includeCount` → `--include-count`,
  array parameters are repeatable, booleans work as `--flag` or `--flag=false`). A parameter
  whose name clashes with a CLI flag gets the prefix `param-` (`--param-fields`).
- **Body**: `--data '<json>'`, `--data @file.json` or `--data -` (stdin). `--content-type` picks
  the media type where an operation takes more than one.

| Method | Verb |
| --- | --- |
| GET on a path ending in a parameter | `get` |
| GET on any other path | `list` |
| PUT | `put` |
| PATCH | `update` |
| DELETE | `delete` |
| QUERY | `search` (other QUERY endpoints are named after their last segment, e.g. `evaluate`) |
| POST on a collection | `create` |
| any other POST | named after its last segment: `archive`, `cancel`, `activate`, … |

The CLI sends `QUERY` itself and never uses the deprecated `POST …/search` twins. A QUERY without
`--data` sends `{}`.

When two operations would get the same name, a fixed rule decides:

- For `put`, `update` and `delete`, the operation on one entity (its path ends in a parameter)
  keeps the verb; the one on the whole collection gets `-all`: `assortments members delete
  <assortment> <sku>` and `assortments members delete-all <assortment>`.
- Otherwise the operation with fewer path parameters keeps the verb; the other gets
  `-by-<parameter>`: `barcodes list` (all barcodes) and `barcodes list-by-sku <sku>`.
- Should a name still be taken, a numeric suffix (`-2`) follows, in path order.

**Names set by the API.** Where the derived name is poor, the API sets the command words below
the module on the operation, as `x-actindo-command` (e.g. `barcodes list-for-material`). The CLI
takes them verbatim; they are never renamed. A derived name that a set name takes gets the next
free numeric suffix, and a derived verb that equals a word of a set name gets `-op`. The API's
own check (`command-names.txt` in the coreAI repository) keeps every name unique.

A renamed path or changed method in the API renames its command.

**Discover** what a command does and expects:

```sh
actindo materials --help
actindo materials put --help        # summary, description, scopes, flags
actindo materials put --describe    # parameters, scopes, body schema and an example, as JSON
```

**Any other request**, like `gh api`:

```sh
actindo api GET /api/v1/materials/SKU-1
actindo api QUERY materials/price-lists/EUR/entries/search -d '{"limit":5}'
actindo api PATCH materials/SKU-1 -d @patch.json -H 'Accept-Language: de'
```

Paths are absolute (`/api/v1/…`) or relative to `/api/v1/`.

## Output

| Flag | Effect |
| --- | --- |
| *(none)* | On a terminal: lists as a table, other responses as indented JSON. Piped: compact JSON. |
| `--json` | Compact JSON, also on a terminal. |
| `--fields a,b.c` | Keep only these fields (dotted paths allowed); applied to each item of a list. |
| `--jq <expr>` | Filter with a jq expression; built in, no `jq` needed. Strings print raw. |
| `--all` | Fetch every page of a `list` or `search` (limit 100) and print one JSON object per line (NDJSON). `--fields` and `--jq` apply per item. |
| `--dry-run` | Print the request (method, URL, headers, body) instead of sending it. |
| `-v`, `--verbose` | Log requests and responses to stderr. |

Lists are `{"data": […], "pagination": {"hasMore": …}}`; the table view says when more pages
exist.

## Errors and exit codes

Errors go to stderr as one line of compact `application/problem+json`, with coreAI's `code`,
the localized `detail`, the HTTP `status` and the problem's `context`:

```json
{"code":"MATERIALS.MATERIAL.NOT_FOUND","detail":"No material exists with SKU 'X'.","status":404,"context":{"sku":"X"}}
```

Errors the CLI raises itself have codes starting with `CLI.`.

| Exit code | Class | Cause |
| --- | --- | --- |
| 0 | success | |
| 1 | general | network errors, unexpected responses, anything else |
| 2 | usage | unknown command or flag, wrong arguments, invalid `--data`, missing `--yes` without a terminal |
| 3 | auth | not signed in, login expired or revoked, 401, 403 (missing right, read-only login) |
| 4 | not found | 404 |
| 5 | conflict | 409 |
| 6 | validation | 400, 413, 422 |
| 7 | rate limited | 429, still after the retries |
| 8 | server | 5xx |

## Safety

- **No prompts without a terminal.** `delete` commands (and `actindo api DELETE`) ask for
  confirmation on a terminal; without one they fail with exit code 2 unless `--yes` is passed.
- **Idempotent POSTs** (operations that declare an `Idempotency-Key` header) get a new UUIDv4
  key per call, so retrying a failed call is safe; `--idempotency-key` sets your own.
- **Rate limits:** on `429` the CLI waits for `Retry-After` and retries, up to 3 times (no
  single wait longer than 60 s). CLI traffic counts against the tenant's API limits like any
  client.
- **Restricted logins** are enforced by coreAI, not by the CLI: a read-only login cannot change
  data, whatever command an agent runs.

## MCP servers for Claude Code and Codex

For clients without a shell, coreAI also offers an MCP server. `actindo mcp config` prints its
entry for a tenant:

```sh
actindo mcp config https://<prefix>.actindo.com --client claude   # .mcp.json entry
actindo mcp config https://<prefix>.actindo.com --client codex    # ~/.codex/config.toml table
```

- Claude Code: `{"mcpServers": {"actindo-<prefix>": {"type": "http", "url": "https://<prefix>.actindo.com/api/v1/mcp"}}}`
- Codex: `[mcp_servers.actindo-<prefix>]` with `url = "https://<prefix>.actindo.com/api/v1/mcp"`
  (in `$CODEX_HOME/config.toml` when `CODEX_HOME` is set)

`--write` merges the entry into `.mcp.json` in the current directory or into the Codex config;
other servers and settings stay as they are, and an entry of the same name is replaced only with
`--force`. `--name` sets the server name.

This needs no `actindo login` and no network: the MCP client signs in itself through the
tenant's sign-in on first use, where you can restrict the login. Then run `/mcp` in Claude Code
(or `claude mcp login actindo-<prefix>`), or `codex mcp login actindo-<prefix>`.

## For agents

[`agent-guide/`](agent-guide) holds a Claude skill and an `AGENTS.md` snippet that teach an
agent how to use the CLI: sign-in with a restricted login, discovering commands, the API
conventions and which commands change or delete data.

- Claude Code: copy `agent-guide/skills/actindo` to `~/.claude/skills/actindo` (or to
  `.claude/skills/actindo` in a project).
- Other agents: paste `agent-guide/AGENTS.md` into your project's `AGENTS.md`.

## Configuration

| Variable | Meaning |
| --- | --- |
| `ACTINDO_PROFILE` | Profile to use (default `default`); `--profile` overrides it. |
| `ACTINDO_CONFIG_DIR` | Config directory (default: `actindo` in the OS user config directory). Holds `config.toml`. |
| `ACTINDO_CACHE_DIR` | Cache directory for the tenants' API descriptions (default: `actindo` in the OS user cache directory). |
| `ACTINDO_TOKEN_STORE` | `file` keeps tokens in a 0600 file instead of the OS keychain. |
| `ACTINDO_RELEASES_URL` | Release location for `upgrade` and the install scripts. |
| `BROWSER` | Browser command for `login` on Linux. |

## Development

```sh
go build ./cmd/actindo
go test ./...
golangci-lint run
```

Tests run against local fake servers (`httptest`) with OpenAPI fixtures; none needs a tenant.
The command-name collision test runs against the bundled snapshot, which holds every module.

Refresh the bundled snapshot from a tenant, and the third-party notices after a dependency
change:

```sh
go run ./internal/tools/snapshot -origin https://<prefix>.actindo.com
go run ./internal/tools/notice
```

The snapshot tool also reads an export of the API's documents (`-dir`: `module-list.json` and
`modules/<key>.json`). `-names <file>` writes every command as `<module> <words>\t<METHOD>
<path>`, the form of the coreAI repository's `command-names.txt`; the two must be equal.

Releases: pushing a version tag without a `v` (`1.0.0`) runs [GoReleaser](.goreleaser.yaml), which publishes the archives
(each with `LICENSE`, `NOTICE` and this README), `checksums.txt`, `install.sh` and `install.ps1`
to GitHub Releases.

## Security

Please report vulnerabilities privately, as described in [SECURITY.md](SECURITY.md), never in a
public issue.

## License

Apache License 2.0, see [LICENSE](LICENSE). Third-party notices are in [NOTICE](NOTICE).
