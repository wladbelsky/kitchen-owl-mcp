# kitchenowl-mcp

[![CI](https://github.com/wladbelsky/kitchen-owl-mcp/actions/workflows/ci.yml/badge.svg)](https://github.com/wladbelsky/kitchen-owl-mcp/actions/workflows/ci.yml)
[![Docker](https://github.com/wladbelsky/kitchen-owl-mcp/actions/workflows/docker.yml/badge.svg)](https://github.com/wladbelsky/kitchen-owl-mcp/actions/workflows/docker.yml)

A lightweight [Model Context Protocol](https://modelcontextprotocol.io) server for a **self-hosted
[KitchenOwl](https://github.com/TomBursch/kitchenowl)**. Claude can then save recipes it writes for you,
import recipes from the web, fill your shopping list, plan the week's meals and log shared expenses.

- **Small footprint:** one static Go binary of about 16 MB. The image is distroless, for `amd64` and `arm64`, and uses about 6 MB of RAM when idle.
- **Works with claude.ai, the Claude apps and Claude Code:** it includes an OAuth 2.1 authorization server
  where you sign in with your KitchenOwl account, plus an optional static bearer token.
- **Multi-user:** each person connects with their own KitchenOwl account and sees only their own households.
- **No extra infrastructure:** OAuth state lives in an embedded SQLite file, using a pure-Go driver with no CGO.

## Tools

| Area | Tools |
|---|---|
| Households | `list_households` |
| Recipes | `list_recipes`, `search_recipes`, `get_recipe`, `create_recipe`, `update_recipe`, `delete_recipe`, `import_recipe_from_url`, `list_tags` |
| Shopping lists | `list_shopping_lists`, `get_shopping_list`, `add_items_to_shopping_list`, `remove_items_from_shopping_list`, `add_recipe_to_shopping_list`, `create_shopping_list`, `get_suggested_items` |
| Item catalog | `search_items`, `get_item_options`, `update_item` |
| Meal planner | `get_meal_plan`, `plan_recipe`, `unplan_recipe`, `get_recipe_suggestions` |
| Expenses | `list_expenses`, `add_expense`, `delete_expense`, `list_expense_categories`, `get_expense_balances`, `get_expense_overview` |

Every tool that works on a household takes an optional `household_id`. You can leave it out if you belong to
only one household, or if `KITCHENOWL_DEFAULT_HOUSEHOLD` is set. Read-only and destructive tools carry the
matching MCP annotations, so Claude asks for confirmation before deleting anything.

### Item catalog

KitchenOwl ships predefined items (products) for the household's language, most with an icon and a category,
for example "Картофель" with the `potato` icon in the "Фрукты и овощи" category. Upstream silently
creates a new, icon-less item for any name it doesn't know. Saying "add картошка" would therefore produce a
duplicate "картошка" instead of using the existing item.

To prevent that, shopping-list items and recipe ingredients are matched against the household catalog:

| Name | What happens |
|---|---|
| Exact catalog name (case-insensitive, `ё` = `е`) | The existing item is used, with its icon and category. |
| Anything else | **Nothing is written** for that name. It comes back in `needs_choice` with the closest catalog items. Claude then retries with a candidate's exact name, or creates a new item on purpose with `new_item: true`, an `icon` and optionally a `category`. A recipe is saved only once all its ingredients resolve. |

Some items have no icon or category, including about a fifth of KitchenOwl's own defaults (for example
"Куриный бульон"). Tool results list the items used that lack them in `items_missing_icon_or_category`, so Claude
can offer to fix them. An `icon` or `category` passed with an existing item fills in only what the item lacks;
existing values are never replaced (use `update_item` for that).

Three tools support this:

| Tool | Purpose |
|---|---|
| `search_items` | Looks up colloquial names in the catalog before adding them. |
| `get_item_options` | Lists the 404 icons the KitchenOwl apps can render, and the household's categories. |
| `update_item` | Renames an item, sets its icon or category, or merges a duplicate into an item: its list and recipe entries move over and the duplicate is deleted. |

Example prompts:

> *"Save your carbonara recipe to KitchenOwl, tag it pasta and dinner."*
> *"Import https://example.com/best-lasagna and put it on the plan for Saturday."*
> *"Add everything for the lasagna to my shopping list, except what's optional."*
> *"I paid 54.20 for groceries, split it with Anna."* · *"Who owes whom?"*
> *"Merge the 'картошка' item into 'Картофель'."*

### Ingredient pills in instructions

KitchenOwl renders `@ingredient_name` in a recipe's Markdown description as a pill showing that ingredient and its
amount (`_` for spaces, case-insensitive), and `@ingredient_name{300 g}` with a different amount for that step.
Claude is told to use them, and recipe tools report `@…` references that match none of the recipe's ingredients
in `unmatched_ingredient_refs`, because the apps show those as plain text.

### Why not KitchenOwl's built-in MCP endpoint?

Recent KitchenOwl versions can expose an MCP endpoint at `/mcp` if you set `KITCHENOWL_MCP_ENABLED=true`.
That endpoint only accepts a KitchenOwl JWT as a bearer token. **claude.ai and the Claude apps cannot send
custom headers to remote connectors; they need OAuth.** This server adds that OAuth layer. It also offers
higher-level tools: recipe ingredients to the shopping list, batch add and remove by name, balances and spending
overviews, importing and saving a recipe in one step, and date handling in ISO format. It runs as a separate
small container and needs no changes to KitchenOwl.

## Quick start (Docker Compose)

```bash
git clone https://github.com/wladbelsky/kitchen-owl-mcp && cd kitchen-owl-mcp/deploy
cp .env.example .env      # set domains + secrets (openssl rand -hex 32)
docker compose --profile caddy up -d   # KitchenOwl + MCP + Caddy with automatic HTTPS
```

[`deploy/docker-compose.yml`](deploy/docker-compose.yml) starts KitchenOwl, kitchenowl-mcp and, optionally,
Caddy. If you already have a reverse proxy, run it without `--profile caddy` and see
[Reverse proxy](#reverse-proxy).

The image is published at `ghcr.io/wladbelsky/kitchen-owl-mcp` with these tags:

| Tag | Points to |
|---|---|
| `latest` | the `main` branch |
| `X.Y.Z`, `X.Y` | releases |
| `sha-…` | a specific commit |

### Adding it to an existing KitchenOwl

Add one service to the Compose project that already runs KitchenOwl:

```yaml
  kitchenowl-mcp:
    image: ghcr.io/wladbelsky/kitchen-owl-mcp:latest
    restart: unless-stopped
    environment:
      KITCHENOWL_URL: http://kitchenowl:8080      # see note below
      MCP_PUBLIC_URL: https://mcp.example.com
      MCP_SECRET_KEY: ${MCP_SECRET_KEY}           # openssl rand -hex 32
      MCP_TRUST_PROXY: "true"
    volumes:
      - mcp_data:/data
    ports:
      - "127.0.0.1:8081:8080"                     # for a reverse proxy on the host
```

> **`KITCHENOWL_URL` must point to an HTTP endpoint that serves `/api`.** Use the single
> `tombursch/kitchenowl` image on port 8080, or the `front`/web container (`tombursch/kitchenowl-web`) on port
> 8080. Don't use the backend-only container (`tombursch/kitchenowl-backend:5000`): it speaks the uwsgi
> protocol, not HTTP. The public KitchenOwl URL (`https://kitchenowl.example.com`) also works.

Run the MCP server on **its own (sub)domain**, for example `mcp.example.com`. KitchenOwl's web container
already uses the `/mcp` path for its own MCP endpoint, and OAuth needs the server at the root of an origin.

## Connecting Claude

The MCP endpoint is **`https://mcp.example.com/mcp`** (Streamable HTTP). The bare origin `https://mcp.example.com/` works too.

### claude.ai, Claude Desktop and mobile

1. Go to **Settings → Connectors → Add custom connector**.
2. Enter the URL `https://mcp.example.com/mcp`.
3. Click **Connect**. A KitchenOwl sign-in page from this server opens.
4. Sign in with your KitchenOwl username and password, or paste a long-lived token if you use SSO/OIDC.

Claude registers itself automatically, using dynamic client registration or a client ID metadata document.
If your organization requires a pre-registered client, set `OAUTH_CLIENT_ID` and `OAUTH_CLIENT_SECRET` and
enter the same values under the connector's **Advanced settings**.

### Claude Code

```bash
claude mcp add --transport http kitchenowl https://mcp.example.com/mcp
```

Then run `/mcp` inside Claude Code and pick **Authenticate**. This uses the same OAuth login as claude.ai.
Alternatively, use a static token, which needs `MCP_API_TOKEN` and `KITCHENOWL_TOKEN` on the server:

```bash
claude mcp add --transport http kitchenowl https://mcp.example.com/mcp \
  --header "Authorization: Bearer $MCP_API_TOKEN"
```

### Other assistants

Any MCP client that does OAuth with dynamic client registration or a client ID metadata document can connect
with the same URL. The redirect hosts of these assistants are allowed out of the box
(`OAUTH_ALLOWED_REDIRECT_HOSTS`):

| Client | Redirect URI | Registration |
|---|---|---|
| ChatGPT | `https://chatgpt.com/connector_platform_oauth_redirect` or `https://chatgpt.com/connector/oauth/{id}` | CIMD (`https://chatgpt.com/oauth/client.json`, declares `private_key_jwt`), or DCR |
| Grok | `https://grok.com/connectors-oauth-exchange-code/` | DCR |
| Gemini app | `https://oauth-redirect{,-sandbox,-test}.googleusercontent.com/{r,a}/…` | DCR (all six URIs at once) |
| Gemini Enterprise | `https://vertexaisearch.cloud.google.com/oauth-redirect` | manual: set `OAUTH_CLIENT_ID`/`OAUTH_CLIENT_SECRET` |
| Le Chat (Mistral) | `https://callback.mistral.ai/v1/integrations_auth/oauth2_callback` | DCR |
| Perplexity | `https://www.perplexity.ai/rest/connections/oauth_callback` (`enterprise.` for Enterprise) | DCR |
| Copilot Studio | `https://global.consent.azure-apim.net/redirect/…` | DCR |
| VS Code, Cursor, Windsurf, Codex, Gemini CLI | loopback (`http://127.0.0.1:…`, `http://localhost:…`); VS Code web `https://vscode.dev/redirect`, Cursor web `https://www.cursor.com/…` | DCR |

Only Claude and Claude Code are tested end to end. The other URIs come from vendor documentation (ChatGPT,
Grok, Gemini, Perplexity) or, for the rest, from third-party integration reports, checked in December 2026. If a client reports a redirect error, the
server logs `client registration rejected` with the `redirect_uri`; add its host with `OAUTH_EXTRA_REDIRECT_HOSTS`.

### Local stdio (no server, no network exposure)

```bash
claude mcp add kitchenowl \
  --env KITCHENOWL_URL=https://kitchenowl.example.com \
  --env KITCHENOWL_TOKEN=<long-lived token> \
  -- docker run -i --rm -e KITCHENOWL_URL -e KITCHENOWL_TOKEN ghcr.io/wladbelsky/kitchen-owl-mcp stdio
```

## Authentication

| Option | Clients | How it works | Use it when |
|---|---|---|---|
| **Built-in OAuth 2.1** (recommended) | claude.ai, Claude Desktop/mobile, Claude Code, MCP Inspector | Authorization code + PKCE (S256), dynamic client registration (RFC 7591), client ID metadata documents, refresh-token rotation, revocation (RFC 7009), protected resource metadata (RFC 9728). The sign-in page checks your KitchenOwl credentials and creates a **dedicated KitchenOwl long-lived token** for the connection, stored AES-GCM encrypted. | Always, and it is the only option for claude.ai. Each family member connects with their own account. |
| **Static bearer token** | Claude Code, Claude API MCP connector (`authorization_token`), scripts | `Authorization: Bearer $MCP_API_TOKEN`; requests run as the KitchenOwl user who owns `KITCHENOWL_TOKEN`. | Headless and automation use. Can be combined with OAuth. |
| **Pre-registered OAuth client** | claude.ai (Advanced settings) | Like OAuth, but with a fixed `OAUTH_CLIENT_ID`/`OAUTH_CLIENT_SECRET` instead of open registration. | Your policy forbids dynamic registration. |
| **stdio** | Claude Code / Desktop on the same machine | No HTTP at all; uses `KITCHENOWL_TOKEN`. | Single-user, local. |

Details of the OAuth implementation:

- **Your password:** it goes only to KitchenOwl. The short login session is logged out right after the
  long-lived token is created. You can see that token, named `MCP: <client> (<date>)`, in your KitchenOwl
  settings and revoke it there at any time.
- **Disconnecting:** a client that calls the revocation endpoint ends the connection together with its
  KitchenOwl token. Connections that go unused longer than the refresh-token lifetime (30 days by default) are
  cleaned up and their KitchenOwl tokens revoked automatically. You can also revoke the token in KitchenOwl.
- **Redirect URIs:** dynamically registered and metadata-document clients may only use https redirect URIs on
  `OAUTH_ALLOWED_REDIRECT_HOSTS` (by default the assistants listed in [Other assistants](#other-assistants)),
  or http on loopback. Each registered client must then use exactly the URIs it registered.
- **Client authentication:** clients are public and protected by mandatory PKCE. A metadata document that
  declares `private_key_jwt` (ChatGPT) is accepted, but its client assertion is not verified.
- **Restricting users:** `OAUTH_ALLOWED_USERS` limits which KitchenOwl usernames may connect.
- **Login protection:** login attempts are rate-limited per IP. The form is CSRF-protected and cannot be framed.

Not built in: delegating to an external IdP such as Authelia, Authentik or Keycloak. See the [roadmap](#roadmap).
An unauthenticated mode is not offered for public deployments. `MCP_AUTH_DISABLED=true` exists for local
testing only.

## Configuration

All settings are environment variables. Secrets also accept a `*_FILE` variant for Docker secrets, for example
`MCP_SECRET_KEY_FILE=/run/secrets/mcp_key`.

| Variable | Default | Description |
|---|---|---|
| `KITCHENOWL_URL` | — (required) | KitchenOwl base URL, e.g. `http://kitchenowl:8080` |
| `MCP_PUBLIC_URL` | — | Public origin of this server, e.g. `https://mcp.example.com`. Required for OAuth. |
| `MCP_SECRET_KEY` | — | ≥ 32 characters. Encrypts stored KitchenOwl tokens and signs forms. **Changing it invalidates all connections.** |
| `OAUTH_ENABLED` | auto | `true` when `MCP_PUBLIC_URL` and `MCP_SECRET_KEY` are set |
| `OAUTH_ALLOWED_USERS` | (anyone) | Comma-separated KitchenOwl usernames allowed to connect |
| `OAUTH_ALLOWED_REDIRECT_HOSTS` | Claude, ChatGPT, Grok, Gemini, Le Chat, Perplexity, Copilot Studio, VS Code/Cursor web, loopback (see [Other assistants](#other-assistants)) | Hosts allowed in client redirect URIs. Replaces the default list. |
| `OAUTH_EXTRA_REDIRECT_HOSTS` | — | Hosts added to the list above, e.g. a client not listed by default |
| `OAUTH_CLIENT_ID` / `OAUTH_CLIENT_SECRET` | — | Optional pre-registered client |
| `OAUTH_ACCESS_TOKEN_TTL` | `1h` | Access token lifetime |
| `OAUTH_REFRESH_TOKEN_TTL` | `720h` | Refresh token lifetime, and the inactivity period after which a connection is cleaned up |
| `MCP_API_TOKEN` | — | Static bearer token (≥ 32 chars). Needs `KITCHENOWL_TOKEN`. |
| `KITCHENOWL_TOKEN` | — | KitchenOwl long-lived token used for static-token and stdio requests |
| `KITCHENOWL_DEFAULT_HOUSEHOLD` | — | Household id used when a tool call omits `household_id` |
| `MCP_DATABASE_URL` | `sqlite:///data/kitchenowl-mcp.db` | OAuth state storage. Only SQLite for now. |
| `MCP_LISTEN_ADDR` | `:8080` | Listen address |
| `MCP_TRUST_PROXY` | `false` | Trust `X-Forwarded-For` (set when behind a reverse proxy) |
| `MCP_AUTH_DISABLED` | `false` | **Local testing only:** no authentication; uses `KITCHENOWL_TOKEN` |
| `TZ` | `UTC` | Time zone used to read and show expense dates |
| `LOG_LEVEL` / `LOG_FORMAT` | `info` / `text` | `debug`/`info`/`warn`/`error`; `text`/`json` |

The binary has these commands:

| Command | What it does |
|---|---|
| `serve` | Run the HTTP server (default) |
| `stdio` | Serve MCP over stdin/stdout |
| `healthcheck` | Probe the local server; used by the Docker `HEALTHCHECK` |
| `version` | Print the version |

HTTP endpoints:

| Path | Purpose |
|---|---|
| `/mcp` | MCP (Streamable HTTP, stateless) |
| `/` | Alias of `/mcp` for MCP clients (POST, or GET with `Accept: text/event-stream`); otherwise an info page |
| `/.well-known/oauth-protected-resource[/mcp]` | Protected resource metadata |
| `/.well-known/oauth-authorization-server` | Authorization server metadata |
| `/oauth/{register,authorize,token,revoke}` | OAuth endpoints |
| `/healthz` | Liveness check |
| `/readyz` | Readiness check: KitchenOwl reachable and database OK |

## Reverse proxy

claude.ai connects from Anthropic's servers, so `MCP_PUBLIC_URL` must be reachable from the internet over
HTTPS with a valid certificate. Set `MCP_TRUST_PROXY=true` behind a proxy. Don't buffer responses.

<details><summary>Caddy</summary>

```caddyfile
mcp.example.com {
	reverse_proxy kitchenowl-mcp:8080 {
		flush_interval -1
	}
}
```
</details>

<details><summary>nginx</summary>

```nginx
server {
    server_name mcp.example.com;
    listen 443 ssl http2;
    # ssl_certificate ...;

    location / {
        proxy_pass http://127.0.0.1:8081;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
        proxy_read_timeout 300s;
    }
}
```
</details>

<details><summary>Traefik (labels)</summary>

```yaml
    labels:
      - traefik.enable=true
      - traefik.http.routers.kitchenowl-mcp.rule=Host(`mcp.example.com`)
      - traefik.http.routers.kitchenowl-mcp.entrypoints=websecure
      - traefik.http.routers.kitchenowl-mcp.tls.certresolver=letsencrypt
      - traefik.http.services.kitchenowl-mcp.loadbalancer.server.port=8080
```
</details>

If you don't want to open ports, a tunnel such as Cloudflare Tunnel or Tailscale Funnel in front of
`kitchenowl-mcp:8080` works too.

## Security notes

- Every request to `/mcp` is authenticated. Tools act with the KitchenOwl permissions of the connected user.
- OAuth tokens are random 256-bit values. Only their SHA-256 hashes are stored. KitchenOwl tokens are stored
  encrypted with AES-256-GCM, using a key derived from `MCP_SECRET_KEY`.
- The container runs as non-root, has a read-only root filesystem and drops all capabilities. Only `/data` is
  writable. Back up the `/data` volume if you want connections to survive a reinstall.
- KitchenOwl can download a photo from `photo_url` or scrape a page from `import_recipe_from_url`. Both are
  requests made by your KitchenOwl server.

## Development

Requires Go 1.26 or newer. Docker is only needed for the end-to-end tests.

```bash
make test        # unit tests (fake KitchenOwl, in-memory MCP transport, full OAuth flow)
make lint        # golangci-lint v2
make e2e         # starts a real KitchenOwl in Docker and runs ./e2e against it
make build       # ./bin/kitchenowl-mcp
```

Run it locally against your instance:

```bash
KITCHENOWL_URL=https://kitchenowl.example.com \
MCP_PUBLIC_URL=http://localhost:8080 MCP_SECRET_KEY=$(openssl rand -hex 32) \
MCP_DATABASE_URL=sqlite://./dev.db go run ./cmd/kitchenowl-mcp
npx @modelcontextprotocol/inspector   # connect to http://localhost:8080/mcp
```

Project layout:

```
cmd/kitchenowl-mcp/     entry point (serve | stdio | healthcheck | version)
internal/config/        environment configuration and validation
internal/kitchenowl/    KitchenOwl REST client (+ kofake: in-memory fake for tests)
internal/tools/         MCP tool definitions
internal/oauth/         OAuth 2.1 authorization server and sign-in page
internal/store/         storage interface, crypto, contract tests; sqlite/ implementation
internal/server/        HTTP wiring: /mcp, auth middleware, metadata, health
e2e/                    tests against a real KitchenOwl (build tag e2e)
deploy/                 docker-compose examples, Caddyfile
```

CI runs on every push and pull request:

- **Lint and tests:** gofmt, `go vet`, golangci-lint, govulncheck, unit tests with `-race`.
- **End-to-end:** the e2e suite runs against `tombursch/kitchenowl:latest`.
- **Image:** a multi-arch build plus a smoke test of the image.

On `main` and on `v*` tags, the image is pushed to GHCR with an SBOM and build provenance. To release, push a
tag such as `v0.1.0`.

## Roadmap

Ideas, roughly in priority order. Contributions are welcome.

- **Category management:** create, rename and reorder item categories (shop sections).
- **Photos:** upload images through KitchenOwl's `/api/upload`. Today only `photo_url` is supported.
- **MCP prompts and resources:**
  - a "plan my week" prompt that combines suggestions, the planner and the shopping list;
  - recipes exposed as resources.
- **More KitchenOwl features:**
  - recipe generation through KitchenOwl's own LLM integration;
  - household settings and member management;
  - expense categories CRUD;
  - export and import.
- **Auth:** delegate login to an external OIDC IdP (Authelia, Authentik, Keycloak) and give scoped tokens
  read-only or per-area permissions.
- **Storage:** a PostgreSQL backend for multi-replica deployments. The `store.Store` interface and its contract
  tests are already in place.

## License

[GPL-3.0](LICENSE.md)

## Acknowledgements

[KitchenOwl](https://github.com/TomBursch/kitchenowl) by Tom Bursch and contributors. This project is an
independent companion and is not affiliated with KitchenOwl.
