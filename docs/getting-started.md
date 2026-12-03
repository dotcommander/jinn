# Getting started

This walkthrough uses the one-shot CLI. You’ll read two identical lines, change just the second one, and undo the edit. Each command starts a new Jinn process in the same workspace.

## Installation

Follow the [install instructions](../README.md#install) and run `jinn --version`. The editing examples use a POSIX-style shell and `jq` to pass JSON objects between processes. To check whether your binary supports span edits, look for `target_ref` in the `edit_file` definition from `jinn --schema`.

## Your first tool call

Create a temporary workspace for this session. Keep the same shell open through the undo step.

```sh
demo=$(mktemp -d)
cd "$demo"
export JINN_CONFIG_DIR="$demo/.jinn-demo"
printf 'service alpha\nmode=dev\nservice beta\nmode=dev\n' > services.conf
printf '%s\n' '{"tool":"read_file","args":{"path":"services.conf"}}' | jinn
```

The response has `ok: true` and a numbered listing in `result`. The two `mode=dev` settings are on lines 2 and 4. Paths resolve from the directory where you launch Jinn.

## Read several files and keep partial results

In the same workspace, request one existing file and one missing file. An individual failure appears alongside the successful reads.

```sh
printf '%s\n' '{"tool":"read_file","args":{"files":[{"path":"services.conf"},{"path":"missing.conf"}]}}' |
  jinn | jq -e 'if .ok then (.result | fromjson | {read: (.files | keys), missing: .errors["missing.conf"]}) else error(.error) end'
```

The `read` list contains `services.conf`. The `missing` object explains why the other read failed. A caller can keep the successful content and decide how to handle each missing path.

## Edit the second of two identical lines

Request both settings and keep their references. Line numbers start at 1. Request indexes start at 0, so index 1 identifies the second setting.

```sh
readback=$(printf '%s\n' '{"tool":"read_file","args":{"path":"services.conf","ranges":[{"start_line":2,"end_line":2},{"start_line":4,"end_line":4}],"include_span_refs":true}}' | jinn)
printf '%s\n' "$readback" | jq '.meta.excerpts[] | {start_line, text}'
target=$(printf '%s\n' "$readback" | jq -ce '.meta.span_refs[] | select(.request_index == 1)')
```

Pass the reference back intact. It carries the path, checksum, and byte offsets. The selected line includes its terminating newline, so the replacement includes one too.

```sh
edit=$(jq -nc --argjson ref "$target" '{tool:"edit_file",args:{target_ref:$ref,new_text:"mode=prod\n"}}')
printf '%s\n' "$edit" | jq '.args.dry_run = true' | jinn | jq -r '.result'
```

The preview shows `mode=dev` changing to `mode=prod` under `service beta`. Apply the same request and save the undo ID.

```sh
applied=$(printf '%s\n' "$edit" | jinn)
undo_id=$(printf '%s\n' "$applied" | jq -er '.meta.undo_id')
cat services.conf
```

The first service still has `mode=dev`. The second now has `mode=prod`. To undo this change, read the current checksum and restore the saved snapshot.

```sh
current=$(printf '%s\n' '{"tool":"read_file","args":{"path":"services.conf","include_checksum":true}}' | jinn | jq -er '.meta.sha256')
jq -nc --arg id "$undo_id" --arg sha "$current" '{tool:"undo",args:{action:"restore",id:$id,if_checksum:$sha}}' | jinn
cat services.conf
```

Both services now have `mode=dev` again. To copy a block between files, pass a source reference as the replacement and choose its placement. [Copy a span with edit_file](tool-reference.md#edit_file)

## Handle a changed file or a partial read

| What the caller receives | What to do |
| --- | --- |
| `error_code: "stale_file"` on a span edit | Read the affected window again, inspect the new text, and decide whether the edit still applies. A change anywhere in the source or destination can invalidate its reference. |
| `meta.next_call` on a ranged read | Run the supplied continuation. Its byte offset can resume inside a long line. Only fully displayed selections on a page receive references. |
| A batch with successful reads and errors | Decode the JSON string in `result`. Use the successful entries and inspect `errors` by path. |

A follow-up descriptor uses `arguments`. The one-shot CLI accepts `args`. If `response.json` contains a continuation or a stale span error, this command runs its suggested read.

```sh
jq -ec '.meta.next_call | select(.tool == "read_file") | {tool, args: .arguments}' response.json | jinn
```

## The protocol

Send one JSON object with `tool` and `args` on stdin. Jinn writes one JSON envelope on stdout. Read `ok` first. Successful reads can carry text in `result`, ranged excerpts in `meta.excerpts`, or image blocks in `content`. On failure, inspect `error_code`, `error`, and `suggestion`. The CLI accepts a single request of up to 16 MiB. [Response envelope](tool-reference.md#response-envelope)

## Integration Patterns

### Shell Script

```bash
result=$(printf '%s\n' '{"tool":"read_file","args":{"path":"go.mod"}}' | jinn)
ok=$(printf '%s\n' "$result" | jq -r '.ok')
if [ "$ok" = "true" ]; then
  printf '%s\n' "$result" | jq -r '.result'
else
  echo "failed: $(printf '%s\n' "$result" | jq -r '.error')"
fi
```

### Python subprocess

```python
import json, subprocess

def jinn(tool: str, args: dict) -> dict:
    req = json.dumps({"tool": tool, "args": args})
    proc = subprocess.run(
        ["jinn"],
        input=req,
        capture_output=True,
        text=True,
        timeout=60,
    )
    return json.loads(proc.stdout)

# Read a file
resp = jinn("read_file", {"path": "go.mod"})
if resp["ok"]:
    print(resp["result"])
else:
    print(f"error: {resp['error']}")
```

### TypeScript (Bun)

```typescript
async function jinn(tool: string, args: Record<string, unknown>) {
  const proc = Bun.spawn(["jinn"], {
    stdin: new TextEncoder().encode(JSON.stringify({ tool, args })),
    stdout: "pipe",
  });
  return JSON.parse(await new Response(proc.stdout).text());
}

const resp = await jinn("read_file", { path: "go.mod" });
console.log(resp.ok ? resp.result : `error: ${resp.error}`);
```

### Go

```go
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
)

func jinn(tool string, args map[string]any) (map[string]any, error) {
	req, err := json.Marshal(map[string]any{"tool": tool, "args": args})
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("jinn")
	cmd.Stdin = bytes.NewReader(req)
	out, err := cmd.Output()
	if err != nil && len(out) == 0 {
		return nil, err
	}
	var resp map[string]any
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, err
	}
	return resp, nil
}

func main() {
	resp, err := jinn("read_file", map[string]any{"path": "go.mod"})
	if err != nil {
		panic(err)
	}
	if resp["ok"] == true {
		fmt.Println(resp["result"])
	} else {
		fmt.Println(resp["error"])
	}
}
```

### PHP

```php
<?php
function jinn(string $tool, array $args): array {
    $req = json_encode(['tool' => $tool, 'args' => $args]);
    $proc = proc_open('jinn', [
        0 => ['pipe', 'r'],
        1 => ['pipe', 'w'],
    ], $pipes);
    fwrite($pipes[0], $req);
    fclose($pipes[0]);
    $out = stream_get_contents($pipes[1]);
    fclose($pipes[1]);
    proc_close($proc);
    return json_decode($out, true);
}

$resp = jinn('read_file', ['path' => 'go.mod']);
echo $resp['ok'] ? $resp['result'] : "error: {$resp['error']}";
```

### Shell Loop (Sequential)

```bash
while IFS= read -r line; do
  printf '%s\n' "$line" | jinn
done < requests.jsonl
```

Each line in `requests.jsonl` is a complete JSON request object. jinn processes them one at a time.

## Flags

| Flag | Description |
|------|-------------|
| `--schema` | Print all tool definitions as JSON and exit |
| `--inspect [addr]` | Start the local browser inspector UI. Defaults to `127.0.0.1:8787` |
| `--mcp` | Start the MCP 2026-07-28 stdio broker with compact routing and structured user elicitation |
| `--mcp-http [addr]` | Start the stateless MCP 2026-07-28 Streamable HTTP broker at `/mcp`. Defaults to `127.0.0.1:8788` |
| `--mcp-profile=discover\|read-only\|network` | Select the MCP profile. `read-only` adds guarded local inspection; `network` adds guarded web execution. Requires `--mcp` or `--mcp-http` |
| `JINN_MCP_HTTP_TOKEN` | Optional loopback bearer token, required for non-loopback HTTP binds |
| `JINN_MCP_HTTP_ORIGINS` | Exact comma-separated HTTP(S) origins, required for non-loopback HTTP binds |
| `--version` | Print the version and exit |
| `--help`, `-h` | Print usage information and exit |

## Where to go next

- [Harness integrations](harness-integrations.md) includes configuration for MCP over stdio and Streamable HTTP.
- [Tool reference](tool-reference.md) covers [project memory](tool-reference.md#memory), [language-server queries](tool-reference.md#lsp_query), and [public web tools](tool-reference.md#public-web-tools).
- [Security](security.md) explains workspace paths, write preconditions, and shell modes.
