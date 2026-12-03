# jinn

```bash
go install github.com/dotcommander/jinn/cmd/jinn@latest
echo '{"tool":"read_file","args":{"path":"go.mod"}}' | jinn
echo '{"tool":"run_shell","args":{"command":"go test ./..."}}' | jinn --shell-mode=sandboxed
```

`jinn` is a single-binary tool executor for AI coding agents. It reads one JSON
request on stdin, runs one tool inside the current workspace, and writes one JSON
response on stdout.

Use it when you need a small, deterministic tool layer for an agent loop,
subagent, hook, CI job, or harness integration.

- **No daemon:** spawn `jinn` once per tool call.
- **Single-binary distribution:** no external runtime services; embedded state
  uses pure-Go SQLite.
- **Workspace confinement:** paths stay inside the working directory.
- **Safer mutation:** file writes use atomic replacement and undo snapshots.
- **Shell is opt-in:** the default `disabled` mode omits `run_shell`. Choose
  `sandboxed` for OS confinement or `unsafe` only for explicit compatibility.

## Install

```bash
go install github.com/dotcommander/jinn/cmd/jinn@latest
jinn --version
```

Build from source:

```bash
git clone https://github.com/dotcommander/jinn.git
cd jinn
go build -o jinn ./cmd/jinn/
```

## First calls

Read a file:

```bash
echo '{"tool":"read_file","args":{"path":"go.mod"}}' | jinn
```

Run a command:

```bash
echo '{"tool":"run_shell","args":{"command":"go test ./..."}}' | jinn --shell-mode=sandboxed
```

Inspect a command without running it:

```bash
echo '{"tool":"run_shell","args":{"command":"rm -rf build","dry_run":true}}' | jinn --shell-mode=unsafe
```

The response is always a JSON envelope:

```json
{"ok": true, "result": "..."}
```

`run_shell` also includes risk and exit-code classifications:

```json
{"ok": true, "result": "[dry-run] would execute: rm -rf build", "risk": "dangerous", "classification": "success"}
```

Errors use the same envelope and often include a next-step hint:

```json
{"ok": false, "error": "file not found: missing.go", "suggestion": "verify the path exists with list_dir on the parent, or check for typos"}
```

## Ask structured questions

Jinn includes a shared questionnaire contract for interactive terminals and MCP
elicitation. Validate JSON without opening a terminal:

```bash
printf '%s\n' '{"questions":[{"question":"Proceed?","header":"Approval","options":[{"value":"proceed","label":"Yes","description":"Continue.","recommended":true},{"value":"stop","label":"No","description":"Stop."}]}]}' | jinn ask --validate
```

Run `jinn ask` with the same JSON on stdin to open the terminal questionnaire.
It returns structured JSON answers with stable option values and supports
recommended choices, custom text, multi-select, and cancellation. MCP clients
with form elicitation can call `ask_user_question`
directly; clients without that capability receive a clear tool error.

## Discover tools

Print the OpenAI-compatible function schema:

```bash
jinn --schema
```

Ask from inside the protocol:

```bash
echo '{"tool":"list_tools","args":{"include_schema":false}}' | jinn
```

Start the browser inspector:

```bash
jinn --inspect 127.0.0.1:8787
```

Use MCP discovery mode:

```json
{
  "mcpServers": {
    "jinn": {
      "command": "jinn",
      "args": ["--mcp"]
    }
  }
}
```

`jinn --mcp` speaks MCP 2026-07-28 through the official Go SDK and exposes two
compact MCP tools: `jinn_route` and `ask_user_question`. It recommends matching jinn tools for a task and can
return lean schemas or executable call templates for only those tools. When
`max_tools` is omitted, it returns one confident match or two close matches.
It does not execute filesystem or shell operations itself. The compact surface
is intentional: it keeps model context bounded. Discovery exposes 21 tools by
default and 22 with an explicit
`sandboxed` or `unsafe` shell mode.

MCP hosts that accept only an executable path may launch `jinn` with no
arguments. Jinn detects MCP JSON-RPC on piped stdin while preserving its
existing one-shot `{tool,args}` protocol. For example:

```bash
apfel --mcp /absolute/path/to/jinn "recommend tools for reviewing a Go package"
```

For an opt-in execution surface that is still safe for review and discovery
work, start `jinn --mcp-profile=read-only --mcp`. It keeps `jinn_route` and adds
`jinn_call`, whose schema enum is generated from the canonical read-only tool
allowlist. File/state mutation, shell execution, `memory`, and `undo` are not
available, and the profile forces shell execution off regardless of the
`--shell-mode` flag. The default `--mcp` profile remains non-executing: it routes tools and supports user elicitation.

