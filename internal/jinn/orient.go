package jinn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

const (
	orientVisitLimit    = 10000
	orientFileLimit     = 500
	orientFileBytes     = 128 << 10
	orientTotalBytes    = 8 << 20
	orientCategoryLimit = 5
)

type orientationCitation struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	EndLine int    `json:"end_line"`
	Excerpt string `json:"excerpt"`
	SHA256  string `json:"sha256"`
	Reason  string `json:"reason"`
	score   int
}

type orientationCoverage struct {
	FilesScanned int  `json:"files_scanned"`
	BytesRead    int  `json:"bytes_read"`
	FilesSkipped int  `json:"files_skipped"`
	Truncated    bool `json:"truncated"`
}

type orientationResult struct {
	Topic          string                `json:"topic"`
	Path           string                `json:"path"`
	Method         string                `json:"method"`
	Entrypoints    []orientationCitation `json:"entrypoints"`
	Implementation []orientationCitation `json:"implementation"`
	Tests          []orientationCitation `json:"tests"`
	Gaps           []string              `json:"gaps"`
	Coverage       orientationCoverage   `json:"coverage"`
}

// orientProject offers cited starting points, without treating textual matches as
// a proven call graph. Every excerpt belongs to the exact hashed file contents.
func (e *Engine) orientProject(ctx context.Context, args map[string]any) (*ToolResult, error) {
	topic := strings.TrimSpace(strArg(args, "topic"))
	if topic == "" || len(topic) > 256 {
		return nil, &ErrWithSuggestion{Err: errors.New("topic must contain 1..256 bytes"), Suggestion: "provide a symbol, feature, or short topic", Code: ErrCodeInvalidArgs}
	}
	terms := orientationTerms(topic)
	if len(terms) == 0 {
		return nil, &ErrWithSuggestion{Err: errors.New("topic must contain letters or digits"), Suggestion: "provide a symbol or descriptive words", Code: ErrCodeInvalidArgs}
	}
	searchPath := strArg(args, "path")
	if searchPath == "" {
		searchPath = "."
	}
	resolved, err := e.checkPath(searchPath)
	if err != nil {
		return nil, err
	}
	info, err := e.rootedStat(resolved)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, &ErrWithSuggestion{Err: fmt.Errorf("not a directory: %s", searchPath), Suggestion: "choose a directory for path", Code: ErrCodeInvalidArgs}
	}
	rootPath, err := e.rootRelative(resolved)
	if err != nil {
		return nil, err
	}
	result := orientationResult{Topic: topic, Path: filepath.ToSlash(rootPath), Method: "lexical_candidates", Entrypoints: []orientationCitation{}, Implementation: []orientationCitation{}, Tests: []orientationCitation{}, Gaps: []string{}}
	capHit, err := walkNativeDir(ctx, e.root.FS(), rootPath, orientVisitLimit, func(_, path string, entry fs.DirEntry) error {
		return e.scanOrientationFile(ctx, path, entry, terms, &result)
	})
	if err != nil {
		return nil, err
	}
	result.Coverage.Truncated = result.Coverage.Truncated || capHit
	result.finish()
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return &ToolResult{Text: string(encoded), Meta: map[string]any{"method": result.Method, "truncated": result.Coverage.Truncated}}, nil
}

func (e *Engine) scanOrientationFile(ctx context.Context, path string, entry fs.DirEntry, terms []string, result *orientationResult) error {
	if entry.IsDir() || !entry.Type().IsRegular() || !orientationSource(path) {
		return nil
	}
	if result.Coverage.FilesScanned >= orientFileLimit || result.Coverage.BytesRead >= orientTotalBytes {
		result.Coverage.Truncated = true
		return fs.SkipAll
	}
	data, readable := e.readOrientationFile(path, &result.Coverage)
	if !readable {
		return nil
	}
	citation, category, found := orientationMatch(filepath.ToSlash(path), data, terms)
	if !found {
		return nil
	}
	switch category {
	case "entrypoint":
		result.Entrypoints = append(result.Entrypoints, citation)
	case "test":
		result.Tests = append(result.Tests, citation)
	default:
		result.Implementation = append(result.Implementation, citation)
	}
	return ctx.Err()
}

func (e *Engine) readOrientationFile(path string, coverage *orientationCoverage) ([]byte, bool) {
	abs, pathErr := e.checkPath(path)
	if pathErr != nil {
		coverage.FilesSkipped++
		return nil, false
	}
	data, _, readErr := e.rootedReadFile(abs, min(orientFileBytes, int64(orientTotalBytes-coverage.BytesRead)))
	if readErr != nil {
		coverage.FilesSkipped++
		return nil, false
	}
	coverage.FilesScanned++
	coverage.BytesRead += len(data)
	if strings.IndexByte(string(data), 0) >= 0 {
		coverage.FilesSkipped++
		return nil, false
	}
	return data, true
}

func (result *orientationResult) finish() {
	result.Entrypoints = orientationRank(result.Entrypoints)
	result.Implementation = orientationRank(result.Implementation)
	result.Tests = orientationRank(result.Tests)
	if len(result.Entrypoints) == 0 {
		result.Gaps = append(result.Gaps, "No entrypoint candidate matched within the inspected scope.")
	}
	if len(result.Implementation) == 0 {
		result.Gaps = append(result.Gaps, "No implementation candidate matched within the inspected scope.")
	}
	if len(result.Tests) == 0 {
		result.Gaps = append(result.Gaps, "No test candidate matched within the inspected scope.")
	}
	if result.Coverage.Truncated || result.Coverage.FilesSkipped > 0 {
		result.Gaps = append(result.Gaps, "Coverage is partial because traversal, file, byte, or readability limits excluded inputs. Narrow path to inspect another area.")
	}
	result.Gaps = append(result.Gaps, "Matches identify starting points. Call relationships and test coverage require semantic inspection.")
}

