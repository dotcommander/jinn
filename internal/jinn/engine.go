// Package jinn is a sandboxed tool executor bound to a working directory.
//
// File naming: tool_<name>.go = a tool handler plus its direct support;
// bare <domain>.go = generic infrastructure/helpers shared across tools.
// A few support files (read_window.go, search_parse.go, search_run.go) keep
// bare names despite being tool-specific — renaming would be churn.
package jinn

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/dotcommander/jinn/internal/webfetch"
)

var errRegisteredToolNotDispatched = errors.New("registered tool has no dispatcher")

// Engine is a sandboxed tool executor bound to a working directory.
type Engine struct {
	workDir                      string
	historyOwner                 *Engine // immutable workspace owner; nil on the root engine
	version                      string  // ldflags-injected version ("dev" when un-set)
	root                         *os.Root
	shellMode                    ShellMode
	sandboxBinary                string
	launchPolicy                 *launchPolicy // global exact-match run_shell gate; nil = no policy
	requireMutationPreconditions bool
	tracker                      *fileTracker
	rgPath                       string             // path to rg binary, empty if unavailable
	execPath                     []string           // launch-time, sanitized host PATH
	LSPTimeoutSec                int                // per-query LSP timeout; 0 uses default (10s)
	memMu                        sync.Mutex         // guards lazy memDB open + scope cache init
	memDB                        *sql.DB            // lazily opened on first memory tool call; nil until then
	memReadDB                    *sql.DB            // lazily opened read-only for recall/list; never creates or migrates
	curScope                     string             // cached auto-detected scope; "" until first currentProjectID call
	snapshotPreparedHook         func()             // test seam between durable history prepare and mutation commit
	removeDurabilityHook         func(string) error // test seam for post-unlink parent durability stages
	webConfig                    webfetch.Config
	webMu                        sync.Mutex
	web                          *webfetch.Service
}

// New creates an Engine rooted at the given working directory.
// The workDir is resolved via EvalSymlinks so that path boundary checks
// work correctly on platforms where temp dirs are symlinks (e.g., macOS).
func New(workDir, version string) *Engine {
	config := EngineConfig{Version: version, ShellMode: ShellModeDisabled}
	engine, err := NewWithConfig(workDir, config)
	if err != nil {
		panic(err)
	}
	return engine
}

// NewWithConfig creates an Engine with explicit process and mutation policy.
func NewWithConfig(workDir string, config EngineConfig) (*Engine, error) {
	if resolved, err := filepath.EvalSymlinks(workDir); err == nil {
		workDir = resolved
	}
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return nil, fmt.Errorf("open workspace root: %w", err)
	}
	if config.ShellMode == "" {
		config.ShellMode = ShellModeDisabled
	}
	if config.Web.UserAgent == "" {
		resolvedVersion := ResolveVersion(config.Version)
		if resolvedVersion == "" {
			resolvedVersion = "dev"
		}
		config.Web.UserAgent = "jinn/" + resolvedVersion
	}
	sandboxBinary, err := validateShellMode(config.ShellMode)
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	launchPolicy, err := loadLaunchPolicy()
	if err != nil {
		_ = root.Close()
		return nil, err
	}
	execPath := sanitizeExecutablePath(os.Getenv("PATH"))
	rgPath, _ := findExecutableInPath(execPath, "rg")
	return &Engine{
		workDir: workDir, version: config.Version, root: root,
		shellMode: config.ShellMode, sandboxBinary: sandboxBinary, launchPolicy: launchPolicy,
		requireMutationPreconditions: !config.UnsafeAllowMutationWithoutPreconditions,
		tracker:                      newFileTracker(), rgPath: rgPath, execPath: execPath, LSPTimeoutSec: 10,
		webConfig: config.Web,
	}, nil
}

