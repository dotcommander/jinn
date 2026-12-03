# Changelog

All notable changes to jinn will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and jinn adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.20.0] - 2026-12-03

- The catalog now has 20 tools. Batch reads use `read_file`, batch symbol queries use `lsp_query`, and project and web operations use `project` and `web` with an `action`.
- Read several line ranges at once, then replace or copy the exact selection. Jinn checks that the files still match what you read.
- Find relevant code with `project` orientation, pass results between `run_plan` steps, and use `change_proposal` to check edits in an isolated workspace before applying them.

## [0.19.0] - 2026-12-03

### Added

- Search reports which SearXNG engines failed on a zero-hit attempt. Diagnostics remain available after fallback, in batched results, and in saved snapshots.

### Fixed

- Web fetch applies one timeout across retries, browser rendering, and reader fallbacks.
- Automatic rendering keeps usable static content when rendered extraction is empty or shows a suspected challenge.

## [0.18.0] - 2026-12-02

### Added

- `web_fetch` and `web_search` can save local snapshots. Use `web_content` to read stored results without refetching, and `source_check` to find lexical evidence in URLs or document snapshots.
- `web_search` supports Tavily, bounded query batches, explicit provider selection, fallback categories, and extractive summaries with citations. See the [web migration guide](docs/web-migration.md) for configuration changes.
- `multi_read` can return SHA-256 checksums and image blocks. A matching per-file checksum skips unchanged content.
- Plain CLI stdio supports correlated `multi_edit` receipts and exact, cooperative restore requests. Receipts distinguish completed, uncertain, and reserved attempts.

### Changed

- Improved the browser inspector's tool selection, sample arguments, and request handling.
- Partial batch errors distinguish committed, uncertain, and unstarted writes so callers can reconcile before retrying.

## [0.17.2] - 2026-11-07

### Changed

- Restructure `jinn --help` output into Commands, Modes and flags, Environment, and Examples sections; clarify that running with no arguments on a terminal prints help. No behavior changes.

## [0.17.1] - 2026-11-07

### Removed

- Remove agent artifacts from public docs: `docs/specs/` PRDs, `docs/similar.md`, and `docs/gsi-strengths-port.md`; add gitignore guards so agent artifacts stay local (`.work/`). No behavior changes.

## [0.17.0] - 2026-11-07

### Changed

- Efficiency: skip SHA-256 in `read_file` when no checksum is requested; allocation-free segment pruning and fast root-relative paths in directory walks; `splitLines`-free counting in shell-output compression; single-parse `search_rows` ranking.
- Efficiency (Astra S1–S5): discard intermediate HTTP retry bodies instead of retaining them; single marshal for generic MCP log enrichment; decode `jsonPath` input once per plan node; read `package.json` once per `detect_project`; drop zero-match regex revalidation.
- Efficiency (deferred items): group LSP batch queries by file (one `didOpen` per file) and run distinct server groups concurrently; incremental plan-transcript budget accounting; parallel `mcp doctor --all` checks; reuse the Chrome allocator across renders with per-render isolated browser contexts.
- Clearer `read_file` errors for truncated (`…`) and temp/spill paths: explain that the path is not a real workspace path and how to recover, instead of a bare file-not-found.

## [0.16.1] - 2026-11-05

### Changed

- Rename audit/investigation-named test files and functions to behavior-based
  names across `cmd/jinn`, `internal/jinn`, `internal/mcpbatch`, and
  `internal/webfetch`; no test behavior changes.
- Remove private workspace references from public docs: drop the personal
  paths at the end of `AGENTS.md`, the personal email from `SECURITY.md`,
  the local lint-rule source from `.golangci.yml`, and the `dc-jinn`
  extension references from the pi-go-tool-bridge example.
- Drop a deferred-work TODO from the shell-output compressor.

## [0.16.0] - 2026-11-05

### Added

- Return `{"unchanged":true}` from image reads when `if_checksum` matches the
  computed checksum, without re-decoding the image.

### Changed

- Cache the lean prompt-facing schema per shell mode within each process and
  reuse parsed schema tools across routing calls, avoiding repeated
  parse/transform of the embedded schema.
- Precompile plan match/numeric condition regexes during validation and reuse
  them during per-operation evaluation instead of recompiling per op.
