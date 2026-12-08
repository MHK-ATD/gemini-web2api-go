# Gemini Enterprise (`vertexaisearch.cloud.google.com`) Fork

This branch (`feat/gemini-enterprise`) extends `zexadev/gemini-web2api-go` (`v4.34.1` + AskMe R139 patches) with a native **Gemini Enterprise (Discovery Engine Widget API)** upstream backend alongside the existing `gemini.google.com` backend.

## Quick Start

```bash
# Pure Gemini Enterprise mode
./gemini-web2api \
  --port 4981 \
  --backend enterprise \
  --enterprise-config-id 736d2c32-ce1f-4126-bdf7-d2582a4780f8 \
  --cookie-file /path/to/workspace-cookies.txt

# Hybrid mode (Gemini Enterprise for general models, gemini.google.com for AskMe @KB NotebookLM)
./gemini-web2api \
  --port 4981 \
  --backend hybrid \
  --enterprise-config-id 736d2c32-ce1f-4126-bdf7-d2582a4780f8 \
  --cookie-file /path/to/workspace-cookies.txt
```

### Flags & Environment Variables

| Flag | Env var | Default | Purpose |
|---|---|---|---|
| `--backend` | `UPSTREAM_BACKEND` | `enterprise` if config ID set, else `gemini` | `gemini`, `enterprise`, or `hybrid` |
| `--enterprise-config-id` | `ENTERPRISE_CONFIG_ID` | *(none)* | UUID from `https://vertexaisearch.cloud.google.com/home/cid/<id>` |
| `--enterprise-location` | `ENTERPRISE_LOCATION` | `global` | Discovery Engine location |
| `--enterprise-data-stores` | `ENTERPRISE_DATA_STORES` | *(none)* | Comma-separated Discovery Engine data store resource names |
| `--enterprise-keep-sessions` | *(config `enterprise_delete_session`)* | `false` (auto-deletes) | Skip async `widgetDeleteSession` after stateless turns |
| `--enterprise-no-web-search` | *(config `enterprise_web_search`)* | `false` (search enabled) | Omit `webGroundingSpec` from `toolsSpec` |

### Required Google Workspace Cookies

Export from an authorized Workspace session on `vertexaisearch.cloud.google.com`:
- `SID`, `__Secure-1PSID`, `__Secure-3PSID`, `__Secure-1PSIDTS`, `__Secure-3PSIDTS`, `SIDCC`
- `SAPISID`, `__Secure-1PAPISID`, `__Secure-3PAPISID` (required to compute the 3-scheme `Authorization: SAPISIDHASH ... SAPISID1PHASH ... SAPISID3PHASH ...` header)

Set `authuser` on the account record in the Admin UI if the browser profile has multiple signed-in Google accounts (`/u/1/` -> `authuser=1`; single-account profiles use `0`).

### Supported Models

- Built-in catalog (live-verified on Meinhardt Enterprise): `gemini-4-neon`, `gemini-4-hydrogen`, `gemini-4-carbon`, `gemini-4-argon`, `gemini-3.8-flash`, `gemini-3.7-flash`, `gemini-3.5-flash`, `gemini-3.1-pro-preview` (alias `gemini-3.1-pro`), `gemini-2.5-pro`, `gemini-enterprise-auto`, `gemini-enterprise-deep-research`, plus `-thinking` variants.
- **Dynamic discovery:** On first bootstrap of `WIZ_global_data.LqbZsd`, any newly enabled models in GCP (e.g. `claude-opus-5-5`, `claude-sonnet-5-5` if toggled on) are merged automatically into `/v1/models`.

## Connecting AskMe Knowledge Bases via MCP

AskMe already ships a scoped, read-only KB MCP interface (`list_knowledge_bases`, `search_knowledge`, `read_document`, `ask`) via `scripts/deploy/askme-mcp-endpoint.py` and `deploy/mcp-gate/askme-mcp-gate`. There are two complementary ways to expose AskMe KBs to Gemini Enterprise:

1. **Private Host-Side Tool Loop (Zero Public Ingress — Recommended for AskMe Chat):**
   - AskMe's policy shim / WeKnora calls this gateway's `/v1/chat/completions` with OpenAI `tools` (`list_knowledge_bases`, `search_knowledge`, `read_document`).
   - `gemini-web2api-go` translates tool calls via `toolFenceGate` / `parseToolCallsDiag`, and AskMe executes them locally on MIE-HP6 under the **signed-in user's exact RBAC permissions** — zero public MCP port, zero cross-user leakage.
2. **Direct Gemini Enterprise Custom MCP Connector (for Users Inside the `vertexaisearch.cloud.google.com` Web UI):**
   - Mint a read-only `--team-only` endpoint token with `askme-mcp-endpoint create --user <id> --tenant <n> --name "Gemini Enterprise Team KB" --kbs <team_kb_ids> --team-only`.
   - Publish a narrow TLS/OAuth reverse-proxy endpoint (never forwarding `/internal/`) in front of `askme-mcp-gate` and register it as a Custom MCP server in Gemini Enterprise Agents (`long_running_agent_definition.mcp_servers` / Connectors UI).
   - Restrict this path strictly to **workspace-shared team KBs** (`--team-only`), never personal KBs, because Gemini Enterprise's shared connector token represents one service identity.
