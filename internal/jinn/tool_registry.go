package jinn

import (
	"context"
	"fmt"
	"sync"
)

type toolRouteRisk string

const (
	toolRouteRiskReadOnly toolRouteRisk = "read_only"
	toolRouteRiskMutating toolRouteRisk = "mutating"
	toolRouteRiskShell    toolRouteRisk = "shell"
	toolRouteRiskNetwork  toolRouteRisk = "network"
)

type toolHandler func(*Engine, context.Context, map[string]any) (*ToolResult, map[string]any, error)

type toolDescriptor struct {
	handler   toolHandler
	name      string
	features  []string
	routeRisk toolRouteRisk
}

func (descriptor toolDescriptor) mayMutate() bool {
	return descriptor.routeRisk == toolRouteRiskMutating || descriptor.routeRisk == toolRouteRiskShell
}

// The registry is initialized on first access to avoid a package initializer
// dependency cycle through run_plan and Dispatch. Once published, it is immutable.
var toolRegistryOnce sync.Once
var toolRegistryCatalog []toolDescriptor
var toolDescriptorByName map[string]toolDescriptor

func toolCatalog() []toolDescriptor {
	toolRegistryOnce.Do(initializeToolRegistry)
	return toolRegistryCatalog
}

func initializeToolRegistry() {
	toolRegistryCatalog = []toolDescriptor{
		{name: "run_plan", features: []string{"compact_steps", "result_binding"}, routeRisk: toolRouteRiskMutating, handler: contextResultHandler((*Engine).runPlan)},
		{name: "run_shell", features: []string{"risk_classification", "exit_classification", "dry_run", "stdout_stderr_split", "recovery_hints", "compress_output"}, routeRisk: toolRouteRiskShell, handler: shellToolHandler},
		{name: "read_file", features: []string{"truncate_strategy", "include_checksum", "tail", "next_call", "ranges", "span_refs", "per_file_windowing", "partial_success", "next_calls"}, routeRisk: toolRouteRiskReadOnly, handler: resultHandler((*Engine).readTool)},
		{name: "write_file", features: []string{"dry_run"}, routeRisk: toolRouteRiskMutating, handler: textHandler((*Engine).writeFile)},
		{name: "edit_file", features: []string{"dry_run", "fuzzy_indent", "show_context", "target_ref", "source_ref", "position"}, routeRisk: toolRouteRiskMutating, handler: resultHandler((*Engine).editFile)},
		{name: "multi_edit", features: []string{"overlap_detection", "show_context", "dry_run"}, routeRisk: toolRouteRiskMutating, handler: resultHandler((*Engine).multiEdit)},
		{name: "apply_patch", routeRisk: toolRouteRiskMutating, handler: resultHandler((*Engine).applyPatch)},
		{name: "search_files", features: []string{"literal", "context_lines", "format_json", "case_insensitive", "zero_match_reason", "offset", "next_call", "rows_mode"}, routeRisk: toolRouteRiskReadOnly, handler: contextTextHandler((*Engine).searchFilesContext)},
		{name: "stat_file", features: []string{"encoding_detection", "line_ending_detection", "bom_detection"}, routeRisk: toolRouteRiskReadOnly, handler: textHandler((*Engine).statFile)},
		{name: "list_dir", features: []string{"changed_since", "offset", "next_call"}, routeRisk: toolRouteRiskReadOnly, handler: contextTextHandler((*Engine).listDirContext)},
		{name: "find_files", features: []string{"offset", "next_call"}, routeRisk: toolRouteRiskReadOnly, handler: contextTextHandler((*Engine).findFiles)},
		{name: "list_tools", routeRisk: toolRouteRiskReadOnly, handler: listToolsHandler},
		{name: "project", features: []string{"detect", "orient", "topic", "citations"}, routeRisk: toolRouteRiskReadOnly, handler: contextResultHandler((*Engine).projectTool)},
		{name: "change_proposal", features: []string{"isolated_check", "guarded_apply"}, routeRisk: toolRouteRiskMutating, handler: contextResultHandler((*Engine).changeProposal)},
		{name: "memory", routeRisk: toolRouteRiskMutating, handler: contextTextHandler((*Engine).memoryTool)},
		{name: "undo", routeRisk: toolRouteRiskMutating, handler: textHandler((*Engine).undoTool)},
		{name: "lsp_query", features: []string{"definition", "references", "hover", "symbols", "diagnostics", "rename", "symbol_column", "context_lines", "shared_server", "partial_success", "input_order"}, routeRisk: toolRouteRiskReadOnly, handler: contextTextHandler((*Engine).lspTool)},
		{name: "diff_files", features: []string{"context_lines"}, routeRisk: toolRouteRiskReadOnly, handler: resultHandler((*Engine).diffFiles)},
		{name: "search_replace", features: []string{"regex", "capture_groups", "multi_file", "glob_patterns", "replace_all", "dry_run", "case_insensitive", "multiline"}, routeRisk: toolRouteRiskMutating, handler: contextResultHandler((*Engine).searchReplace)},
		{name: "web", features: []string{"search", "fetch", "content", "check", "url_safety", "reader", "render", "cache", "brave", "exa", "tavily", "searxng", "domain_filters", "result_limit", "snapshots", "lexical_evidence"}, routeRisk: toolRouteRiskNetwork, handler: contextResultHandler((*Engine).webTool)},
	}
	toolDescriptorByName = make(map[string]toolDescriptor, len(toolRegistryCatalog))
	for _, descriptor := range toolRegistryCatalog {
		toolDescriptorByName[descriptor.name] = descriptor
	}
}