- Report `lines` from `stat_file` only for complete samples; partial samples
  expose `sample_lines` with `sample_complete=false`.
- Revalidate web-fetch cache hits against the current redirect and
  private-network policy so a permissive earlier policy cannot serve a
  now-unsafe final URL.
- Classify `git diff`, `git show`, and `git log` with `--output` as caution
  risk since they write diff output to a file.
- Fall back to JSON signatures for composed tool schemas.
- Refresh browser, extraction, MCP, SQLite, and Go support dependencies and
  their transitive dependency graph.
- Remove a double schema build on the first disabled-mode schema call and a
  redundant feature-slice copy in tool descriptor lookup.

### Fixed

- Keep MCP explorer projection, registry, and snapshot storage consistent with
  the current wire contracts, covered by new remediation and parity tests.

## [0.15.2] - 2026-11-01

### Changed

- Refresh existing browser, extraction, MCP, tokenizer, SQLite, and Go support
  dependencies and their transitive dependency graph.
- Adapt browser rendering to chromedp's typed commands, actions, and event
  streams while retaining request interception and resource-budget checks.

## [0.15.1] - 2026-10-31

### Changed

- Reduce file-read memory use by retaining requested windows and streaming
  remainder files while preserving checksums, continuation metadata, and output.
- Avoid unnecessary file metadata lookups for nonmatching search candidates.
- Reuse compiled MCP schemas within each batch and canonical manifest bytes
  during snapshot creation without weakening validation or drift checks.
- Retain fresh web-cache entries using bounded metadata probes instead of
  decoding complete cached documents during cleanup.

### Tests

- Add output, checksum, and spill-parity regressions plus bounded local
  before/after benchmarks for the optimized paths.

## [0.15.0] - 2026-10-28

### Added

- Add a shared structured-questionnaire contract with stable option values,
  recommended-choice defaults, validation, custom text, multi-select answers,
  cancellation, and structured results.
- Add `jinn ask` for terminal questionnaires, `jinn ask --validate` for
  non-interactive contract validation, and MCP `ask_user_question` support via
  2026-07-28 form elicitation.

### Changed

- Harden inspector request validation and shutdown, improve Windows adapters,
  and distinguish MCP call timeouts from cancellation.
- Support byte-offset continuation for oversized web-fetch lines and align
  static and rendered HTTP error handling.

### Fixed

- Correct file-edit previews, fuzzy edit overlap checks, patch handling, and
  scoped plan history and recovery behavior.
- Improve LSP rename previews, identifier resolution, and file URI handling;
  correct shell classification and cache cleanup.

## [0.14.1] - 2026-08-29

### Fixed

- Allow reading registered shell spill files in `multi_read`.

## [0.13.1] - 2026-08-12

### Added

- Add an opt-in provider-backed Codex discoverability smoke covering cold
  routing for two distinct tasks and an unrelated negative control.
- Add an equivalent opt-in JCode discoverability smoke with a temporary
  project configuration, exact MCP tool allowlist, NDJSON lifecycle checks,
  and per-case token usage.

### Changed

- Isolate the Codex and JCode discoverability checks in the same minimal project
  context and report comparable normalized usage counters without inventing a
  provider-request split.
- Make the Codex discoverability gate replace its general built-in prompt with
  the shared minimal instruction file, suppress discovered skill instructions,
  and cap route recommendations at one for leaner provider input.
- Make current and legacy MCP metadata require `jinn_route` before an agent
  names, selects, recommends, or uses a development capability, while preserving
  the compact route-only default surface.
- Document Codex's route-only MCP profile and per-tool approval configuration so
  the side-effect-free route lookup works in non-interactive sessions without
  widening legacy execution authority, including the host-level route-first
  instruction needed by cold Codex prompts.

### Fixed

- Ignore the known `intent` and `accept_large_output` controls injected by
  agent hosts at current and legacy MCP boundaries while retaining strict
  rejection of other unknown tool arguments.

## [0.13.0] - 2026-08-11

### Added

- Merge the Webfetch core as internal `web_fetch` and `web_search` tools with
  URL and redirect protections, Brave/Exa search, Jina/Defuddle/rendering,
  caching, coded errors, a `jinn web` CLI, and a bounded network MCP profile.
