# apps-api

Thin HTTP facade on top of the [GFONSECA Apps](https://apps.gfonseca.site) suite:

- **paste** — burn-after-read paste
- **hook** — webhook debugger
- **security** — security scanner (requires a token)

It holds no product state. Every endpoint proxies the corresponding call to
an internal container on `prod_app_network` and streams the upstream's response
back. The reasons to have a facade at all:

- single rate-limit perimeter per IP and per token
- single auth surface for the scanner
- single place to document the API for the public
- base for the MCP server, which speaks only HTTP to this

Live docs: https://apps-api.gfonseca.site/

## Quickstart

```bash
# open paste
curl -X POST https://apps-api.gfonseca.site/v1/paste \
  -H "Content-Type: application/json" \
  -d '{"content":"hello"}'

# open webhook bucket
curl -X POST https://apps-api.gfonseca.site/v1/hook/buckets

# token for security
curl -X POST https://apps-api.gfonseca.site/v1/tokens \
  -H "Content-Type: application/json" -d '{"label":"laptop"}'

# scan
curl -N -X POST https://apps-api.gfonseca.site/v1/security/scans \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"target":"example.com"}'
```

## Rate limits

- No token: 60 requests per hour per IP
- With token: 1000 requests per hour per token

## Deploy

CI pipeline publishes `ghcr.io/guizeira/apps-api:latest` on every push to main.
The VPS's `autodeploy.timer` pulls and rolls every 5 minutes, with a
`/healthz` gate and automatic rollback on failure.
