# CLAUDE.md — project notes

Working notes for Claude (and humans) about **kitchenowl-mcp**: an MCP server in Go for a self-hosted
KitchenOwl, with a built-in OAuth 2.1 authorization server so that claude.ai custom connectors can use it.
User-facing documentation lives in README.md (English). Keep this file up to date when you learn something new.

## Commands

```bash
go test -race -count=1 ./...                        # unit tests (fast, no network)
go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest run ./...
gofmt -l . ; go mod tidy -diff ; go vet -tags=e2e ./e2e/...
docker compose -f deploy/docker-compose.e2e.yml up -d --wait   # real KitchenOwl on :18081
KITCHENOWL_E2E_URL=http://localhost:18081 go test -tags=e2e -count=1 -v ./e2e/...
docker compose -f deploy/docker-compose.e2e.yml down -v        # fresh instance = fresh onboarding
```

The e2e suite is re-runnable: if onboarding returns 403 it logs in as `e2e-admin`.

## Architecture

| Package | Responsibility |
|---|---|
| `cmd/kitchenowl-mcp` | Subcommands `serve` (default), `stdio`, `healthcheck`, `version`. Logs go to stderr. |
| `internal/config` | Reads env vars into `Config`, validates it. `LoadFrom(mode, getenv)` is used in tests. Secrets support `*_FILE`. |
| `internal/kitchenowl` | Thin REST client, one method per endpoint. `kofake/` is an in-memory fake server that mimics upstream quirks. |
| `internal/tools` | All MCP tools. They receive a `ClientFunc` that returns the KitchenOwl client for the caller. Inputs are typed structs: the SDK infers the JSON schema from `json` and `jsonschema` tags, and embedded structs are flattened. Output is `any` (map), serialized to JSON text. |
| `internal/store` | `Store` interface, AES-GCM `Sealer`, token hashing, `ParseURL`. `storetest.Run` holds the contract tests every backend must pass. `sqlite/` uses modernc.org/sqlite (pure Go), embedded migrations, `MaxOpenConns(1)`, and WAL. |
| `internal/oauth` | Authorization server, described below. `templates/` holds the sign-in page and is embedded. |
| `internal/server` | `/mcp` (and `/` as an alias: users paste the bare domain into claude.ai, which used to return 405; each path has PRM with a matching `resource`, root → `…/`) uses a Streamable HTTP handler that is **stateless**, uses JSON responses and sits behind `auth.RequireBearerToken`. Also serves PRM, `/healthz`, `/readyz`, and request logging. |

### Auth flow

The bearer verifier (`server.verify`) checks credentials in this order:

1. **Static `MCP_API_TOKEN`:** compared in constant time. On a match, requests use `KITCHENOWL_TOKEN`.
2. **OAuth access token:** checked with `oauth.Server.VerifyAccessToken`, which looks up the token hash, loads the
   grant and decrypts its KitchenOwl long-lived token (LLT).

The KitchenOwl token is passed to tools through `auth.TokenInfo.Extra["kitchenowl_token"]` and then
`req.Extra.TokenInfo`.

OAuth (`internal/oauth`):

- **Registration:** DCR at `/oauth/register`. CIMD applies when `client_id` is an https URL; it is fetched only
  from allow-listed, non-loopback hosts and cached for 10 minutes. A static client comes from `OAUTH_CLIENT_ID`/`OAUTH_CLIENT_SECRET`.
- **Hosted assistants** (`config.DefaultRedirectHosts`, README "Other assistants"; checked 2026-12-02 against
  vendor docs fetched with curl):
  - ChatGPT CIMD `https://chatgpt.com/oauth/client.json` declares `"token_endpoint_auth_method":"private_key_jwt"`
    (and lists `none`). We accept it as a public client and don't verify assertions; rejecting it broke ChatGPT.
  - Gemini registers six redirect URIs (3 googleusercontent hosts × `/r/`, `/a/`) in one DCR request, so one
    missing host rejects all.
  - Grok's DCR redirect is `https://grok.com/connectors-oauth-exchange-code/`; a missing host shows up in Grok
    only as "Connection failed".
  - Le Chat's callback (`callback.mistral.ai`) comes from third-party reports; Mistral's help page returned 404.
  - Gemini Enterprise needs a manual client id/secret (our static client).
  - `OAUTH_EXTRA_REDIRECT_HOSTS` appends to the list, because `OAUTH_ALLOWED_REDIRECT_HOSTS` replaces it.
