package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/dotcommander/jinn/internal/jinn"
)

const (
	inspectorMaxBody      = 1 << 20
	inspectorWriteTimeout = 60 * time.Second
	loopbackIPv4          = "127.0.0.1"
	loopbackIPv6          = "::1"
	loopbackHost          = "localhost"
)

func serveInspector(ctx context.Context, addr string, version string, mode jinn.ShellMode) error {
	if err := validateInspectorAddr(addr); err != nil {
		return fail(jinn.Response{
			Error:      err.Error(),
			Suggestion: "use a loopback address such as 127.0.0.1:8787",
			ErrorCode:  "invalid_args",
		})
	}

	wd, err := os.Getwd()
	if err != nil {
		return fail(jinn.Response{Error: fmt.Sprintf("getwd: %s", err)})
	}

	engine, err := jinn.NewWithConfig(wd, jinn.EngineConfig{Version: version, ShellMode: mode, Web: webConfig()})
	if err != nil {
		return fail(jinn.Response{Error: err.Error(), ErrorCode: jinn.ErrCodeInvalidArgs})
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           newInspectorHandler(engine, jinn.ResolveVersion(version)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      inspectorWriteTimeout,
		IdleTimeout:       60 * time.Second,
	}

	listener, err := new(net.ListenConfig).Listen(context.Background(), "tcp", addr)
	if err != nil {
		_ = engine.Close()
		return err
	}
	fmt.Fprintf(os.Stderr, "jinn inspector listening on http://%s\n", addr)
	return serveInspectorServerWithDrain(ctx, srv, listener, 5*time.Second, func() { _ = engine.Close() })
}

func validateInspectorAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid inspector address %q: expected host:port", addr)
	}
	if host != loopbackIPv4 && host != loopbackHost && host != loopbackIPv6 {
		return fmt.Errorf("inspector address must be loopback, got %q", host)
	}
	return nil
}

func newInspectorHandler(engine *jinn.Engine, version string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", inspectorIndex)
	mux.HandleFunc("/api/schema", func(w http.ResponseWriter, r *http.Request) {
		inspectorSchema(w, r, engine.ShellMode())
	})
	mux.HandleFunc("/api/list_tools", inspectorListTools(engine))
	mux.HandleFunc("/api/run", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !inspectorRunAllowed(w, r) {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, inspectorMaxBody)
		defer func() { _ = r.Body.Close() }()

		req, err := jinn.DecodeOneRequest(r.Body, inspectorMaxBody)
		if err != nil {
			writeInspectorJSON(w, http.StatusBadRequest, jinn.Response{
				Error:     fmt.Sprintf("invalid JSON: %s", err),
				ErrorCode: "invalid_json",
			})
			return
		}
		if req.Tool == "" {
			writeInspectorJSON(w, http.StatusBadRequest, jinn.Response{
				Error:      "missing tool",
				Suggestion: `send {"tool":"list_dir","args":{"path":"."}}`,
				ErrorCode:  "invalid_args",
			})
			return
		}
		if req.Args == nil {
			req.Args = make(map[string]any)
		}
		attachRequestID(&req)

		// Tools own their execution budgets. Give response delivery its own
		// write window once the tool has finished.
		controller := http.NewResponseController(w)
		if deadlineErr := controller.SetWriteDeadline(time.Time{}); deadlineErr != nil && !errors.Is(deadlineErr, http.ErrNotSupported) {
			writeInspectorError(w, http.StatusInternalServerError, deadlineErr)
			return
		}
		result, meta, err := engine.DispatchRequest(r.Context(), req)
		if deadlineErr := controller.SetWriteDeadline(time.Now().Add(inspectorWriteTimeout)); deadlineErr != nil && !errors.Is(deadlineErr, http.ErrNotSupported) {
			fmt.Fprintf(os.Stderr, "inspector response deadline for %q: %v\n", req.RequestID, deadlineErr)
		}
		if err != nil {
			writeInspectorJSON(w, http.StatusOK, errorResponse(err, meta, req.RequestID))
			return
		}
		applyCompression(req, result)
		writeInspectorJSON(w, http.StatusOK, successResponse(req, result, meta))
	})
	return inspectorSecurityHeaders(version, mux)
}