func lookupToolDescriptor(name string) (toolDescriptor, bool) {
	toolCatalog()
	descriptor, ok := toolDescriptorByName[name]
	if !ok {
		return toolDescriptor{}, false
	}
	return descriptor, true
}

func (e *Engine) lookupToolDescriptor(name string) (toolDescriptor, bool) {
	descriptor, ok := lookupToolDescriptor(name)
	if ok && descriptor.routeRisk == toolRouteRiskShell && e.shellMode == ShellModeDisabled {
		return toolDescriptor{}, false
	}
	return descriptor, ok
}

func registeredToolNames() []string {
	names := make([]string, len(toolCatalog()))
	for i, descriptor := range toolCatalog() {
		names[i] = descriptor.name
	}
	return names
}

// ReadOnlyToolNames returns the canonical tool allowlist for callers that need
// to expose a strictly read-only execution surface. The returned slice is a
// defensive copy and follows the stable catalog order.
func ReadOnlyToolNames() []string {
	names := make([]string, 0, len(toolCatalog()))
	for _, descriptor := range toolCatalog() {
		if descriptor.routeRisk == toolRouteRiskReadOnly {
			names = append(names, descriptor.name)
		}
	}
	return names
}

// NetworkToolNames returns the stable, non-mutating open-world tool allowlist.
func NetworkToolNames() []string {
	names := make([]string, 0, 2)
	for _, descriptor := range toolCatalog() {
		if descriptor.routeRisk == toolRouteRiskNetwork {
			names = append(names, descriptor.name)
		}
	}
	return names
}

func (e *Engine) registeredToolNames() []string {
	names := make([]string, 0, len(toolCatalog()))
	for _, descriptor := range toolCatalog() {
		if descriptor.routeRisk == toolRouteRiskShell && e.shellMode == ShellModeDisabled {
			continue
		}
		names = append(names, descriptor.name)
	}
	return names
}

func registeredToolFeatures() map[string][]string {
	features := make(map[string][]string)
	for _, descriptor := range toolCatalog() {
		if descriptor.features != nil {
			features[descriptor.name] = cloneStrings(descriptor.features)
		}
	}
	return features
}

// registeredToolSafety classifies every catalog tool by effect and whether
// re-running it after a lost result is replay-safe (derived-state reads only;
// unclassified tools default to effect from route risk and replay_safe=false).
func registeredToolSafety() (effects map[string]string, replaySafe map[string]bool) {
	effects = make(map[string]string, len(toolCatalog()))
	replaySafe = make(map[string]bool)
	for _, descriptor := range toolCatalog() {
		effects[descriptor.name] = string(descriptor.routeRisk)
		if descriptor.routeRisk == toolRouteRiskReadOnly {
			replaySafe[descriptor.name] = true
		}
	}
	return effects, replaySafe
}

func (e *Engine) registeredToolFeatures() map[string][]string {
	features := registeredToolFeatures()
	if e.shellMode == ShellModeDisabled {
		delete(features, "run_shell")
	}
	return features
}

func validateToolCatalogSchemaParity() error {
	seen := make(map[string]bool, len(toolCatalog()))
	for i, descriptor := range toolCatalog() {
		if descriptor.name == "" {
			return fmt.Errorf("invalid tool catalog entry at index %d: empty name", i)
		}
		if seen[descriptor.name] {
			return fmt.Errorf("invalid tool catalog entry at index %d: duplicate name %q", i, descriptor.name)
		}
		seen[descriptor.name] = true
		if descriptor.handler == nil {
			return fmt.Errorf("invalid tool catalog entry %q: missing handler", descriptor.name)
		}
		switch descriptor.routeRisk {
		case toolRouteRiskReadOnly, toolRouteRiskMutating, toolRouteRiskShell, toolRouteRiskNetwork:
		default:
			return fmt.Errorf("invalid tool catalog entry %q: unknown route risk %q", descriptor.name, descriptor.routeRisk)
		}
	}

	schemaNames, err := SchemaToolNames()
	if err != nil {
		return err
	}
	catalogNames := registeredToolNames()
	if len(catalogNames) != len(schemaNames) {
		return fmt.Errorf("tool catalog/schema mismatch: catalog has %d tools, schema has %d", len(catalogNames), len(schemaNames))
	}
	for i, name := range catalogNames {
		if name != schemaNames[i] {
			return fmt.Errorf("tool catalog/schema mismatch at index %d: catalog %q, schema %q", i, name, schemaNames[i])
		}
	}
	return nil
}

func cloneStrings(values []string) []string {
	if values == nil {
		return nil
	}
	return append([]string{}, values...)
}