For Codex or JCode, use the default compact profile and preapprove only the
side-effect-free route lookup; `ask_user_question` remains available when the
host supports elicitation, without widening execution authority. See the
[Codex CLI configuration](docs/harness-integrations.md#codex-mcp-configuration)
and [JCode configuration](docs/harness-integrations.md#jcode-mcp-configuration).

`--mcp-profile=network` keeps this compact routed surface while allowing only
local read-only tools plus `web_fetch`, `web_search`, `web_content`, and `source_check`. Network calls (`web_fetch`, `web_search`, and URL-based `source_check`) leave the
machine and may consume provider quota; `web_content` reads local snapshots only; `jinn_call` remains read-only,
non-destructive, and open-world.

```bash
jinn mcp list http://127.0.0.1:8788/mcp
jinn mcp inspect --command jinn --arg --mcp jinn_route
jinn mcp call http://127.0.0.1:8788/mcp jinn_route -a need '"read source"'
```

The explorer follows paginated tool lists, has a `30s` default deadline, and
uses explicit subprocess argv (no shell). HTTP tokens default from
`JINN_MCP_HTTP_TOKEN` and are never printed. `JINN_MCP_LOG_LEVEL=off|error|info|debug`
controls capped, private JSONL records under `jinn/logs/mcp.jsonl`. Version 2
records link route and call outcomes by `routeId` and retain only bounded
effectiveness metadata; prompts, arguments, paths, and content are never logged.

Current MCP requests use `server/discover`, `tools/list`, and `tools/call` with
`_meta.io.modelcontextprotocol/protocolVersion` set to `2026-07-28` plus
`_meta.io.modelcontextprotocol/clientCapabilities`. Existing clients that send
the older `initialize` handshake are routed through a compatibility path that
retains the compact `jinn_route` and `ask_user_question` surface without exposing
execution tools.
The deterministic black-box checks are documented in
[docs/mcp-smoke-test.md](docs/mcp-smoke-test.md).

For clients that require Streamable HTTP, start the separate opt-in broker:

```bash
jinn --mcp-http
# POST http://127.0.0.1:8788/mcp
```

The HTTP endpoint is stateless and uses the same compact routing/elicitation profile by default,
and accepts the MCP 2026-07-28 request headers. Use
`jinn --mcp-profile=read-only --mcp-http` for the bounded `jinn_route` plus
`jinn_call` surface. Requests need `Accept: application/json, text/event-stream`,
`Content-Type: application/json`, `MCP-Protocol-Version: 2026-07-28`, and a
matching `Mcp-Method` header. A
`tools/call` request also needs `Mcp-Name` matching its tool name.

Loopback is the default and does not require authentication. To bind beyond
loopback, set both environment-only controls before starting the process:

```bash
JINN_MCP_HTTP_TOKEN="$TOKEN" \
JINN_MCP_HTTP_ORIGINS="https://agent.example.com" \
jinn --mcp-profile=read-only --mcp-http 0.0.0.0:8788
```

The token is sent as `Authorization: Bearer $TOKEN`. Origins are exact
HTTP(S) origins, and the insecure allow-any-origin mode is never enabled.
Use a non-loopback bind only on a trusted network or behind a TLS-terminating
proxy or tunnel: bearer tokens authenticate requests but do not encrypt them.
HTTP does not add the stdio legacy `initialize` compatibility path. Use the
[HTTP smoke test](docs/mcp-smoke-test.md#streamable-http-smoke-test) to verify
the real endpoint.

## When to use jinn with another harness

Claude Code, Codex, pi, and similar tools already have native read/edit/shell
surfaces. Add jinn for gaps that are useful as one-shot subprocesses:

- `lsp_query` for one semantic query, or `lsp_batch` for up to 20 queries while
  reusing one language-server process per server type.
- `run_shell` with `dry_run: true` for permission hooks that need semantic risk
  classification before a shell command runs.
- `memory` for scoped SQLite-backed facts, directives, and lessons with optional
  expiry and garbage collection.
- `apply_patch` to validate and atomically apply Codex-style patches outside the
  Codex harness.
- `list_tools` or `--schema` when a custom loop needs a compact tool surface.

Recipes for Claude Code, Codex CLI, pi, and custom loops:
[docs/harness-integrations.md](docs/harness-integrations.md).

---

## Toolset

`jinn` exposes 21 tools by default, or 22 with an enabled shell mode:

| Tool | Description |
| :--- | :--- |
| `read_file` | Read windowed chunks of a file with line numbers (max 50MB). Supports truncation strategies and an exact `next_call` when sequential continuation is safe. Images detected by content; PDFs return a structured error. |
| `multi_read` | Read up to 20 files in one call with per-file windows, partial success, structured per-file errors, and `next_calls` for unfinished input. |
| `write_file` | Atomic full-file write. Creates parent directories automatically. |
| `edit_file` | Targeted text replacement. Handles fuzzy whitespace/quotes, CRLF/BOM preservation, `dry_run` diff preview. Rejects empty `old_text` and no-op edits. |
| `multi_edit` | Apply batch edits with validate-first semantics and per-file atomic writes. Detects overlapping regions, rejects empty or no-op entries. |
| `apply_patch` | Apply a Codex-style patch (`*** Begin Patch … *** End Patch`) to create, delete, or update files. Validates all operations first; writes are per-file atomic. |
| `search_files` | Fast grep/regex search with glob filtering, context lines, fixed-string matching, and JSON result continuations. |
| `search_replace` | Regex search-and-replace across explicit files or glob patterns. Supports capture groups, dry runs, and per-file atomic writes. |
| `run_shell` | Controlled bash execution with risk classification. Process-group kill ensures background children are also terminated on timeout. Dangerous commands blocked unless `force: true`. |
| `run_plan` | Execute a condition-gated plan tree or compact tool-step batch in one deterministic engine walk. Read-only nodes by default; mutations remain risk-gated. |
| `stat_file` | Get metadata (size, lines, mtime) without reading contents. |
| `list_dir` | Recursive directory tree exploration with stable offsets and `next_call` continuation. Hidden files are skipped. |
| `find_files` | Native bounded glob traversal with stable offsets and `next_call` continuation. It does not interpret `.gitignore`. |
| `diff_files` | Unified diff between two files with `is_identical` and `first_changed_line` metadata. |
| `detect_project` | Auto-detect language, frameworks, and build/test/lint commands. |
| `list_tools` | Programmatic tool capability metadata; can include the compact schema on request. |
| `memory` | Persistent, project-scoped key/value store across sessions. Actions: `save`, `recall`, `list`, `forget`. |
| `undo` | Browse, preview, and restore file snapshots captured automatically before every mutation. Existing files over 5 MiB are rejected before mutation so the undo guarantee is preserved. |
| `lsp_query` | Query a language server for `definition`, `references`, `hover`, `symbols`, `diagnostics`, or `rename`. |
| `lsp_batch` | Run up to 20 semantic queries with input-order partial results and one server startup per language-server type. |

---

## Security Model

Security is not an opt-in feature; it is the core of the engine.

## Public web tools

`web_fetch` and `web_search` are opt-in network tools in the normal one-shot schema. Fetch can project Markdown, headings, or links and paginate the projection with zero-based `start_line`, `max_bytes`, and `max_lines`; text carries the selected content while snake-case metadata reports document fields, counts, truncation, `next_start_line`, and the fetch `outcome` (`content`, `suspected_challenge`, or `empty_extraction`). Search returns compact JSON text plus `provider` and `count` metadata; it accepts a bounded `queries` batch (max 5), an explicit ordered `providers` subset, and `workflow: "extractive_summary"` for a deterministic cited digest. Both block private targets and unsafe redirects by default. They are never executable from `run_plan`, even in a mutating node.

Pass `persist_snapshot: true` to either tool to store the result durably (24h TTL, max 50 snapshots/64MiB); the result meta carries `snapshot` with its id and status. `web_content` retrieves a snapshot verbatim — search results (optionally one `item`, or `find_text` filtered) or document text (paginated, or `find_text` matched lines) — without refetching. `source_check` checks lexical `terms` across up to 5 explicit `urls` or document `snapshot_ids`, returning reproducible excerpts with line numbers and `exact_match`/`normalized_match`/`not_found` per term; it makes no semantic verdicts.

```bash
jinn web fetch --reader=defuddle https://example.com/article
jinn web fetch --json --max-lines=200 https://example.com/article
jinn web search --include-domain=go.dev "Go context cancellation"
```

The fetch CLI supports human output and flat `--json` success shapes. Human output appends an explicit marker when `--max-bytes` or `--max-lines` truncates content; JSON includes the corresponding byte/line totals and truncation fields.

A fetch shares one `JINN_WEB_TIMEOUT` budget across requests, retry waits, rendering, and reader fallbacks. With automatic rendering, a usable static extraction is returned with a warning if the rendered extraction is empty or classified as a suspected challenge.

The CLI uses `JINN_WEB_*` configuration only: `JINN_WEB_READER`, `JINN_WEB_SEARCH_PROVIDER`, `JINN_WEB_CACHE_TTL`, `JINN_WEB_CACHE_DIR`, `JINN_WEB_SNAPSHOT_DIR`, `JINN_WEB_TIMEOUT`, `JINN_WEB_CHROME_PATH`, render limits, endpoint overrides, and `JINN_WEB_ALLOW_PRIVATE_NETWORKS`. Search credentials remain `JINA_API_KEY`, `BRAVE_API_KEY`, `EXA_API_KEY`, `TAVILY_API_KEY`, and `SEARXNG_API_KEY`. Reader cache files default to `$XDG_CACHE_HOME/jinn/web/urls`, falling back to `~/.cache/jinn/web/urls`; temporary cache writes use the `.jinn-web-cache-` prefix. Snapshot files default to the sibling `snapshots` directory; `--persist-snapshot` on `jinn web fetch`/`search` reports the snapshot id on stderr.

`web_search` backends: Brave, Exa, and Tavily (keyed), plus SearXNG for keyless self-hosted search. Set `JINN_WEB_SEARCH_PROVIDER=searxng` and point `JINN_WEB_SEARXNG_SEARCH_ENDPOINT` at your instance (default `http://localhost:8080/search`); the instance must have `json` enabled under `search.formats` in its `settings.yml`. When SearXNG returns zero hits and names unresponsive engines, `engine_failures` records the provider, engine, and reason for that query, including after a successful fallback. No key is required; set `SEARXNG_API_KEY` only for reverse-proxied instances that demand a Bearer token. Set `JINN_WEB_SEARCH_PROVIDER=exa,brave,tavily` for an ordered fallback chain; each fallback reports its reason and routing category (`unsupported`, `transient`, `quota`, `network`, `invalid_response`, `empty`).

`web_fetch` intercepts `github.com` repository URLs: roots and `/tree/<ref>/<path>` URLs return a capped file tree resolved against the URL's ref (multi-segment branch names are disambiguated) and path, authenticated with `GITHUB_TOKEN` when set. `/blob/` URLs are rewritten to `raw.githubusercontent.com` and fetched as raw file content; non-code URLs (issues, pull requests, wiki, …) fall through to the generic fetch.

MCP stays non-executing by default: `jinn_route` discovers capabilities and `ask_user_question` uses form elicitation. `--mcp-profile=read-only` exposes local read-only execution only; `--mcp-profile=network` exposes the same compact tools but permits only local read-only tools plus `web_fetch`, `web_search`, `web_content`, and `source_check`. Stored web content stays unavailable in the read-only profile. In the network profile, local read-only tools default to compression while the web tools default to uncompressed output; `compress` explicitly overrides either default.

1. **Rooted File Access:** File operations use a workspace `os.Root`; traversal attempts and special-file reads are blocked. Recursive tools never follow directory symlinks.
2. **Sensitive Blocklist:** Direct access to `.git`, `.ssh`, `.aws`, `.env`, and `.gnupg` is always denied.
3. **Mutation Preconditions:** Existing targets require `if_checksum`; creation requires `if_absent:true`. Cross-process locks cover validation, durable snapshot, and atomic replacement.
4. **Shell Modes:** Shell is disabled by default. Sandboxed mode denies network and user configuration; unsafe mode is explicitly unconfined.
5. **Risk Classifier:** `force` overrides only the advisory dangerous-command block; it never enables shell execution or removes confinement.
6. **Launch Policy (opt-in):** A global JSON file at `$JINN_CONFIG_DIR/jinn/launch-policy.json` (or `os.UserConfigDir()/jinn/launch-policy.json`) can declare exact-match `allow`/`ask`/`deny` rules for `run_shell` commands: `{"launchPolicy": [{"command": "npm test", "decision": "allow"}]}`. Commands are matched as opaque strings with no parsing or normalization; `deny` wins over `ask` over `allow`; unmatched commands are `ask`. `deny` blocks even with `force: true`, and `ask`/unmatched block fail-closed (the one-shot protocol has no confirmation UI). There is no workspace-level policy — only the global file is read. Absent file means no policy; malformed files fail engine construction.
6. **Output Caps:** Shell capture uses 1 MiB memory and at most 16 MiB spill before the process group is killed with `resource_limit`.

---

## Integration Example (Python)

```python
import subprocess, json

def call_jinn(tool: str, args: dict):
    req = json.dumps({"tool": tool, "args": args})
    # Run as a subprocess — no daemon or server needed
    proc = subprocess.run(["jinn"], input=req, capture_output=True, text=True)
    return json.loads(proc.stdout)

# Automate a refactor
project = call_jinn("detect_project", {})
if "Go" in project["languages"]:
    call_jinn("run_shell", {"command": "go mod tidy"})
```

For TypeScript, Go, PHP, and shell-script integrations, see [docs/getting-started.md](docs/getting-started.md#integration-patterns).

---

## Contributing

`jinn` prioritizes single-binary distribution and maximum reliability. Run
`just test` before submitting PRs; it is the race-enabled gate for both the
root module and the nested example module.

## License

MIT