// Close releases the engine's resources, closing the lazily-opened memory DB if
// it was ever opened. Safe to call when memDB is nil.
func (e *Engine) Close() error {
	e.memMu.Lock()
	defer e.memMu.Unlock()
	var errs []error
	if e.memDB != nil {
		db := e.memDB
		e.memDB = nil
		errs = append(errs, db.Close())
	}
	if e.memReadDB != nil {
		db := e.memReadDB
		e.memReadDB = nil
		errs = append(errs, db.Close())
	}
	if e.root != nil {
		errs = append(errs, e.root.Close())
		e.root = nil
	}
	e.webMu.Lock()
	web := e.web
	e.web = nil
	e.webMu.Unlock()
	if web != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		errs = append(errs, web.Close(closeCtx))
		cancel()
	}
	return errors.Join(errs...)
}

// ToolResult is the structured output of a tool handler.
// Text results populate Text (and Content is nil).
// Image results populate Content with typed blocks (and Text is empty).
// Meta carries optional structured metadata (e.g. truncation info for read_file).
type ToolResult struct {
	Text    string         // human/LLM-readable text result
	Content []ContentBlock // structured content blocks (images, etc.)
	Meta    map[string]any // structured metadata for callers (truncation, etc.)
}

// textResult wraps a plain string as a ToolResult.
func textResult(s string) *ToolResult {
	return &ToolResult{Text: s}
}

// Dispatch routes a tool call to the appropriate handler and returns structured
// metadata alongside the result. Meta keys:
//   - "risk":           pre-execution risk level set by run_shell ("safe", "caution", "dangerous")
//   - "classification": exit-code class set by run_shell ("success", "expected_nonzero", "error", "timeout", "signal")
//
// Tools that don't set meta return a nil map. Callers should treat nil as empty.
func (e *Engine) Dispatch(ctx context.Context, tool string, args map[string]interface{}) (*ToolResult, map[string]any, error) {
	if tool == "multi_edit_receipt" {
		return e.mutationReceiptResult(args)
	}
	if _, ok := e.lookupToolDescriptor(tool); !ok {
		return nil, nil, fmt.Errorf("unknown tool: %s", tool)
	}
	if err := validateToolArgs(tool, args); err != nil {
		return nil, nil, err
	}
	// run_shell is the only tool returning meta; handle it directly.
	if tool == "run_shell" {
		result, meta, err := e.runShell(ctx, args)
		return textResult(result), meta, err
	}
	if tool == "list_tools" {
		return e.dispatchListTools(args)
	}
	if res, ok, err := e.dispatchFileOps(args, tool); ok {
		return res, nil, err
	}
	if res, ok, err := e.dispatchSearchOps(ctx, args, tool); ok {
		return res, nil, err
	}
	if res, ok, err := e.dispatchWeb(ctx, args, tool); ok {
		return res, nil, err
	}
	if res, ok, err := e.dispatchMemoryMeta(ctx, args, tool); ok {
		return res, nil, err
	}
	if res, ok, err := e.dispatchPlanOps(ctx, args, tool); ok {
		return res, nil, err
	}
	return nil, nil, fmt.Errorf("%w: %s", errRegisteredToolNotDispatched, tool)
}

// dispatchListTools handles the list_tools capability/schema reporting case.
// Optional risk/names/query filters narrow the listing; describe adds
// one-line descriptions. With no filters the output is the full catalog.
func (e *Engine) dispatchListTools(args map[string]interface{}) (*ToolResult, map[string]any, error) {
	if err := validateToolCatalogSchemaParity(); err != nil {
		return nil, nil, fmt.Errorf("validate tool catalog: %w", err)
	}
	filter, err := parseListToolsFilter(args)
	if err != nil {
		return nil, nil, err
	}
	tools, err := e.filterToolNames(filter)
	if err != nil {
		return nil, nil, err
	}
	features := filterStringMap(e.registeredToolFeatures(), tools)
	_, replaySafe := registeredToolSafety()
	replaySafe = filterBoolMap(replaySafe, tools)
	caps := ToolCapabilities{
		JinnVersion: ResolveVersion(e.version),
		Tools:       tools,
		Features:    features,
		ReplaySafe:  replaySafe,
	}
	includeSchema, _ := args["include_schema"].(bool)
	describe, _ := args["describe"].(bool)
	//nolint:nestif // nested guards express one validation/state ladder
	if includeSchema || describe {
		schema, schemaErr := LeanSchemaForMode(e.shellMode)
		if schemaErr != nil {
			return nil, nil, fmt.Errorf("lean schema: %w", schemaErr)
		}
		var schemaDoc any
		if decodeErr := json.Unmarshal([]byte(schema), &schemaDoc); decodeErr != nil {
			return nil, nil, fmt.Errorf("decode lean schema: %w", decodeErr)
		}
		if includeSchema {
			caps.Schema = schemaDoc
		}
		if describe {
			caps.Descriptions = toolDescriptions(schemaDoc, tools)
		}
	}
	capsJSON, err := json.Marshal(caps)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal capabilities: %w", err)
	}
	return textResult(string(capsJSON)), nil, nil
}

