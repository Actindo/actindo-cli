## coreAI: the `actindo` CLI

This project talks to coreAI through the `actindo` command-line client. Every command is one API
call, run as the signed-in user.

**Sign-in.** The user signs in; do not run `actindo login` yourself unless asked. Check with
`actindo auth status --json` (exit code 3: not signed in or the login has ended).
`grantedRestriction.readOnly` tells whether you may change data. Ask the user for a restricted
login for agent work: `actindo login https://<prefix>.actindo.com --read-only` or `--scopes …`;
`actindo scopes <module> <resource> <verb> …` prints the `--scopes` value the commands you need
require.

**Find commands.** `actindo --help` lists the modules; `actindo <module> --help` the resources;
`actindo <module> <resource> <verb> --help` explains a command and its scopes;
`--describe` prints its parameters, scopes, request body schema and an example as JSON. Load only what
you need. `actindo api <METHOD> <path>` sends any request.

**Shape output.** Output is compact JSON when piped. Use `--fields a,b` and `--jq '<expr>'` to keep
only what you need; `--all` pages through a `list` or `search` and prints NDJSON.

**API conventions.**
- Master data is written with `put` by its key (`actindo materials put <sku> --data @item.json`):
  a full replace, absent fields are reset. `update` (PATCH) changes only the fields sent.
- Search with `search` (HTTP QUERY) and a JSON body: `-d '{"filter":{…},"limit":20}'`.
- Lists return `{"data":[…],"pagination":{"hasMore":…}}`.
- Errors are one line of problem+json on stderr (`code`, `detail`, `context`). Exit codes:
  2 usage, 3 auth, 4 not found, 5 conflict, 6 validation, 7 rate limited, 8 server, 1 other.

**Changing data.** `put`, `update`, `create`, `delete` and named POST actions (`archive`,
`cancel`, `send`, …) change data; their `--help` says so. `delete` needs `--yes` without a
terminal. Confirm destructive or bulk changes with the user first, and prefer `--dry-run` to
show the request. Retrying a failed POST is safe: the CLI sends an Idempotency-Key.