- Add `jinn mcp list|inspect|call`, public 60-second MCP list-cache metadata,
  panic containment, stream-safe HTTP limits, and optional redacted capped MCP
  JSONL logging.
- Add an opt-in `--mcp-profile=read-only` surface with `jinn_call` for the
  canonical read-only tool allowlist; mutation-capable tools and shell
  execution are rejected before dispatch while the default profile stays
  route-only.
- Add an opt-in stateless MCP Streamable HTTP broker at `POST /mcp`, defaulting
  to loopback `127.0.0.1:8788` and reusing the route-only and read-only profiles.
  Non-loopback binds require environment-only bearer auth and exact origin
  controls; stdio behavior and legacy compatibility remain unchanged.

### Changed

- Extend the real MCP smoke tests across discovery, legacy compatibility,
  read-only and network profiles, the local explorer, HTTP headers, auth,
  origin rejection, profile boundaries, and graceful shutdown.

### Fixed

- Align MCP argument decoding and numeric validation with the published schemas,
  including unknown-field rejection and explicit bounds.
- Harden shell risk detection across wrapped commands, interpreter stdin and
  inline-code modes, output-directory flags, and normalized device paths.
- Share depth, dangerous-mutation authority, and a 256-operation budget across
  nested `run_plan` calls instead of letting child plans reset outer limits.
- Harden MCP transport boundaries with profile-specific legacy handling, exact
  origin allowlists, bounded requests, and required protocol headers.

## [0.12.0] - 2026-08-04

### Changed

- Disable shell execution by default and add explicit sandboxed and unsafe
  modes; discovery reports 18 or 19 tools accordingly.
- Enforce strict, bounded single-request JSON and closed per-tool arguments.
- Root file I/O in the workspace, require mutation preconditions, serialize
  concurrent writers, and make undo snapshots fail closed and durable.
- Return single-document structured collection results with exactness metadata,
  and replace external `find_files` backends with a bounded native walker.
- Stream `read_file` checksum and line construction without a whole-file split,
  and bound `diff_files` with linear-space comparison and an operation budget.

- Upgrade `jinn --mcp` to `github.com/voocel/mcp-sdk-go` and MCP 2026-07-28
  stateless stdio requests while retaining the single recommendation-only
  `jinn_route` surface that prevents tool-schema context bloat.
- Add explicit JSON Schema 2020-12 input/output contracts, including `$defs` and
  `$ref` output reuse, plus structured tool results.
- Keep a compatibility path for existing initialize-based MCP clients during
  migration.

## [0.11.4] - 2026-07-16

### Fixed

- `just install` now targets the configured `GOBIN`, falling back to
  `GOPATH/bin` when `GOBIN` is unset.
- Go LSP diagnostics now inherit the configured persistent Go build cache
  instead of creating a temporary cache under `/tmp`.

## [0.11.3] - 2026-07-14

### Fixed

- `jinn_route` now classifies `run_plan` conservatively as mutation-capable and
  excludes it when `include_mutating:false`.
- Discovery and routing now fail closed on registry/schema parity errors, and
  dispatch distinguishes registered-but-unhandled tools from unknown input.

### Changed

- Consolidate registered tool names, discovery features, and route-risk
  classification in one internal catalog with defensive-copy semantics.
- `just test` now runs the race-enabled root suite and the nested
  `examples/pi-go-tool-bridge/bin` module.

### Documentation

- Correct the public `go install` path to target `cmd/jinn`.
- Clarify that the single binary embeds pure-Go SQLite rather than claiming a
  standard-library-only implementation.
- Bring the architecture map and MCP mutation-risk reference in sync with the
  live 19-tool surface.

## [0.11.2] - 2026-07-03

### Fixed

- `lsp_query`: position actions (`definition`, `references`, `hover`, `rename`)
  now accept a `symbol` without a `line` — jinn resolves the symbol's
  declaration position from the file's document symbols, and returns a clear
  error when the name matches zero or multiple declarations instead of failing
  with `'line' is required`.

## [0.11.1] - 2026-07-03

### Changed