// listToolsFilter carries the validated list_tools narrowing arguments.
type listToolsFilter struct {
	risk  string
	names []string
	query string
}

func parseListToolsFilter(args map[string]interface{}) (listToolsFilter, error) {
	var filter listToolsFilter
	if risk, ok := args["risk"].(string); ok && risk != "" {
		if risk != string(toolRouteRiskReadOnly) && risk != string(toolRouteRiskMutating) && risk != string(toolRouteRiskShell) && risk != string(toolRouteRiskNetwork) {
			return listToolsFilter{}, fmt.Errorf("list_tools: unknown risk %q (want read_only, mutating, shell, or network)", risk)
		}
		filter.risk = risk
	}
	if _, present := args["names"]; present {
		names, sliceErr := stringSliceArg(args, "names")
		if sliceErr != nil {
			return listToolsFilter{}, fmt.Errorf("list_tools: %w", sliceErr)
		}
		filter.names = names
	}
	if query, ok := args["query"].(string); ok {
		filter.query = strings.ToLower(query)
	}
	return filter, nil
}

// filterToolNames narrows the registered tool names by the filter,
// preserving catalog order. Unknown names are an error, not silence.
func (e *Engine) filterToolNames(filter listToolsFilter) ([]string, error) {
	keep := make(map[string]bool)
	for _, name := range filter.names {
		if _, ok := e.lookupToolDescriptor(name); !ok {
			return nil, fmt.Errorf("list_tools: unknown tool %q", name)
		}
		keep[name] = true
	}
	features := e.registeredToolFeatures()
	var names []string
	for _, name := range e.registeredToolNames() {
		if filter.risk != "" {
			if descriptor, ok := e.lookupToolDescriptor(name); !ok || string(descriptor.routeRisk) != filter.risk {
				continue
			}
		}
		if len(keep) > 0 && !keep[name] {
			continue
		}
		if filter.query != "" && !matchesToolQuery(name, features[name], filter.query) {
			continue
		}
		names = append(names, name)
	}
	return names, nil
}

// matchesToolQuery reports a case-insensitive substring match against the
// tool name or any of its features.
func matchesToolQuery(name string, features []string, query string) bool {
	if strings.Contains(strings.ToLower(name), query) {
		return true
	}
	for _, feature := range features {
		if strings.Contains(strings.ToLower(feature), query) {
			return true
		}
	}
	return false
}

func filterStringMap(in map[string][]string, names []string) map[string][]string {
	out := make(map[string][]string, len(names))
	for _, name := range names {
		if features, ok := in[name]; ok {
			out[name] = features
		}
	}
	return out
}

func filterBoolMap(in map[string]bool, names []string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, name := range names {
		if value, ok := in[name]; ok {
			out[name] = value
		}
	}
	return out
}

// toolDescriptions extracts one-line descriptions from the lean schema
// document (an array of function entries), restricted to the listed tools.
func toolDescriptions(schemaDoc any, tools []string) map[string]string {
	entries, ok := schemaDoc.([]any)
	if !ok {
		return map[string]string{}
	}
	want := make(map[string]bool, len(tools))
	for _, name := range tools {
		want[name] = true
	}
	descriptions := make(map[string]string, len(tools))
	for _, entry := range entries {
		obj, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := obj["function"].(map[string]any)
		if !ok {
			continue
		}
		name, _ := fn["name"].(string)
		description, _ := fn["description"].(string)
		if want[name] && description != "" {
			descriptions[name] = description
		}
	}
	return descriptions
}

