package jinn

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// unmarshalLocations handles the 3 possible definition response shapes:
// []Location, single Location, or []LocationLink (normalized to []lspLocation).
func unmarshalLocations(raw json.RawMessage) []lspLocation {
	var locs []lspLocation
	if err := json.Unmarshal(raw, &locs); err == nil {
		locs = nonEmptyURILocations(locs)
		if len(locs) > 0 {
			return locs
		}
	}
	var single lspLocation
	if err := json.Unmarshal(raw, &single); err == nil && single.URI != "" {
		return []lspLocation{single}
	}
	var links []lspLocationLink
	if err := json.Unmarshal(raw, &links); err == nil && len(links) > 0 {
		locs = make([]lspLocation, len(links))
		for i, l := range links {
			locs[i] = lspLocation{URI: l.TargetURI}
			locs[i].Range.Start.Line = l.TargetRange.Start.Line
			locs[i].Range.Start.Character = l.TargetRange.Start.Character
		}
		return locs
	}
	return nil
}

func nonEmptyURILocations(locs []lspLocation) []lspLocation {
	out := locs[:0]
	for _, loc := range locs {
		if loc.URI == "" {
			continue
		}
		out = append(out, loc)
	}
	return out
}

func renderLocationsRooted(locs []lspLocation, engine *Engine, contextRadius int) (string, error) {
	cache := make(map[string][]string)
	return renderLocationsWithReader(locs, engine.workDir, engine.checkPath, contextRadius, func(path string) []string {
		if lines, ok := cache[path]; ok {
			return lines
		}
		data, _, err := engine.readRegularFile(path, maxLSPFileSize)
		if err != nil {
			return nil
		}
		lines := strings.Split(string(data), "\n")
		cache[path] = lines
		return lines
	})
}

func renderLocationsWithReader(locs []lspLocation, workDir string, pathOK func(string) (string, error), contextRadius int, readLines func(string) []string) (string, error) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d location(s) found:\n\n", len(locs))
	for _, loc := range locs {
		path, uriErr := fileURIPath(loc.URI)
		if uriErr != nil {
			return "", fmt.Errorf("lsp returned unsupported URI: %w", uriErr)
		}
		safePath, perr := pathOK(path)
		if perr != nil {
			return "", fmt.Errorf("lsp returned path outside workspace: %w", perr)
		}
		rel := path
		if workDir != "" {
			if r, err := filepath.Rel(workDir, path); err == nil {
				rel = r
			}
		}
		fmt.Fprintf(&sb, "%s:%d:%d\n", rel, loc.Range.Start.Line+1, loc.Range.Start.Character+1)
		lines := readLines(safePath)
		if ctx := lspFormatContext(lines, loc.Range.Start.Line, contextRadius); ctx != "" {
			sb.WriteString(ctx)
			sb.WriteByte('\n')
		}
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// formatSymbolTree renders symbols as "{indent}Kind Name (line N)" with
// 2-space indent per depth level for children.
func formatSymbolTree(sb *strings.Builder, syms []lspDocSymbol, depth int) {
	indent := strings.Repeat("  ", depth)
	for _, s := range syms {
		line := s.Range.Start.Line + 1
		fmt.Fprintf(sb, "%s%s %s (line %d)\n", indent, symbolKindName(s.Kind), s.Name, line)
		if len(s.Children) > 0 {
			formatSymbolTree(sb, s.Children, depth+1)
		}
	}
}

// referenceWindowsJSON exposes the same rooted locations as text mode. A
// bounded five-line window can be passed directly to read_file. The end may
// extend beyond EOF, which read_file already clips.
func referenceWindowsJSON(locs []lspLocation, engine *Engine, total int) (string, error) {
	type reference struct {
		Path      string `json:"path"`
		Line      int    `json:"line"`
		Character int    `json:"character"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	refs := make([]reference, 0, len(locs))
	for _, loc := range locs {
		path, err := fileURIPath(loc.URI)
		if err != nil {
			return "", fmt.Errorf("lsp returned unsupported URI: %w", err)
		}
		resolved, err := engine.checkPath(path)
		if err != nil {
			return "", fmt.Errorf("lsp returned path outside workspace: %w", err)
		}
		rel, err := engine.rootRelative(resolved)
		if err != nil {
			return "", err
		}
		pos := loc.Range.Start
		if pos.Line < 0 || pos.Line > 2147483643 || pos.Character < 0 || pos.Character > 2147483646 {
			return "", fmt.Errorf("invalid reference position for %s", rel)
		}
		line := pos.Line + 1
		refs = append(refs, reference{
			Path: filepath.ToSlash(rel), Line: line, Character: pos.Character + 1,
			StartLine: max(1, line-2), EndLine: line + 2,
		})
	}
	body, err := json.Marshal(struct {
		References []reference `json:"references"`
		Total      int         `json:"total"`
		Truncated  bool        `json:"truncated"`
	}{refs, total, total > len(refs)})
	return string(body), err
}