- Bump `modernc.org/sqlite` to v1.53.0, pulling in updated `libc`, `x/sys`, and
  `go-isatty` transitive dependencies.

### Documentation

- Correct the advertised tool count to 19 in the README and tool reference.
- Document `run_plan` and `diff_files` in the tool reference, and add `run_plan`
  to the README toolset table.
- Repair the CHANGELOG version-comparison links: add the missing `0.11.0`,
  `0.10.0`, and `0.9.2` entries and point `[Unreleased]` at the latest tag.

## [0.11.0] - 2026-07-02

### Added

- `run_plan` tool: condition-gated plan tree execution — a deterministic
  in-process walk of a `PlanTree` connected by first-match-wins conditional
  edges (`exitCode`, `fileExists`, `jsonPath`, `numeric`, `match`, `always`).
  Phase 1 nodes are read-only (safe shell + allowlisted tools only); Phase 2
  `mutates: true` nodes risk-gate mutations (`caution` runs automatically,
  `dangerous` requires both plan- and node-level `force`). Completed runs
  fire-and-forget a stats row to `~/.config/jinn/stats/run_plan.jsonl`.
- `if_checksum` precondition on `write_file`/`edit_file`: rejects a stale
  overwrite when the file changed since the checksum was read, returning
  `error_code: "stale_file"` so the caller can re-read and retry.
- Cross-process `flock` guard for the history/spill registry read-modify-write,
  replacing an in-process mutex that missed races between concurrent `jinn`
  shells.
- Double-encoded args in the request envelope are now coerced automatically.

### Fixed

- `search_replace`/`multi_edit`/`apply_patch` partial-apply errors enumerate
  already-written files with undo ids so a mid-batch failure can be recovered
  without reapplying successful writes.
- Risk classifier treats `[[ ]]` and `(( ))` comparisons as non-redirection.
- `TestRouteToolsCorpus` paraphrase routing for `search_files`.
- Same-mtime-tick file modifications are now detected by size in the tracker.
- Pre-redesign memory tables are additively migrated (missing columns added)
  and rebuilt without losing existing rows.

### Documentation

- `if_checksum` precondition and partial-apply error shape documented in
  AGENTS.md.
- Memory DB path corrected to `os.UserConfigDir` (macOS Library path).
- `find` exit-code doc corrected — a nonzero exit is always an error.
- README first-use guide improved.

## [0.10.0] - 2026-06-23

### Added

- `jinn_route` (MCP): routing corpus and intent rules covering tools that were
  previously unrouted, so a natural-language "need" maps to the right existing
  tools.
- Inspector web UI (`--inspect`): a jinn-themed interface for browsing the
  available tools and the live schema.

### Fixed

- Unify the binary-detection window to 8192 bytes on the read path for
  consistent file classification.

### Documentation

- Harness integration guide (Claude Code, Codex, and custom agent loops) and a
  pi-extension bridge example.

## [0.9.2] - 2026-06-04

### Removed

- `checksum_tree` tool: low-value for coding agents; `git` and
  `list_dir` (`changed_since`) cover its use cases.
- `related_context` tool and its `config.json` (`related_context.paths`)
  support: value was gated on a local KB/skills corpus that most callers
  lack. The request envelope `client` field is now inert.

### Changed

- Internal refactor pass: split files exceeding the 300-line tripwire (edit,
  `multi_edit`, `read`, `search`, `search_replace`, `lsp`, `compress`, `patch`,
  `output`) and decomposed high-cognitive-complexity functions; consolidated
  duplicate detection/edit/read helpers.

### Fixed

- Escape regex metacharacters in `globToRegex`.
- Make `lspClient.stop` idempotent via `sync.Once`.
- Validate blob paths stay within the history store before reading.
- Harden the LSP client against hostile or buggy language servers.
- Set structured error `Code` on symlink-outside-sandbox and path/LSP/undo
  errors.

## [0.9.1] - 2026-05-30

### Fixed

- Block symlink escape writes when the path crosses a symlink before a missing
  child directory.
- Preserve the actual `run_shell` response tail and full spill file for output
  larger than the in-memory capture limit.
- Initialize LSP sessions with explicit workspace folders so `gopls`
  diagnostics load the full package context.
- Include `risk` and `classification` metadata on `run_shell` dry-run
  responses.