func orientationSource(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".py", ".rs", ".java", ".kt", ".swift", ".c", ".h", ".cc", ".cpp", ".cs", ".php", ".rb", ".lua", ".zig":
		return true
	default:
		return false
	}
}

func orientationTerms(topic string) []string {
	words := strings.FieldsFunc(strings.ToLower(topic), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	stop := map[string]bool{"a": true, "an": true, "the": true, "how": true, "does": true, "do": true, "to": true, "of": true, "in": true, "for": true, "and": true, "with": true}
	terms := []string{}
	for _, word := range words {
		if !stop[word] && !slices.Contains(terms, word) {
			terms = append(terms, word)
		}
	}
	return terms
}

func orientationCompact(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, text)
}

func orientationTest(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return strings.HasSuffix(base, "_test.go") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") || strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") || strings.Contains("/"+strings.ToLower(path), "/tests/") || strings.Contains("/"+strings.ToLower(path), "/__tests__/")
}

func orientationEntry(path, line string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(line))
	base := strings.ToLower(filepath.Base(path))
	return base == "main.go" || base == "main.py" || base == "__main__.py" || strings.Contains(trimmed, "func (e *engine) dispatch") || strings.HasPrefix(trimmed, "func run") || strings.HasPrefix(trimmed, "export ") || strings.HasPrefix(trimmed, "case ") || strings.Contains(trimmed, "{name:") || strings.Contains(trimmed, "@app.") || strings.Contains(trimmed, "@router.") || strings.Contains(trimmed, "app.get(") || strings.Contains(trimmed, "app.post(")
}

func orientationMatch(path string, data []byte, terms []string) (orientationCitation, string, bool) {
	lines := strings.Split(string(data), "\n")
	best, bestScore := -1, 0
	for index, line := range lines {
		score := orientationLineScore(path, line, terms)
		if score > bestScore {
			best, bestScore = index, score
		}
	}
	if best < 0 {
		return orientationCitation{}, "", false
	}
	category, reason := "implementation", "Source text matches the topic."
	if orientationTest(path) {
		category, reason = "test", "Test source matches the topic. Test coverage is unverified."
	} else if orientationEntry(path, lines[best]) {
		category, reason = "entrypoint", "A dispatch, export, route, or executable entrypoint line matches the topic."
	}
	start, end := max(0, best-1), min(len(lines), best+2)
	excerpt := strings.Join(lines[start:end], "\n")
	if len(excerpt) > 600 {
		excerpt = strings.ToValidUTF8(excerpt[:600], "�") + "…"
	}
	digest := sha256.Sum256(data)
	return orientationCitation{Path: path, Line: start + 1, EndLine: end, Excerpt: excerpt, SHA256: hex.EncodeToString(digest[:]), Reason: reason, score: bestScore}, category, true
}

func orientationLineScore(path, line string, terms []string) int {
	compact := orientationCompact(line)
	pathWords := orientationCompact(path)
	declaration := orientationDeclaration(line)
	identifier := orientationCompact(declaration)
	lineMatches, contextMatches, identifierMatches := orientationTermMatches(compact, pathWords, identifier, terms)
	// A filename alone cannot nominate unrelated contents.
	if lineMatches == 0 || contextMatches < min(2, len(terms)) {
		return 0
	}
	score := lineMatches*2 + contextMatches + identifierMatches*6
	for _, term := range terms {
		if strings.Contains(pathWords, term) {
			score += 2
		}
	}
	joined := strings.Join(terms, "")
	if strings.Contains(compact, joined) {
		score += 4
	}
	if strings.Contains(identifier, joined) {
		score += 8
	}
	if strings.Contains(pathWords, joined) {
		score += 2
	}
	if declaration != "" && orientationEntry(path, line) {
		score += 2
	}
	return score
}

func orientationTermMatches(compact, pathWords, identifier string, terms []string) (lineMatches, contextMatches, identifierMatches int) {
	for _, term := range terms {
		if strings.Contains(compact, term) {
			lineMatches++
		}
		if strings.Contains(compact, term) || strings.Contains(pathWords, term) {
			contextMatches++
		}
		if strings.Contains(identifier, term) {
			identifierMatches++
		}
	}
	return lineMatches, contextMatches, identifierMatches
}

// orientationDeclaration extracts common declaration names for ranking only.
// It deliberately makes no semantic relationship claims about these names.
func orientationDeclaration(line string) string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "export ")
	line = strings.TrimPrefix(line, "default ")
	line = strings.TrimPrefix(line, "async ")
	for _, prefix := range []string{"func ", "def ", "function ", "class ", "const ", "let ", "var ", "fn "} {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if strings.HasPrefix(rest, "(") {
			end := strings.IndexByte(rest, ')')
			if end < 0 {
				return ""
			}
			rest = strings.TrimSpace(rest[end+1:])
		}
		end := strings.IndexFunc(rest, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' })
		if end < 0 {
			return rest
		}
		return rest[:end]
	}
	return ""
}

func orientationRank(citations []orientationCitation) []orientationCitation {
	slices.SortFunc(citations, func(a, b orientationCitation) int {
		if a.score != b.score {
			return b.score - a.score
		}
		if a.Path != b.Path {
			return strings.Compare(a.Path, b.Path)
		}
		return a.Line - b.Line
	})
	return citations[:min(len(citations), orientCategoryLimit)]
}