- **`/oauth/authorize` GET:** validates the request, sets a CSRF cookie (HMAC-derived double submit) and renders the sign-in form.
- **`/oauth/authorize` POST:** re-validates the hidden fields, then:
  1. Logs in to KitchenOwl (`POST /api/auth`).
  2. Creates an LLT (`POST /api/auth/llt`, device `MCP: <client> (<date>)`).
  3. Logs out the temporary session.
  4. Stores the **grant**, with the LLT sealed and `owns_token=1`.
  5. Issues an auth code (10 minutes) and redirects with `code`, `state` and `iss`.

  In token mode the user pastes their own LLT instead, and the grant gets `owns_token=0`, so that token is never revoked.
  A pasted JWT with an `exp` claim is rejected: it is a 15-minute session token, while KitchenOwl LLTs have no
  `exp`. If storing the grant or code fails after an LLT was created, that LLT is revoked right away.
- **`/oauth/token`:** handles `authorization_code` (PKCE S256 is mandatory; on mismatch the grant is deleted) and
  `refresh_token` (rotation: the old token is consumed atomically). Both access and refresh tokens are opaque
  random values; only their SHA-256 hashes are stored.
- **`/oauth/revoke`:** ends the whole grant.
  1. It first deletes all of the grant's tokens (`DeleteGrantTokens`), so access ends immediately.
  2. When the grant owns the LLT, it then calls `DELETE /api/auth` with that LLT, which deletes it upstream.
     This uses `context.WithoutCancel`.
  3. **LLTs never expire, so a grant is never deleted before its LLT is revoked.** If KitchenOwl is unreachable,
     the token-less grant stays and the janitor retries. A 401 counts as already revoked.
- **Sign-in page CSP:** `form-action` must include the client's redirect origin. Chrome applies `form-action`
  to the redirect that follows the login POST; with only `'self'` the 302 to `https://claude.ai/api/mcp/auth_callback`
  is silently blocked (the user sees nothing, and a second click fails the CSRF check). This was reproduced in Chromium.
- **Janitor** (runs hourly):
  - deletes expired codes and tokens;
  - finds grants that have no tokens or codes left and were **last used** more than 1 hour ago ("stale"), revokes
    their LLTs, and deletes them;
  - if a revocation fails, it keeps the grant and retries on the next pass.

  Staleness is based on `last_used_at`, not `created_at`. The refresh handler touches the grant *before*
  consuming the old refresh token, so a grant in the middle of a rotation (no tokens for an instant) is not
  mistaken for stale.

## KitchenOwl API facts and quirks

Verified against backend v128 (commit fce44b6e, 2026-11-30) and the e2e suite.

**Conventions**

- **Which URL to use:** `KITCHENOWL_URL` must be HTTP serving `/api`, i.e. the single image or the web container
  on :8080. The backend-only image on :5000 speaks **uwsgi**, not HTTP.
- **Auth:** `Authorization: Bearer <jwt>`. Access JWTs last 15 minutes; LLTs never expire (`expires_delta=False`) until they are deleted.
- **Errors** are plain text (`Request invalid`, `Request unauthorized`, …), sometimes `{"msg": ...}`. `errorMessage()` handles both and drops HTML bodies.
- **Dates** are epoch **milliseconds**. Naive datetimes are serialized as if they were UTC.
- **DELETE** endpoints read arguments from a **JSON body**; a GET's arguments come from the query string.
- **Strict schemas:** some schemas have no `unknown=EXCLUDE`, so any extra field causes a 400. This applies to
  `AddItemByName`, `AddExpense`, `Login` and `CreateLongLivedToken`. Send only the known fields.

**Recipes**

- **`POST /api/household/{h}/recipe` without `description` returns 500** (KeyError). `CreateRecipe` always sends it.
- **`POST /api/recipe/{id}` (update):**
  - every item needs `description` and `optional`, or the request returns 500;
  - a given `items` list or `tags` list **replaces** the existing one.
- **Recipe search** returns at most 10 results.
- **Ingredient pills** (frontend only; the backend stores plain Markdown). Documented in upstream
  `docs/docs/Tips-&-Tricks/markdown.md`, implemented in `kitchenowl/lib/helpers/recipe_item_markdown_extension.dart`.
  - `@name` in the description renders that recipe ingredient with its amount; `@name{300 g}` overrides the amount
    for that spot and is scaled with the servings. Cooking mode lists each step's ingredients from its pills.
  - Syntax: regex `@([^ \n.()\\/?*+,!%$#@^;:"=~{]+)({([^}]*)})?`. `_` stands for a space and matching is
    case-insensitive. The name must be one of **this recipe's** ingredients, compared after upstream strips
    `.()\/?*+,!%#@;:"=~{` from ingredient names; otherwise it is plain text.
  - Single braces: the `{{300g}}` in the backend's LLM prompt is f-string escaping.
  - `savedRecipe` (`internal/tools/pills.go`) reports unmatched `@…` references as `unmatched_ingredient_refs`.
