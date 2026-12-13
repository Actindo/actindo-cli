---
name: actindo
description: Use when reading or changing data in coreAI (Actindo) — materials, orders, warehousing, billing, partners and the other coreAI modules — through the `actindo` command-line client, or when the user mentions an actindo.com tenant.
---

# coreAI with the `actindo` CLI

`actindo` is the command-line client for coreAI. Every command is one API call, run as the
signed-in user with that login's rights. Prefer it to hand-written HTTP calls.

## 1. Check the sign-in

```sh
actindo auth status --json
```

- Exit code 3 or `"signedIn": false`: ask the user to sign in, or to sign in again when the
  login has ended. Do not sign in yourself unless asked.
- `grantedRestriction` is what the login may do: `readOnly: true` means no change will succeed;
  `scopes` lists the rights it may use, or `allRights: true`. Check it before you plan a change.
  (`requestedRestriction` appears instead on older tenants: what was preselected at sign-in.)
- For agent work, suggest a restricted login. The user confirms it in the browser:
  `actindo login https://<prefix>.actindo.com --read-only`, or limit scopes with
  `--scopes material.materials.read,orders.orders.read`. To get the scopes for the commands
  you need: `actindo scopes materials get orders orders search`.
- Several tenants: `--profile <name>` or `ACTINDO_PROFILE`.

## 2. Find the command

Commands come from the tenant's own API: `actindo <module> <resource…> <verb> [args]`.

```sh
actindo --help                               # modules
actindo materials --help                     # resources and verbs of a module
actindo materials price-lists entries --help
actindo materials put --help                 # what it does, scopes, flags
actindo materials put --describe             # parameters, scopes, body schema, example (JSON)
```

Verbs: `list` and `get` (GET), `search` (QUERY with a JSON body), `put` (PUT, full replace),
`update` (PATCH), `delete`, `create` (POST on a collection), and named POST actions such as
`archive`, `cancel`, `activate`. Path parameters are positional arguments; query parameters are
flags (`--include-count`). If two operations share a name, one gets `-all` (collection-wide
put/update/delete) or `-by-<param>`.

Anything else: `actindo api <METHOD> <path> [-d body] [-q k=v] [-H 'Name: v']`.

## 3. Keep output small

Piped output is compact JSON. Trim it before reading:

```sh
actindo materials list --fields sku,name.default
actindo materials get SKU-1 --jq '{sku, active, barcodes: [.barcodes[].code]}'
actindo materials list --all --fields sku | wc -l          # every page, NDJSON
actindo orders orders search -d '{"filter":{…},"limit":5}' --jq '.data[].orderNumber'
```

Lists are `{"data":[…],"pagination":{"hasMore":…}}`; `--all` pages for you (limit 100).

## 4. API conventions

- **PUT master data by key** — `put` is a full replace: absent fields are reset (lists to
  `[]`). Read the record first (`get`), change it, and send it back whole; or use `update` (PATCH)
  for a partial change when the resource offers it.
- **QUERY for search** — `search` sends HTTP QUERY with a JSON body (`filter`, `search`, `sort`,
  `limit`, `offset`, `includeCount`). Without `--data` it sends `{}`.
- **Bodies** — `--data '{…}'`, `--data @file.json`, or `--data -` for stdin.
- **Errors** — one line of problem+json on stderr: `code` (e.g. `MATERIALS.MATERIAL.NOT_FOUND`),
  `detail`, `context` (for validation, `context.issues[]` names the failing fields).
  Exit codes: 1 other/network, 2 usage, 3 auth (403 also means a missing scope or a read-only
  login), 4 not found, 5 conflict, 6 validation, 7 rate limited, 8 server.
- **429** is retried by the CLI after `Retry-After`; exit 7 means it still failed. Back off.

## 5. Changing and deleting data

- Commands that change data say "Changes data." in `--help`; `--describe` shows
  `"changesData": true`. GET and QUERY commands never change data.
- `delete` / `delete-all` need `--yes` when there is no terminal. Without it they fail (exit 2)
  rather than prompt.
- **Before any change, tell the user what you will change and get their go-ahead**, especially
  for deletes, bulk changes, and actions with outside effects (sending emails, cancelling,
  booking, publishing). Show the exact request with `--dry-run` first.
- A failed POST can be retried safely: the CLI sends a fresh Idempotency-Key per call; pass
  `--idempotency-key <uuid>` to repeat the same call exactly.
- A read-only login is refused with exit 3 on any change; that is the restriction working, not
  an error to work around.