// Handler return-shape rule (applies across all dispatch functions below):
// handlers returning a plain string are wrapped via textResult() at the call
// site; handlers that attach Meta/Content (truncation info, checksums, image
// blocks, diffs) return *ToolResult directly and are passed through unchanged.
//
// dispatchFileOps routes file-mutation/read tools whose handlers need no ctx.
// ok=false means "not in this group".
func (e *Engine) dispatchFileOps(args map[string]interface{}, tool string) (*ToolResult, bool, error) {
	switch tool {
	case "read_file":
		result, err := e.readFile(args)
		return result, true, err
	case "multi_read":
		result, err := e.multiRead(args)
		return result, true, err
	case "write_file":
		result, err := e.writeFile(args)
		return textResult(result), true, err
	case "edit_file":
		result, err := e.editFile(args)
		return result, true, err
	case "multi_edit":
		result, err := e.multiEdit(args)
		return result, true, err
	case "apply_patch":
		result, err := e.applyPatch(args)
		return result, true, err
	case "diff_files":
		result, err := e.diffFiles(args)
		return result, true, err
	default:
		return nil, false, nil
	}
}

// dispatchSearchOps routes search/navigation tools.
func (e *Engine) dispatchSearchOps(ctx context.Context, args map[string]interface{}, tool string) (*ToolResult, bool, error) {
	switch tool {
	case "search_files":
		result, err := e.searchFilesContext(ctx, args)
		return textResult(result), true, err
	case "stat_file":
		result, err := e.statFile(args)
		return textResult(result), true, err
	case "list_dir":
		result, err := e.listDirContext(ctx, args)
		return textResult(result), true, err
	case "find_files":
		result, err := e.findFiles(ctx, args)
		return textResult(result), true, err
	case "lsp_query":
		result, err := e.lspQuery(ctx, args)
		return textResult(result), true, err
	case "lsp_batch":
		result, err := e.lspBatch(ctx, args)
		return textResult(result), true, err
	case "search_replace":
		result, err := e.searchReplace(ctx, args)
		return result, true, err
	default:
		return nil, false, nil
	}
}

// dispatchMemoryMeta routes memory/project/undo metadata tools.
func (e *Engine) dispatchMemoryMeta(ctx context.Context, args map[string]interface{}, tool string) (*ToolResult, bool, error) {
	switch tool {
	case "detect_project":
		result, err := e.detectProject(args)
		return textResult(result), true, err
	case "memory":
		result, err := e.memoryTool(ctx, args)
		return textResult(result), true, err
	case "undo":
		result, err := e.undoTool(args)
		return textResult(result), true, err
	default:
		return nil, false, nil
	}
}

// intArg reads an int-valued argument from the JSON args map.
// Returns def when the key is absent, non-numeric, or <= 0.
func intArg(args map[string]interface{}, key string, def int) int {
	switch value := args[key].(type) {
	case float64:
		if value > 0 {
			return int(value)
		}
	case int:
		if value > 0 {
			return value
		}
	case int64:
		if value > 0 {
			return int(value)
		}
	}
	return def
}

// strArg extracts an optional string arg.
func strArg(args map[string]interface{}, key string) string {
	s, _ := args[key].(string)
	return s
}

// boolArg extracts an optional bool arg.
func boolArg(args map[string]interface{}, key string) bool {
	b, _ := args[key].(bool)
	return b
}

// ResolveVersion returns a human-readable version string, preferring
// ldflags-injected version, then VCS revision, then module version.
func ResolveVersion(ldVersion string) string {
	if ldVersion != "dev" {
		return ldVersion
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 7 {
				return s.Value[:7]
			}
		}
		if info.Main.Version != "" && info.Main.Version != "(devel)" {
			return info.Main.Version
		}
	}
	return ldVersion
}