- **Scrape:**
  - `POST /api/household/{h}/recipe/scrape {url}` returns `{recipe, items: {originalLine: item|null}}` and saves nothing.
  - An unsupported site returns 400 `Unsupported website`.
  - The LLM fallback puts `items` and `tags` inside `recipe`, and tags can be strings or objects.

**Planner**

- **Planner dates:** upstream takes the **UTC calendar date** of `cooking_date` and stores midnight. We send
  UTC midnight of `YYYY-MM-DD`.
- **Unscheduled entries** have `date.min`, which serializes to `-62135596800000`; treat year < 1971 as unscheduled.
- **Removing an entry:** `DELETE .../planner/recipe/{id}` with `{cooking_date}` removes that day's entry; without a date it removes the unscheduled entry.

**Item catalog**

- **Defaults:** creating a household with `language` (or setting it later) imports about 655 default items
  **asynchronously** (gevent). They come from `templates/l10n/<lang>.json` with icon and category from
  `templates/attributes.json`. A household without a language has an empty catalog.
- **Defaults without icon/category:** `attributes.json` has empty entries for some keys (e.g. `chicken_broth` =
  "Куриный бульон"). For ru, 141 of 655 items have no icon and 189 no category (checked 2026-12-01; e2e asserts
  "Куриный бульон").
- **Icons:** `item.icon` is a free string. Only the 404 names in the frontend's `kitchenowl/lib/item_icons.dart`
  render; we embed that list (`internal/kitchenowl/icons.txt`, refresh it with `scripts/update-icons.sh`).
- **Endpoints:**

  | Request | Behaviour |
  |---|---|
  | `GET /api/household/{h}/item` | All items |
  | `GET .../item/search?query=` | ≤11 results: prefix, contains and one-typo patterns |
  | `POST /api/household/{h}/item {name, icon?, category?:{id}}` | 400 if the name already exists |
  | `POST /api/item/{id} {name?, icon?, category?:{id}, merge_item_id?}` | Update; see merge below |
  | `GET /api/household/{h}/category` | Item categories; default names have emoji prefixes, e.g. "🥛 Молочное" |

- **Merge:** `merge_item_id=X` on item Y moves X's recipe and list entries to Y, merging descriptions. Y also
  takes X's icon, category and default_key if it lacks them, and X is deleted.
- **Upstream creates items from any unknown name:** `add-item-by-name` and recipe items do this. That is why we
  resolve names first (`internal/tools/catalog.go`), as described below. The **scraper does not** create items:
  it maps each line with `Item.find_name_starts_with` and returns `null` for unknown lines. We still load the
  catalog before scraping, to be safe.
- **Name collisions:** several items can share a normalized name, e.g. the default "Молоко" and a "молоко" that
  was created from free text earlier. An exact match resolves to the best of them: default first, then one with
  an icon, then the lowest id. The others still show up as candidates.
- **Adding by id vs by name:** `PUT /shoppinglist/{l}/item/{id}` adds by id but writes **no history**, and
  suggestions are built from history. To add an item we therefore call `add-item-by-name` with the canonical
  catalog name.

**Shopping lists**

- `add-item-by-name` **does nothing if the item is already on the list**, even when the description differs.
  To change the description, use `PUT /api/shoppinglist/{l}/item/{item}` with `{description}`.
- Bulk removal is `DELETE /api/shoppinglist/{l}/items` with `{items:[{item_id}]}`. Removing an item is how it gets
  "ticked off" (it then shows up in `recentItems`).
- `POST /api/shoppinglist/{l}/recipeitems` takes `{items:[{id,name,description,optional}]}` and merges descriptions.
- The default list is the first list (lowest id). The household dict also has `default_shopping_list`.

**Expenses**

- Listing filters are counter-intuitively named:
  - `startAfterDate=X` means `date < X`;
  - `endBeforeDate=X` means `date > X`;
  - `startAfterId=X` means `id < X`.
- Pages hold 30 expenses, newest first.
- **`POST /api/household/{h}/expense/categories` without `color` returns 500.** Send `"color": null`. We don't
  create categories yet (it is on the roadmap).
- There is no balance endpoint: use `member[].expense_balance` from `GET /api/household/{id}`.
- Overview: `GET .../expense/overview?frame=0..3&steps=N` returns `{"<stepIdx>": {by_category: {"<catId>|-1": sum}, by_subframe}}`.

**Other**

- **Health:** `GET /api/health/8M4F88S8ooi4sMbLBfkkV7ctWwgibW6V` (a hard-coded upstream path). The upstream image's
  HEALTHCHECK runs `uwsgi_curl localhost:5000 …`; the image has no curl or wget.