## [0.9.0] - 2026-05-29

### Changed

- Migrate the `memory` tool from a single flat `memory.json` file to a
  per-project scoped SQLite store (WAL mode, `0700` directory permissions),
  enabling safe cross-process concurrent access.
- Memories are now namespaced by scope: omit `scope` to target the current
  project (resolved by walking up to the nearest `.git` ancestor, falling back
  to the working directory), or pass `scope: "global"` for cross-project
  memories.

### Added

- Optional `scope` parameter on `memory` actions.
- Automatic one-time migration of legacy `memory.json` entries into the
  reserved `global` scope on first run.

### Removed

- The 1 MiB total-store cap on the `memory` tool (no longer needed with the
  SQLite-backed store).

## [0.8.14] - 2026-05-29

### Fixed

- Preserve cancellation semantics for subprocess-backed `search_files`,
  `find_files`, and `search_replace` glob expansion.
- Distinguish stalled `find_files` walks from empty no-match results.
- Reject blank `run_shell` commands with a structured invalid-args error.
- Ignore Justfile assignment lines when detecting `just build`, `just test`,
  and `just lint` recipes.

### Changed

- Derive `list_tools` names from the embedded schema to avoid drift.
- Move the OpenAI tool schema into embedded `schema.json`.
- Prefer committed Justfile recipes during project detection.

### Documentation

- Sync README, getting-started, tool reference, and architecture docs to the
  current 20-tool surface.

### Removed

- Remove the obsolete demo module and keep `CLAUDE.md` local-only.

## [0.8.9] - 2026-05-15

### Added

- `related_context`: rank local KB, skills, agents, commands, and configured
  context paths for a prompt or tool failure.
- Request envelope `client` field so callers can declare `claude`, `codex`, or
  `pi` and receive only the matching client-specific skill context.

### Changed

- Store `related_context` indexes in per-client cache files to avoid rebuild
  churn when multiple clients use jinn on the same machine.

## [0.8.8] - 2026-05-15

### Fixed

- `apply_patch`: reject `*** Add File:` when the target already exists, including dry runs.
- `search_replace`: expand documented glob targets in `files`.
- `read_file`, `multi_read`: treat empty text files as successful empty reads.

### Documentation

- Document validate-first/per-file atomic write semantics for batch mutation tools.
- Update README and tool reference coverage for the current 19-tool schema.

### Added

- `read_file`: `truncate` parameter — strategy when windowed output exceeds the line limit: `head` (default, paginate with `start_line`), `tail` (keep last N, useful for logs), `middle` (keep both ends, elide center), `none` (defer to byte cap only)
- `read_file`: `line_numbers` parameter — set `false` to receive raw content without line-number prefixes (default: `true`)
- `read_file`: content-based MIME detection via `http.DetectContentType` — images without a recognized extension (e.g., a PNG renamed to no extension) are now correctly identified and returned as base64 content blocks
- `read_file`: uniform truncation hint — `[Showing lines X-Y of Z. Use start_line=N to continue. Remainder saved to <path>.]` — remainder written to an XDG cache temp file for seamless continuation
- `run_shell`: native process-group kill via `Setpgid: true` + `syscall.Kill(-pgid, SIGKILL)` — background children spawned by the command are killed on timeout; no external `timeout` binary required
- `edit_file`, `multi_edit`: empty `old_text` guard — returns an error with a suggestion rather than silently matching the empty string everywhere
- `edit_file`, `multi_edit`: no-op edit guard — returns an error when `old_text` and `new_text` are equivalent (including after fuzzy normalization)
- `multi_edit`: overlap detection — edits targeting overlapping byte ranges in the same file are caught in the validation phase; error names the conflicting edit indices
- `search_files`: `literal` flag — treats `pattern` as a fixed string rather than a regex (passes `-F` to grep / `--fixed-strings` to rg)
- `list_dir`: directories now suffixed with `/` in the `entries` array to distinguish them from files
- `security.resolvePath`: `~` and `~/` prefix expansion — paths beginning with `~` resolve to the user home directory before sandbox boundary checks

## [0.3.2] - 2026-04-18

### Added
- LICENSE (MIT), CHANGELOG.md, expanded `.gitignore` for public release
- `docs/architecture.yaml` — repoflow-rendered architecture diagram source