func inspectorListTools(engine *jinn.Engine) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		result, _, err := engine.Dispatch(r.Context(), "list_tools", map[string]any{})
		if err != nil {
			writeInspectorError(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, result.Text)
	}
}

func inspectorIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, inspectorHTML)
}

func inspectorSchema(w http.ResponseWriter, r *http.Request, mode jinn.ShellMode) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	schema, err := jinn.LeanSchemaForMode(mode)
	if err != nil {
		writeInspectorError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, schema)
}

func inspectorSecurityHeaders(version string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
			if host == "["+loopbackIPv6+"]" {
				host = loopbackIPv6
			}
		}
		if host != loopbackIPv4 && host != "localhost" && host != "::1" {
			http.Error(w, "inspector only accepts localhost requests", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src 'self' data:")
		w.Header().Set("X-Jinn-Version", version)
		next.ServeHTTP(w, r)
	})
}

func writeInspectorError(w http.ResponseWriter, status int, err error) {
	writeInspectorJSON(w, status, jinn.Response{Error: err.Error()})
}

func writeInspectorJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

const inspectorHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Jinn Inspector</title>
<style>
:root {
  --bg: #0b0a14;
  --panel-2: #1e1a2e;
  --text: #ece8f6;
  --muted: #9b93b3;
  --border: #2e2944;
  --gold: #f2b441;
  --gold-soft: #f6d27a;
  --magic: #a78bfa;
  --smoke: #5eead4;
  --danger: #fb7185;
  --warning: #fbbf24;
  --focus: #f2b441;
  color-scheme: dark;
}
* { box-sizing: border-box; }
::selection { background: rgba(167, 139, 250, 0.35); }
body {
  margin: 0;
  min-height: 100vh;
  background:
    radial-gradient(1100px 540px at 85% -10%, rgba(167, 139, 250, 0.18), transparent 60%),
    radial-gradient(900px 500px at -10% 110%, rgba(242, 180, 65, 0.12), transparent 55%),
    var(--bg);
  color: var(--text);
  font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
}
body::before {
  content: "";
  position: fixed;
  inset: 0;
  z-index: -1;
  pointer-events: none;
  background-image:
    radial-gradient(circle, rgba(255, 255, 255, 0.35) 0, transparent 1.2px),
    radial-gradient(circle, rgba(255, 255, 255, 0.18) 0, transparent 1px),
    radial-gradient(circle, rgba(242, 180, 65, 0.35) 0, transparent 1.4px);
  background-size: 310px 310px, 170px 170px, 430px 430px;
  background-position: 17px 23px, 89px 131px, 201px 67px;
}
button, input, select, textarea { font: inherit; }
button, select, input, textarea {
  border-radius: 8px;
  border: 1px solid var(--border);
}
button { transition: background 0.15s ease, border-color 0.15s ease, box-shadow 0.15s ease, transform 0.1s ease; }
button:focus-visible, select:focus-visible, input:focus-visible, textarea:focus-visible {
  outline: 2px solid var(--focus);
  outline-offset: 2px;
}
.app {
  display: grid;
  grid-template-columns: minmax(240px, 330px) minmax(0, 1fr);
  min-height: 100vh;
}
.sidebar {
  border-right: 1px solid var(--border);
  background: rgba(18, 15, 28, 0.88);
  display: flex;
  flex-direction: column;
  min-height: 0;
}
.brand {
  padding: 16px;
  border-bottom: 1px solid var(--border);
  background: linear-gradient(180deg, rgba(167, 139, 250, 0.08), transparent);
}
.brand-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}
.brand h1 {
  margin: 0;
  font-size: 19px;
  display: flex;
  align-items: center;
  gap: 8px;
}
.brand .lamp { filter: drop-shadow(0 0 6px rgba(242, 180, 65, 0.55)); }
.brand .brand-name {
  font-family: "Iowan Old Style", "Palatino Linotype", Palatino, Georgia, serif;
  letter-spacing: 0.02em;
  background: linear-gradient(120deg, var(--gold-soft), var(--gold) 45%, var(--magic));
  -webkit-background-clip: text;
  background-clip: text;
  color: transparent;
}
.tagline {
  margin-top: 6px;
  font-size: 11.5px;
  font-style: italic;
  color: var(--muted);
}
.status {
  min-width: 72px;
  padding: 4px 10px;
  border-radius: 999px;
  background: rgba(167, 139, 250, 0.12);
  border: 1px solid rgba(167, 139, 250, 0.35);
  color: var(--magic);
  font-size: 12px;
  text-align: center;
  white-space: nowrap;
}
.status.ok {
  background: rgba(94, 234, 212, 0.1);
  border-color: rgba(94, 234, 212, 0.4);
  color: var(--smoke);
  box-shadow: 0 0 10px rgba(94, 234, 212, 0.25);
}
.status.bad {
  background: rgba(251, 113, 133, 0.12);
  border-color: rgba(251, 113, 133, 0.45);
  color: var(--danger);
}
.tool-search {
  padding: 12px 16px;
  border-bottom: 1px solid var(--border);
}
.tool-search input, .field input, .field select, textarea {
  width: 100%;
  background: var(--panel-2);
  color: var(--text);
  padding: 10px 11px;
}
.tool-list {
  overflow: auto;
  padding: 8px;
}
.tool-button {
  display: block;
  width: 100%;
  min-height: 42px;
  padding: 9px 12px;
  margin: 2px 0;
  text-align: left;
  background: transparent;
  border-color: transparent;
  color: var(--text);
  cursor: pointer;
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 13px;
}
.tool-button:hover {
  background: rgba(167, 139, 250, 0.1);
  border-color: rgba(167, 139, 250, 0.3);
}
.tool-button[hidden] { display: none; }
.tool-button[aria-current="true"] {
  background: linear-gradient(90deg, rgba(242, 180, 65, 0.14), rgba(167, 139, 250, 0.08));
  border-color: rgba(242, 180, 65, 0.45);
  color: var(--gold-soft);
}
.main {
  display: grid;
  grid-template-rows: auto minmax(0, 1fr);
  min-width: 0;
}
.topbar {
  border-bottom: 1px solid var(--border);
  padding: 14px 18px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  background: rgba(20, 17, 31, 0.6);
}
.topbar h2 {
  margin: 0;
  font-size: 17px;
}
.actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
.actions button {
  min-height: 38px;
  padding: 8px 14px;
  background: var(--panel-2);
  color: var(--text);
  cursor: pointer;
}
.actions button:hover { border-color: var(--magic); }
.actions button.primary {
  background: linear-gradient(135deg, var(--gold-soft), var(--gold) 60%, #c98a1e);
  border-color: var(--gold);
  color: #221604;
  font-weight: 600;
  box-shadow: 0 0 14px rgba(242, 180, 65, 0.35);
}
.actions button.primary:hover {
  box-shadow: 0 0 22px rgba(242, 180, 65, 0.55);
  transform: translateY(-1px);
}
.actions button.danger {
  color: #ffd4dc;
  border-color: rgba(251, 113, 133, 0.5);
}
.actions button.danger:hover {
  border-color: var(--danger);
  background: rgba(251, 113, 133, 0.1);
}
.workspace {
  min-height: 0;
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
}
.pane {
  min-width: 0;
  min-height: 0;
  display: flex;
  flex-direction: column;
  border-right: 1px solid var(--border);
}
.pane:last-child { border-right: 0; }
.pane-head {
  min-height: 54px;
  padding: 12px 14px;
  border-bottom: 1px solid var(--border);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.pane-head strong {
  font-size: 12px;
  text-transform: uppercase;
  letter-spacing: 0.12em;
  color: var(--muted);
}
.pane-head strong::before {
  content: "✦ ";
  color: var(--gold);
}
.fields {
  padding: 14px;
  border-bottom: 1px solid var(--border);
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}
.field label {
  display: block;
  margin: 0 0 6px;
  font-size: 12px;
  color: var(--muted);
}
textarea {
  flex: 1;
  min-height: 280px;
  border: 0;
  border-radius: 0;
  resize: none;
  background: rgba(13, 11, 22, 0.85);
  caret-color: var(--gold);
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 13px;
  line-height: 1.45;
}
pre {
  margin: 0;
  flex: 1;
  overflow: auto;
  padding: 14px;
  background: rgba(9, 7, 16, 0.92);
  color: #e9e4f5;
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 13px;
  line-height: 1.45;
  white-space: pre-wrap;
  word-break: break-word;
}
pre:empty::before {
  content: "Rub the lamp — summon a tool and the answer will appear here.";
  color: var(--muted);
  font-style: italic;
}
.meta {
  color: var(--muted);
  font-size: 12px;
  overflow-wrap: anywhere;
}
#argsError:not(:empty) { padding: 8px 14px; }
.ok { color: var(--smoke); }
.bad { color: var(--danger); }
.warn { color: var(--warning); }
.meta.warn { animation: shimmer 1.1s ease-in-out infinite; }
@keyframes shimmer { 50% { opacity: 0.4; } }
::-webkit-scrollbar { width: 10px; height: 10px; }
::-webkit-scrollbar-track { background: transparent; }
::-webkit-scrollbar-thumb { background: rgba(167, 139, 250, 0.25); border-radius: 999px; }
::-webkit-scrollbar-thumb:hover { background: rgba(167, 139, 250, 0.45); }
@media (max-width: 880px) {
  .app { grid-template-columns: 1fr; }
  .sidebar { max-height: 38vh; border-right: 0; border-bottom: 1px solid var(--border); }
  .workspace { grid-template-columns: 1fr; }
  .pane { min-height: 360px; border-right: 0; border-bottom: 1px solid var(--border); }
  .fields { grid-template-columns: 1fr; }
  .topbar { align-items: flex-start; flex-direction: column; }
}
</style>
</head>
<body>
<div class="app">
  <aside class="sidebar">
    <div class="brand">
      <div class="brand-row">
        <h1><span class="lamp">🧞</span><span class="brand-name">Jinn Inspector</span></h1>
        <span id="status" class="status">waking…</span>
      </div>
      <div class="tagline">your wish is my command</div>
    </div>
    <div class="tool-search">
      <input id="filter" type="search" placeholder="Search the lamp…" aria-label="Filter tools">
    </div>
    <nav id="tools" class="tool-list" aria-label="Tools"></nav>
  </aside>
  <main class="main">
    <header class="topbar">
      <div>
        <h2 id="toolTitle">Choose your wish</h2>
        <div id="toolDescription" class="meta"></div>
      </div>
      <div class="actions">
        <button id="format" type="button">Format JSON</button>
        <button id="sample" type="button">Sample Args</button>
        <button id="run" type="button" class="primary">✨ Summon</button>
        <button id="clear" type="button" class="danger">Clear</button>
      </div>
    </header>
    <section class="workspace">
      <div class="pane">
        <div class="pane-head">
          <strong>Your Wish</strong>
          <span id="requestMeta" class="meta"></span>
        </div>
        <div class="fields">
          <div class="field">
            <label for="tool">Tool</label>
            <select id="tool"></select>
          </div>
          <div class="field">
            <label for="compress">Compress</label>
            <select id="compress">
              <option value="false">false</option>
              <option value="true">true</option>
            </select>
          </div>
        </div>
        <div id="shapeField" class="field" hidden>
          <label for="shape">Argument shape</label>
          <select id="shape"></select>
        </div>
        <details>
          <summary>Argument schema</summary>
          <pre id="argumentSchema"></pre>
        </details>
        <div id="argsError" class="meta bad" role="alert"></div>
        <textarea id="args" spellcheck="false" aria-label="Tool arguments JSON" aria-describedby="argsError">{}</textarea>
      </div>
      <div class="pane">
        <div class="pane-head">
          <strong>The Jinn's Answer</strong>
          <span id="responseMeta" class="meta"></span>
        </div>
        <pre id="output" tabindex="0"></pre>
      </div>
    </section>
  </main>
</div>
<script>
const state = { schema: [], capabilities: null, buttons: new Map(), activeRequest: null };
const el = id => document.getElementById(id);

function toolName(def) {
  return def && def.function && def.function.name || "";
}

function toolDef(name) {
  return state.schema.find(def => toolName(def) === name);
}

function sampleValue(schema, propName) {
  if (!schema) return null;
  if (schema.default !== undefined) return schema.default;
  if (schema.enum && schema.enum.length) {
    if (propName === "action" && schema.enum.includes("symbols")) return "symbols";
    return schema.enum[0];
  }
  if (schema.type === "string") {
    if (propName === "path") return "README.md";
    if (propName === "url") return "https://example.com";
    if (propName === "pattern") return "TODO";
    if (propName === "command") return "pwd";
    return "example";
  }
  if (schema.type === "integer" || schema.type === "number") return schema.minimum ?? 1;
  if (schema.type === "boolean") return false;
  if (schema.type === "array") return [sampleValue(schema.items || {}, "")];
  if (schema.type === "object") return buildSample(schema);
  return null;
}

function sampleShape(params, index = 0) {
  const branch = params.oneOf && params.oneOf[index];
  if (!branch) return params;
  const props = {};
  for (const [name, schema] of Object.entries(branch.properties || {})) {
    props[name] = { ...params.properties?.[name], ...schema };
  }
  return { ...params, ...branch, properties: props, oneOf: undefined };
}

function buildSample(params, index = 0) {
  const shape = sampleShape(params || {}, index);
  const out = {};
  const props = shape.properties || {};
  for (const name of shape.required || []) out[name] = sampleValue(props[name], name);
  return out;
}

function setSample() {
  const def = toolDef(el("tool").value);
  if (!def) return;
  el("args").value = JSON.stringify(buildSample(def.function.parameters, Number(el("shape").value) || 0), null, 2);
  clearArgsError();
}

function populateShapes(params) {
  el("shape").replaceChildren();
  const branches = params.oneOf || [];
  branches.forEach((branch, index) => {
    const action = branch.properties?.action?.enum;
    const label = action ? action.join(" / ") : (branch.required || []).join(", ");
    el("shape").add(new Option(label || "Shape " + (index + 1), index));
  });
  el("shapeField").hidden = branches.length < 2;
  el("argumentSchema").textContent = JSON.stringify(params, null, 2);
}

function populateTools() {
  for (const name of state.schema.map(toolName).filter(Boolean)) {
    const button = document.createElement("button");
    button.type = "button";
    button.className = "tool-button";
    button.dataset.tool = name;
    button.textContent = name;
    state.buttons.set(name, button);
    el("tools").append(button);
    el("tool").add(new Option(name, name));
  }
  filterTools();
}

function filterTools() {
  const filter = el("filter").value.toLowerCase();
  for (const [name, button] of state.buttons) {
    button.hidden = !name.toLowerCase().includes(filter);
  }
}

function selectTool(name, replaceArgs) {
  el("tools").querySelector("[aria-current]")?.removeAttribute("aria-current");
  state.buttons.get(name)?.setAttribute("aria-current", "true");
  el("tool").value = name || "";
  const def = toolDef(name);
  el("toolTitle").textContent = name || "Choose your wish";
  el("toolDescription").textContent = def && def.function && def.function.description || "";
  if (def) {
    populateShapes(def.function.parameters);
    if (replaceArgs) setSample();
  }
}

function clearArgsError() {
  el("args").removeAttribute("aria-invalid");
  el("argsError").textContent = "";
}

function validatedArgs() {
  const field = el("args");
  try {
    const args = JSON.parse(field.value.trim() || "{}");
    if (!args || typeof args !== "object" || Array.isArray(args)) {
      throw new Error("Tool arguments must be a JSON object.");
    }
    clearArgsError();
    return args;
  } catch (err) {
    field.setAttribute("aria-invalid", "true");
    el("argsError").textContent = err.message;
    field.focus();
    return null;
  }
}

async function load() {
  const [schemaRes, capsRes] = await Promise.all([fetch("/api/schema"), fetch("/api/list_tools")]);
  state.schema = await schemaRes.json();
  state.capabilities = await capsRes.json();
  const first = state.schema[0] && toolName(state.schema[0]);
  el("status").textContent = (state.capabilities.tools || []).length + " wishes";
  el("status").className = "status ok";
  populateTools();
  selectTool(first, true);
}

async function runTool() {
  const args = validatedArgs();
  if (!args) return;
  const body = {
    tool: el("tool").value,
    args,
    compress: el("compress").value === "true",
    client: "jinn-inspector",
    request_id: crypto.randomUUID ? crypto.randomUUID() : Array.from(crypto.getRandomValues(new Uint32Array(4))).join("-")
  };
  state.activeRequest = body.request_id;
  const started = performance.now();
  el("output").textContent = "";
  el("requestMeta").textContent = JSON.stringify({ tool: body.tool, compress: body.compress, request_id: body.request_id });
  el("responseMeta").textContent = "summoning…";
  el("responseMeta").className = "meta warn";
  try {
    const res = await fetch("/api/run", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body)
    });
    const json = await res.json();
    if (state.activeRequest !== body.request_id) return;
    el("output").textContent = JSON.stringify(json, null, 2);
    el("responseMeta").textContent = (json.ok ? "wish granted" : "wish denied") + " · HTTP " + res.status + " in " + Math.round(performance.now() - started) + "ms";
    el("responseMeta").className = "meta " + (json.ok ? "ok" : "bad");
  } catch (err) {
    if (state.activeRequest !== body.request_id) return;
    el("output").textContent = String(err);
    el("responseMeta").textContent = "Outcome unknown for request " + body.request_id;
    el("responseMeta").className = "meta bad";
  }
}

el("tools").addEventListener("click", event => {
  const button = event.target.closest("button[data-tool]");
  if (button) selectTool(button.dataset.tool, true);
});
el("tool").addEventListener("change", event => selectTool(event.target.value, true));
el("filter").addEventListener("input", filterTools);
el("args").addEventListener("input", clearArgsError);
el("shape").addEventListener("change", setSample);
el("sample").addEventListener("click", setSample);
el("format").addEventListener("click", () => {
  const args = validatedArgs();
  if (args) el("args").value = JSON.stringify(args, null, 2);
});
el("run").addEventListener("click", runTool);
el("clear").addEventListener("click", () => {
  state.activeRequest = null;
  clearArgsError();
  el("args").value = "{}";
  el("output").textContent = "";
  el("requestMeta").textContent = "";
  el("responseMeta").textContent = "";
});
el("args").addEventListener("keydown", event => {
  if ((event.metaKey || event.ctrlKey) && event.key === "Enter") runTool();
});
load().catch(err => {
  el("status").textContent = "lamp is dark";
  el("status").className = "status bad";
  el("output").textContent = String(err);
});
</script>
</body>
</html>
`
