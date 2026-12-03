# ![Jinn](docs/assets/jinn-logo.webp)

Jinn is a command-line toolbox for coding agents. Run it in a workspace, send a JSON request on stdin, and read the response on stdout. An agent can inspect several files, follow a symbol through a language server, or edit the exact lines it previously read. Each call runs in its own process.

## Install

Install with Go 1.26.4 or later and put your Go binary directory on `PATH`.

```sh
go install github.com/dotcommander/jinn/cmd/jinn@latest
jinn --version
```

To build from this checkout, run `go install ./cmd/jinn` from the repository root.

## First calls

From the Jinn checkout, ask which languages, build tool, and test command the project declares. This inspects the workspace without running the build or tests.

```sh
printf '%s\n' '{"tool":"project","args":{"action":"detect"}}' | jinn
```

Read the start of both the module manifest and the README in one request. The outer response reports whether Jinn handled the request. The JSON string in `result` contains the text and any errors keyed by file path.

```sh
printf '%s\n' '{"tool":"read_file","args":{"files":[{"path":"go.mod","end_line":3},{"path":"README.md","end_line":1}]}}' |
  jinn | jq -e 'if .ok then (.result | fromjson | .files) else error(.error) end'
```

To edit a specific occurrence of repeated text, request line ranges with `include_span_refs: true`. Pass the chosen reference to `edit_file` for a checksum-guarded preview or write. [Try a read, preview, edit, and undo](docs/getting-started.md#edit-the-second-of-two-identical-lines).

## Choose a tool

| Task | Tools |
| --- | --- |
| Find where a feature starts | `project` with `action:"orient"` returns candidate entrypoints, implementation, and tests with file and line citations. `search_files` finds text and `find_files` matches paths. |
| Read code with a bounded response | `read_file` accepts one `path` or a `files` array of up to 20 entries. Each entry can request up to 20 line ranges. Batch results include per-file errors. |
| Follow a symbol | `lsp_query` looks up definitions, references, or diagnostics. A `queries` array shares language-server startup across up to 20 queries. |
| Browse a workspace | `list_dir` lists entries, `stat_file` inspects a file, and `project` with `action:"detect"` reports the stack and build commands. |
| Change files | `write_file` creates or replaces files. `edit_file` edits or copies a selected span. `multi_edit`, `apply_patch`, and `search_replace` handle changes across files. `undo` previews and restores recorded snapshots. |
| Compare or check files | `diff_files` compares two files. `run_shell` runs local commands when an explicit shell mode is enabled. |
| Check a change before applying it | `change_proposal` captures proposed replacements, runs checks in an isolated workspace with sandboxed shell mode, and applies the checked version. |
| Run a repeatable sequence | `run_plan` executes tool steps, passes structured discovery results into reads, and branches on results. `memory` keeps scoped values across invocations. |
| Research a public source | `web` uses `action:"search"` to find URLs, `"fetch"` to read a page, `"content"` to read a saved snapshot, and `"check"` to locate terms in sources. |

The catalog contains 20 tools, with 19 available under the default shell-disabled mode. For machine-readable discovery, pipe `{"tool":"list_tools","args":{}}` to Jinn. Use `jinn --schema` for function definitions or `jinn --inspect` to explore tools in a local browser. [Full tool reference](docs/tool-reference.md)

## Connect an agent

| Entry point | What the agent can do |
| --- | --- |
| One-shot CLI | Run workspace tools from a subprocess. Use this entry point for guarded file changes. |
| `jinn --mcp` | Discover tools with `jinn_route` and ask structured questions through a host that supports elicitation. |
| `jinn --mcp-profile=read-only --mcp` | Discover and call local inspection tools with `jinn_call`. |
| `jinn --mcp-profile=network --mcp` | Call local inspection and public-web tools. Network requests may consume provider quota. |

Shell execution requires an explicit shell mode. File mutations check their preconditions under cross-process locks and record undo snapshots before atomic replacement. [Security model](docs/security.md)

## Documentation

- [Getting started](docs/getting-started.md) covers the JSON protocol, a runnable editing walkthrough, and subprocess examples in Python, Go, TypeScript, PHP, and shell.
- [Harness integrations](docs/harness-integrations.md) covers Claude Code, Codex, JCode, Pi, and MCP configuration.
- [Tool reference](docs/tool-reference.md) documents arguments, response fields, errors, and limits.
- [MCP smoke tests](docs/mcp-smoke-test.md) exercise stdio and Streamable HTTP connections.

## Contributing

Run `just test` before submitting a pull request. It runs race-enabled tests for the root module and the nested example module.

## License

[MIT](LICENSE)
