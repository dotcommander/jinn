package jinn

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// --- action methods ---

// lspSendCheck sends an LSP request and reports whether the reply was null/empty.
// When empty is true, callers return their per-action empty message; otherwise
// raw holds the result for unmarshalling.
func (c *lspClient) lspSendCheck(method string, params any) (raw json.RawMessage, empty bool, err error) {
	raw, err = c.sendRequest(method, params)
	if err != nil {
		return nil, false, err
	}
	return raw, string(raw) == "null" || len(raw) == 0, nil
}

func (c *lspClient) definition(absPath string, line, char int, engine *Engine) (string, error) {
	raw, empty, err := c.lspSendCheck("textDocument/definition", tdPos(absPath, line, char))
	if err != nil {
		return "", err
	}
	if empty {
		return "no definition found", nil
	}

	// 3-way unmarshal: []Location → single Location → []LocationLink
	locs := unmarshalLocations(raw)
	if len(locs) == 0 {
		return "no definition found", nil
	}

	return renderLocationsRooted(locs, engine, 2)
}

func (c *lspClient) references(absPath string, line, char int, engine *Engine, asJSON bool) (string, error) {
	type refParams struct {
		TextDocument map[string]string `json:"textDocument"`
		Position     map[string]any    `json:"position"`
		Context      map[string]bool   `json:"context"`
	}
	raw, empty, err := c.lspSendCheck("textDocument/references", refParams{
		TextDocument: map[string]string{"uri": pathToURI(absPath)},
		Position:     lspPosition(line, char),
		Context:      map[string]bool{"includeDeclaration": true},
	})
	if err != nil {
		return "", err
	}
	var locs []lspLocation
	if !empty {
		if parseErr := json.Unmarshal(raw, &locs); parseErr != nil {
			if asJSON {
				return "", fmt.Errorf("parse LSP references: %w", parseErr)
			}
			return "no references found", nil
		}
	}
	if len(locs) == 0 && !asJSON {
		return "no references found", nil
	}
	const refCap = 100
	truncated := len(locs) > refCap
	total := len(locs)
	if truncated {
		locs = locs[:refCap]
	}

	if asJSON {
		return referenceWindowsJSON(locs, engine, total)
	}
	result, err := renderLocationsRooted(locs, engine, 1)
	if err != nil {
		return "", err
	}
	if truncated {
		result += fmt.Sprintf("\n[truncated: showing %d of %d]", refCap, total)
	}
	return result, nil
}