## [0.3.1] - 2026-04-10

### Fixed

- Detect TTY and print help instead of blocking on stdin
- Whitelist shell subprocess environment variables to prevent leaking secrets

## [0.3.0] - 2026-04-08

### Fixed

- Call fsync before rename to ensure atomic writes survive crashes
- Preserve original file permissions on write
- Prefer `rg` over `grep` for `search_files` when available

## [0.2.0] - 2026-04-08

### Added

- `list_tools` endpoint and structured error semantics
- Symlink-safe work directory initialization

### Fixed

- Resolve symlinks before boundary check to prevent path traversal via symlinks

## [0.1.0] - 2026-04-08

### Added

- Initial release: sandboxed tool executor for AI coding agents
- 8 tools: `run_shell`, `read_file`, `write_file`, `edit_file`, `multi_edit`, `search_files`, `stat_file`, `list_dir`
- Path confinement with symlink escape detection and sensitive path blocking (`.git/`, `.ssh/`, `.aws/`, `.gnupg/`, `.env*`)
- Text normalization: BOM stripping, CRLF handling, fuzzy matching for edit operations
- Output pipeline: repeated line collapse, bounded writer (1 MB cap), truncation
- Atomic writes with TOCTOU protection (temp file + rename)
- Zero dependencies — stdlib only, single binary
- OpenAI function calling compatible JSON-over-stdin/stdout protocol
- `--schema` flag to emit tool definitions
- `--version` flag with ldflags and VCS fallback

[Unreleased]: https://github.com/dotcommander/jinn/compare/v0.20.0...HEAD
[0.20.0]: https://github.com/dotcommander/jinn/compare/v0.19.0...v0.20.0
[0.17.2]: https://github.com/dotcommander/jinn/compare/v0.17.1...v0.17.2
[0.17.1]: https://github.com/dotcommander/jinn/compare/v0.17.0...v0.17.1
[0.17.0]: https://github.com/dotcommander/jinn/compare/v0.16.1...v0.17.0
[0.16.0]: https://github.com/dotcommander/jinn/compare/v0.15.2...v0.16.0
[0.15.2]: https://github.com/dotcommander/jinn/compare/v0.15.1...v0.15.2
[0.15.1]: https://github.com/dotcommander/jinn/compare/v0.15.0...v0.15.1
[0.15.0]: https://github.com/dotcommander/jinn/compare/v0.14.1...v0.15.0
[0.14.1]: https://github.com/dotcommander/jinn/compare/v0.14.0...v0.14.1
[0.13.1]: https://github.com/dotcommander/jinn/compare/v0.13.0...v0.13.1
[0.13.0]: https://github.com/dotcommander/jinn/compare/v0.12.0...v0.13.0
[0.12.0]: https://github.com/dotcommander/jinn/compare/v0.11.4...v0.12.0
[0.11.4]: https://github.com/dotcommander/jinn/compare/v0.11.3...v0.11.4
[0.11.3]: https://github.com/dotcommander/jinn/compare/v0.11.2...v0.11.3
[0.11.2]: https://github.com/dotcommander/jinn/compare/v0.11.1...v0.11.2
[0.11.1]: https://github.com/dotcommander/jinn/compare/v0.11.0...v0.11.1
[0.11.0]: https://github.com/dotcommander/jinn/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/dotcommander/jinn/compare/v0.9.2...v0.10.0
[0.9.2]: https://github.com/dotcommander/jinn/compare/v0.9.1...v0.9.2
[0.9.1]: https://github.com/dotcommander/jinn/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/dotcommander/jinn/compare/v0.8.14...v0.9.0
[0.8.14]: https://github.com/dotcommander/jinn/compare/v0.8.13...v0.8.14
[0.8.9]: https://github.com/dotcommander/jinn/compare/v0.8.8...v0.8.9
[0.8.8]: https://github.com/dotcommander/jinn/compare/v0.8.7...v0.8.8
[0.3.2]: https://github.com/dotcommander/jinn/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/dotcommander/jinn/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/dotcommander/jinn/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/dotcommander/jinn/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/dotcommander/jinn/releases/tag/v0.1.0