- **Onboarding:** `GET /api/onboarding` returns `{onboarding: bool}`. `POST /api/onboarding {username,name,password}`
  creates the first admin and returns 403 afterwards. `POST /api/household {name}` creates a household with a "Default" list.
- **Built-in MCP:** upstream has its own MCP endpoint at `/mcp` (`KITCHENOWL_MCP_ENABLED=true`). It accepts only Bearer
  JWT, has no OAuth, and its web container's nginx proxies `/mcp`. That is why we use a separate (sub)domain.

## Conventions and decisions

- **Go version:** Go 1.26 (required by the latest modernc.org/sqlite). Go MCP SDK `github.com/modelcontextprotocol/go-sdk` v1.9.0.
- **No CGO:** `CGO_ENABLED=0`, distroless `static:nonroot` image, `time/tzdata` embedded so `TZ` works.
- **Tool design:**
  - names are verbs with snake_case;
  - descriptions say how to use KitchenOwl correctly, e.g. ingredient name vs. quantity;
  - errors return as tool errors with actionable hints (`tools.friendly`);
  - annotations: read-only, write and destructive are always set.
- **Catalog matching** (`internal/tools/catalog.go`):
  - **Exact match:** names are compared after normalizing (lowercase, `ё→е`, Latin diacritics folded,
    punctuation and emoji stripped). An exact match is used directly.
  - **No match:** the name is not written. It goes into `needs_choice`, which lists up to 5 candidates scored by
    substring, word-stem prefix (first min(5, len−2) runes, at least 3), prefix Levenshtein ≤ 2, plus upstream
    `/item/search` hits.
  - **Recipes are all-or-nothing:** if any ingredient lands in `needs_choice`, the recipe is not saved.
  - **New items:** created only with `new_item: true`. An invalid icon or category is an error that lists
    suggestions, and it is raised before anything is written.
  - **Filling in existing items:** `icon`/`category` given with an exactly matched item are applied only to the
    fields it lacks (`catalog.fillFor`, validated in the resolve pass, written via `POST /api/item/{id}`). Values the
    item has are never replaced or even validated; `update_item` is the way to change them.
  - **Incomplete items:** write tools (recipes, import preview, shopping list) return the used items without icon or
    category in `items_missing_icon_or_category` plus `catalog_hint`, so the agent offers to fix them.
  - The user chose this behaviour (return candidates) over auto-picking the closest item.
- **Household resolution:** explicit `household_id`, then `KITCHENOWL_DEFAULT_HOUSEHOLD`, then the user's only
  household. Otherwise the tool returns an error listing the user's households.
- **Storage:** everything goes through `store.Store`. A new backend adds a package plus `storetest.Run` in its tests, and is wired in `server.New` via `store.ParseURL`.
- **Comments** explain *why* (quirks, security decisions) and are written in English.
- **Lint suppressions:** `//nolint:gosec` is used only with a reason (SSRF and redirect targets are validated before use).
- **README:** English. This file may be extended freely.

## Environment notes (Claude Code cloud sandbox)

- `dockerd` is not running by default. Start it in the background (`dockerd > log 2>&1`) and Docker Hub pulls work.
- `docker build` **fails here** because of the TLS-intercepting egress proxy (`x509: unknown authority` during
  `go mod download`). To test the runtime stage, build the binary on the host and use a Dockerfile that just `COPY`s
  it. The full Dockerfile is verified in the GitHub Actions `Docker` workflow.
- `govulncheck` can't reach vuln.go.dev from the sandbox; it runs in CI.
- `go test -coverprofile` prints `no such tool "covdata"` for packages without tests with the auto-downloaded toolchain. This is harmless.

## Status / TODO

- [x] v1 tools: recipes, shopping lists, meal planner, expenses (26 tools)
- [x] Item catalog matching (needs_choice), `search_items`, `get_item_options`, `update_item` (merge), now 29 tools.
  Verified against a real KitchenOwl with the ru catalog in e2e.
- [x] OAuth 2.1 (DCR, CIMD, PKCE, refresh rotation, revoke, janitor), static token, stdio
- [x] SQLite store behind an interface, with contract tests
- [x] Unit tests, e2e against real KitchenOwl, CI (lint/test/e2e), multi-arch GHCR publishing, compose examples
- [ ] Verify the claude.ai connector end-to-end against a public deployment (needs a real domain)
- [ ] Roadmap items (see README): item/category management, photo upload, prompts/resources, external IdP, Postgres
- [ ] Consider pinning a KitchenOwl version in the e2e matrix (currently only `latest`)