func (c *lspClient) hover(absPath string, line, char int) (string, error) {
	raw, empty, err := c.lspSendCheck("textDocument/hover", tdPos(absPath, line, char))
	if err != nil {
		return "", err
	}
	if empty {
		return "no hover information found", nil
	}
	var h struct {
		Contents json.RawMessage `json:"contents"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return "", fmt.Errorf("lsp hover parse: %w", err)
	}
	// Try {"kind":..., "value":...} markup content first, then plain string.
	var markup struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(h.Contents, &markup); err == nil && markup.Value != "" {
		return markup.Value, nil
	}
	var plain string
	if err := json.Unmarshal(h.Contents, &plain); err == nil {
		return plain, nil
	}
	return string(h.Contents), nil
}

// lspSymbolKindName maps LSP SymbolKind integers to readable names.
// Only the most common kinds are listed; others fall back to "Symbol".
var lspSymbolKindName = map[int]string{
	1: "File", 2: "Module", 3: "Namespace", 4: "Package", 5: "Class",
	6: "Method", 7: "Property", 8: "Field", 9: "Constructor", 10: "Enum",
	11: "Interface", 12: "Function", 13: "Variable", 14: "Constant",
	15: "String", 16: "Number", 17: "Boolean", 18: "Array", 19: "Object",
	20: "Key", 21: "Null", 22: "EnumMember", 23: "Struct", 24: "Event",
	25: "Operator", 26: "TypeParameter",
}

func symbolKindName(k int) string {
	if name, ok := lspSymbolKindName[k]; ok {
		return name
	}
	return "Symbol"
}

func (c *lspClient) diagnostics(absPath string) (string, error) {
	raw, empty, err := c.lspSendCheck("textDocument/diagnostic", map[string]any{
		"textDocument":     map[string]string{"uri": pathToURI(absPath)},
		"identifier":       nil,
		"previousResultId": nil,
	})
	if err != nil {
		if pushed := c.pushDiagnostics[pathToURI(absPath)]; len(pushed) > 0 {
			return formatDiagnostics(absPath, pushed), nil
		}
		return "", err
	}
	if empty {
		return "no diagnostics found", nil
	}

	diagnostics := unmarshalDiagnostics(raw)
	if len(diagnostics) == 0 {
		diagnostics = c.pushDiagnostics[pathToURI(absPath)]
	}
	if len(diagnostics) == 0 {
		return "no diagnostics found", nil
	}

	return formatDiagnostics(absPath, diagnostics), nil
}

func formatDiagnostics(absPath string, diagnostics []lspDiagnostic) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d diagnostic(s) found:\n\n", len(diagnostics))
	for _, diagnostic := range diagnostics {
		line := diagnostic.Range.Start.Line + 1
		character := diagnostic.Range.Start.Character + 1
		severity := diagnosticSeverityName(diagnostic.Severity)
		source := diagnostic.Source
		if source == "" {
			source = "lsp"
		}
		code := diagnosticCodeString(diagnostic.Code)
		if code != "" {
			code = " " + code
		}
		fmt.Fprintf(&sb, "%s:%d:%d: %s %s%s: %s\n", absPath, line, character, severity, source, code, diagnostic.Message)
		if target := diagnosticTargetURL(diagnostic.CodeDescription); target != "" {
			fmt.Fprintf(&sb, "  %s\n", target)
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

func unmarshalDiagnostics(raw json.RawMessage) []lspDiagnostic {
	var pull struct {
		Items []lspDiagnostic `json:"items"`
	}
	if err := json.Unmarshal(raw, &pull); err == nil && pull.Items != nil {
		return pull.Items
	}

	var diagnostics []lspDiagnostic
	if err := json.Unmarshal(raw, &diagnostics); err == nil {
		return diagnostics
	}
	return nil
}

func diagnosticSeverityName(severity int) string {
	switch severity {
	case 1:
		return "error"
	case 2:
		return "warning"
	case 3:
		return "info"
	case 4:
		return "hint"
	default:
		return "diagnostic"
	}
}

func diagnosticCodeString(code any) string {
	switch v := code.(type) {
	case nil:
		return ""
	case string:
		return v
	case float64:
		if v == float64(int64(v)) {
			return strconv.FormatInt(int64(v), 10)
		}
		return fmt.Sprintf("%g", v)
	default:
		return ""
	}
}

//nolint:revive // LSP rename request fields and caller-provided root validation form a stable protocol seam.
func (c *lspClient) rename(absPath string, line, char int, newName, workDir string, pathOK func(string) (string, error)) (string, error) {
	type renameParams struct {
		TextDocument map[string]string `json:"textDocument"`
		Position     map[string]any    `json:"position"`
		NewName      string            `json:"newName"`
	}
	raw, empty, err := c.lspSendCheck("textDocument/rename", renameParams{
		TextDocument: map[string]string{"uri": pathToURI(absPath)},
		Position:     lspPosition(line, char),
		NewName:      newName,
	})
	if err != nil {
		return "", err
	}
	if empty {
		return "no rename changes", nil
	}
	var edit lspWorkspaceEdit
	if err := json.Unmarshal(raw, &edit); err != nil {
		return "", fmt.Errorf("lsp rename parse: %w", err)
	}
	for uri := range workspaceEditURIs(&edit) {
		path, uriErr := fileURIPath(uri)
		if uriErr != nil {
			return "", fmt.Errorf("lsp rename returned unsupported URI: %w", uriErr)
		}
		if _, err := pathOK(path); err != nil {
			return "", fmt.Errorf("lsp rename returned path outside workspace: %w", err)
		}
	}
	return formatWorkspaceEdit(&edit, workDir), nil
}
