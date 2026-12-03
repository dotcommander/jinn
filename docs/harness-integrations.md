# Harness Integrations

If you run an agent harness — Claude Code, Codex CLI, pi, or your own loop — you already have a tool executor. jinn does not compete with your harness's built-in read/edit/shell tools. It fills the gaps harnesses leave open:

- **Semantic code queries without an MCP server.** [`lsp_query`](tool-reference.md#lsp_query) answers one question or accepts a `queries` array to share startup across up to 20 questions. No daemon or long-lived server entry is required.
- **Risk classification without execution.** `run_shell` with `dry_run: true` classifies a command as `safe`/`caution`/`dangerous` and returns without running it — exactly the signal a permission hook needs.
- **Memory that can expire.** Markdown memory files grow forever. jinn's [`memory`](tool-reference.md#memory) tool is a project-scoped SQLite store with `kind`, `pin`, `expires_in`, and `gc`.
- **A uniform tool layer for the rest of your fleet.** Subagents, cron jobs, and cheap worker models don't inherit your harness's tooling. jinn gives any model that can emit JSON the same sandboxed surface.

Pick your depth:

| Depth | Mechanism | Best for |
| :--- | :--- | :--- |
| One-shot calls | `echo '{...}' \| jinn` from the harness's shell tool | `lsp_query`, `memory`, `project` from inside a session |
| Permission hook | `run_shell` + `dry_run` risk classifier | semantic guard on shell commands |
| MCP broker | `jinn --mcp` → `jinn_route` | tool discovery at minimal context cost |
| Full executor | `--schema` + one subprocess per call | custom loops, subagent fleets, worker models |

## Claude Code

Claude Code's own Read/Edit/Bash already run behind its permission system — you don't need jinn for those. Reach for jinn where the harness has no native equivalent.

### LSP queries from the Bash tool

Finding references with grep is a heuristic; a language server is ground truth. jinn makes it a one-liner Claude can run from the Bash tool, with no MCP server configured:

```bash
echo '{"tool":"lsp_query","args":{"action":"references","path":"internal/jinn/engine.go","symbol":"Dispatch"}}' | jinn
```

The server binary (`gopls`, `rust-analyzer`, `typescript-language-server`, …) is auto-selected from the file extension; if it's missing, the error response includes a `suggestion` with the install command.

To make Claude reach for it on its own, add a note to your project's `CLAUDE.md`:

```markdown
## Semantic code navigation
For find-references, go-to-definition, hover types, and diagnostics, prefer jinn over grep:
echo '{"tool":"lsp_query","args":{"action":"references","path":"<file>","line":N,"character":N}}' | jinn
```

### A risk-aware PreToolUse hook

The hook enables sandboxed shell mode for one dry-run classification. It asks for confirmation when Jinn reports a dangerous command or the classification fails.

```bash
#!/usr/bin/env bash
# ~/.claude/hooks/jinn-risk-guard.sh
set -o pipefail
cmd=$(jq -r '.tool_input.command // empty')
[ -z "$cmd" ] && exit 0

if risk=$(jq -nc --arg cmd "$cmd" '{tool:"run_shell",args:{command:$cmd,dry_run:true}}' |
  jinn --shell-mode=sandboxed | jq -er 'select(.ok == true) | .risk'); then
  case "$risk" in
    safe|caution) exit 0 ;;
    dangerous) reason="Jinn classified this command as dangerous." ;;
    *) reason="Jinn returned an unknown risk level." ;;
  esac
else
  reason="Jinn could not classify this command."
fi
jq -n --arg reason "$reason" '{hookSpecificOutput:{hookEventName:"PreToolUse",permissionDecision:"ask",permissionDecisionReason:$reason}}'
exit 0
```

Register it in `~/.claude/settings.json`:

```json
{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [{ "type": "command", "command": "~/.claude/hooks/jinn-risk-guard.sh" }]
      }
    ]
  }
}
```

### Persistent memory with expiry

Claude Code's memory is markdown the model re-reads every session — it only grows. jinn's `memory` tool gives sessions a store that expires and garbage-collects:

```bash
# Save a fact that self-destructs in 30 days
echo '{"tool":"memory","args":{"action":"save","key":"staging_db","value":"postgres://staging:5432/app","kind":"fact","expires_in":"30d"}}' | jinn

# Recall everything for this project at session start
echo '{"tool":"memory","args":{"action":"list","include_values":true}}' | jinn
```

Scoping is automatic (nearest `.git` ancestor), so the same commands work in every repo.

### MCP discovery broker

If you prefer MCP, `jinn --mcp` uses the MCP 2026-07-28 Go SDK and costs
a compact two-tool surface in context. `jinn_route` recommends jinn tools for a
stated need, deterministically with no LLM or network, and never executes
anything itself. Current clients send stateless requests with protocol metadata
under `_meta`; older initialize-based clients retain routing and structured user
elicitation through a compatibility path. Add to `.mcp.json`:

```json
{
  "mcpServers": {
    "jinn": { "command": "jinn", "args": ["--mcp"] }
  }
}
```

For a bounded read-only inspection surface, use a separate server entry with
`"args": ["--mcp-profile=read-only", "--mcp"]`. That profile adds `jinn_call`
for the canonical read-only tool allowlist and rejects mutation, shell,
`memory`, and `undo` before dispatch. The default entry above remains non-executing, with routing and structured user elicitation only.

#### Codex MCP configuration

Give Codex the compact routing/elicitation surface and preapprove only the
side-effect-free discovery lookup:

```toml
developer_instructions = """
When a user asks you to choose, name, recommend, or use a development capability
or tool, you MUST call the preapproved jinn_route MCP tool before answering or
acting, even if the answer seems obvious. Pass the user's task in need and use
the exact recommendation. For unrelated questions, do not call Jinn.
"""

[mcp_servers.jinn]
command = "jinn"
args = ["--mcp"]
required = true

[mcp_servers.jinn.tools.jinn_route]
approval_mode = "approve"
```

The host-level rule reinforces Jinn's route-first server metadata for cold
prompts. The router adaptively returns one confident match or two close matches
and can include an executable call template.
`jinn_call` is intentionally unavailable on this compatibility path; use the
exact recommendation with Codex's built-in tools or a one-shot Jinn CLI call
instead of widening legacy execution authority. Merge the shown route-first
rule into existing `developer_instructions` rather than replacing other local
guidance.

Run the opt-in provider-backed discoverability gate after changing MCP metadata
or Codex integration behavior. It checks two distinct cold routing choices and
an unrelated negative control. See
[MCP smoke tests](mcp-smoke-test.md#codex-discoverability-smoke-provider-backed).

#### JCode MCP configuration

JCode reads project-local MCP servers from `.jcode/mcp.json`. Configure the
compact routing/elicitation server with the canonical `mcpServers` key:

```json
{
  "mcpServers": {
    "jinn": {
      "command": "jinn",
      "args": ["--mcp"],
      "shared": false
    }
  }
}
```

Add the route-first rule from the Codex example to the project's `AGENTS.md`,
using JCode's external tool name `mcp__jinn__jinn_route`. For a bounded
headless check, expose only that tool:

```bash
JCODE_RUN_AUTO_POKE=0 JCODE_RUN_MCP_WAIT_MS=10000 \
jcode --no-update --no-selfdev --disable-base-tools \
  --tools mcp__jinn__jinn_route --disabled-tools "" \
  --provider "$JCODE_PROVIDER" --model "$JCODE_MODEL" \
  run --ndjson "Choose the safest capability for previewing a symbol rename."
```

JCode merges project-local and global MCP configuration. A project entry named
`jinn` overrides a same-named global entry; the exact tool allowlist keeps other
servers and built-in tools out of the model-visible surface. Headless runs
persist normal JCode sessions and may refresh the MCP schema cache.

The opt-in provider-backed JCode gate creates this project configuration only
inside a temporary directory and verifies two cold routing choices plus an
unrelated negative control. See
[MCP smoke tests](mcp-smoke-test.md#jcode-discoverability-smoke-provider-backed).

For public-web work, use a distinct network-profile server entry. It still has the compact MCP tools plus `jinn_call`; `jinn_call` permits only the local read-only allowlist plus `web` with `action:"fetch"`, `"search"`, `"content"`, or `"check"`; it never permits shell or mutation.

These web requests leave the machine and may consume provider quota.

```json
{"mcpServers":{"jinn-network":{"command":"jinn","args":["--mcp-profile=network","--mcp"]}}}
```

### MCP Streamable HTTP

Use the opt-in HTTP broker when the harness expects a URL rather than a stdio
command:

```bash
jinn --mcp-http
# http://127.0.0.1:8788/mcp
```

The default HTTP profile provides routing and structured user elicitation. Add
`--mcp-profile=read-only` for guarded read-only execution. Send one JSON-RPC
request per POST with `Accept: application/json, text/event-stream`,
`Content-Type: application/json`, `MCP-Protocol-Version: 2026-07-28`, and
`Mcp-Method`; `tools/call` also needs a
matching `Mcp-Name`. HTTP is stateless and does not use the stdio legacy
`initialize` compatibility path.

The default bind is loopback. For a non-loopback bind, configure both controls
through the environment, not command-line arguments:

```bash
JINN_MCP_HTTP_TOKEN="$TOKEN" \
JINN_MCP_HTTP_ORIGINS="https://agent.example.com" \
jinn --mcp-profile=read-only --mcp-http 0.0.0.0:8788
```

The client sends `Authorization: Bearer $TOKEN`. Origins are exact HTTP(S)
origins, and invalid or missing auth returns HTTP 401 before MCP dispatch.
Use a non-loopback bind only on a trusted network or behind a TLS-terminating
proxy or tunnel: bearer tokens authenticate requests but do not encrypt them.

## Codex CLI

Two natural fits:

**`apply_patch` speaks Codex's native format.** Patches wrapped in `*** Begin Patch … *** End Patch` are validated first, applied with per-file atomic writes, and previewable with `dry_run: true`. That lets you replay or validate Codex-generated patches outside the harness — in CI, in review tooling, or when a different agent applies a Codex model's output:

```bash
jq -n --rawfile p change.patch '{tool:"apply_patch",args:{patch:$p,dry_run:true}}' | jinn
```

**MCP discovery** via `~/.codex/config.toml`:

```toml
[mcp_servers.jinn]
command = "jinn"
args = ["--mcp"]
```

## pi and custom agent loops

This is the deep integration: jinn as the entire tool layer, so your loop stays thin.

- `jinn --schema` emits OpenAI-compatible function-calling definitions — feed them to any provider verbatim.
- One subprocess per call means no daemon lifecycle, no connection state, no cleanup in your loop.
- The envelope is uniform: on failure you get `error_code` plus a one-sentence `suggestion` — pipe the suggestion straight back to the model for self-repair instead of writing retry heuristics.
- Rooted path confinement, checksum preconditions, cross-process locks, atomic writes, and `undo` snapshots come free; your loop never needs to implement "don't let the model write to `.ssh`".

A minimal loop is just: model emits a tool call → serialize to jinn's request shape → spawn `jinn` → return the response to the model. Working subprocess wrappers for Python, TypeScript/Bun, Go, PHP, and shell live in [getting-started.md](getting-started.md#integration-patterns).

## What's Next

- [Tool Reference](tool-reference.md) — every tool with full parameter tables and examples
- [Security](security.md) — rooted confinement, mutation preconditions, shell modes, and the risk classifier
