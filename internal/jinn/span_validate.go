package jinn

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

// validateSpanBytes binds both the byte span and its recovery window to the
// original full lines. Only an empty file has a zero-length selection.
func validateSpanBytes(ref spanRef, role string, data []byte) error {
	if verifyChecksum(ref.SHA256, ref.Path, data, true) != nil {
		return staleSpanError(ref, role)
	}
	start, end := ref.StartByte, ref.EndByte
	if start < 0 || end < start || end > int64(len(data)) {
		return invalidSpanArgs(role + " reference span exceeds file length")
	}
	if len(data) == 0 && start == 0 && end == 0 && ref.StartLine == 1 && ref.EndLine == 1 {
		return nil
	}
	if !spanSelectsFullLines(data, start, end) {
		return invalidSpanArgs(role + " reference must select full lines")
	}
	startLine := bytes.Count(data[:start], []byte{'\n'}) + 1
	endLine := startLine + bytes.Count(data[start:end], []byte{'\n'})
	if data[end-1] == '\n' {
		endLine--
	}
	if startLine != ref.StartLine || endLine != ref.EndLine {
		return invalidSpanArgs(role + " reference line bounds do not match its byte span")
	}
	return nil
}

func spanSelectsFullLines(data []byte, start, end int64) bool {
	if start == end {
		return false
	}
	if start > 0 && data[start-1] != '\n' {
		return false
	}
	return end == int64(len(data)) || data[end-1] == '\n'
}

func (e *Engine) validateLockedSpanPath(ref spanRef, role, expectedPath string) error {
	resolved, err := e.resolveSpanPath(ref, role)
	if err != nil {
		return err
	}
	if resolved != expectedPath {
		return staleSpanError(ref, role)
	}
	return nil
}

func (e *Engine) loadLockedSpan(ref spanRef, role, expectedPath string) ([]byte, error) {
	if err := e.validateLockedSpanPath(ref, role, expectedPath); err != nil {
		return nil, err
	}
	data, _, err := e.readRegularFile(expectedPath, maxFileSize)
	if os.IsNotExist(err) {
		return nil, staleSpanError(ref, role)
	}
	if err != nil {
		return nil, err
	}
	if err := validateSpanBytes(ref, role, data); err != nil {
		return nil, err
	}
	return data, nil
}

func (e *Engine) recheckSpanVersion(ref spanRef, role, expectedPath string) error {
	if err := e.validateLockedSpanPath(ref, role, expectedPath); err != nil {
		return err
	}
	digest, exists, err := e.streamFileSHA256(expectedPath)
	if err != nil {
		return err
	}
	if !exists || !strings.EqualFold(digest, ref.SHA256) {
		return staleSpanError(ref, role)
	}
	return nil
}

func spanEditDiff(old, updated, path string, info matchInfo) string {
	diff := generateEditDiff(old, updated, path, info, "", "", 3).Diff
	if strings.TrimSuffix(old, "\n") == strings.TrimSuffix(updated, "\n") && old != updated {
		line := strings.Count(strings.TrimSuffix(old, "\n"), "\n") + 1
		last := strings.TrimSuffix(old, "\n")
		if index := strings.LastIndexByte(last, '\n'); index >= 0 {
			last = last[index+1:]
		}
		var out strings.Builder
		fmt.Fprintf(&out, "--- %s\n+++ %s\n@@ -%d,1 +%d,1 @@\n- %s\n", path, path, line, line, last)
		if !strings.HasSuffix(old, "\n") {
			out.WriteString("\\ No newline at end of file\n")
		}
		fmt.Fprintf(&out, "+ %s\n", last)
		if !strings.HasSuffix(updated, "\n") {
			out.WriteString("\\ No newline at end of file\n")
		}
		diff = out.String()
	}
	const marker = "\n[diff truncated]"
	limit := DefaultMaxBytes - len(marker)
	truncated := false
	if len(diff) > limit {
		for limit > 0 && !utf8.RuneStart(diff[limit]) {
			limit--
		}
		diff = diff[:limit]
		truncated = true
	}
	lines := strings.Split(diff, "\n")
	if len(lines) > DefaultMaxLines-1 {
		diff = strings.Join(lines[:DefaultMaxLines-1], "\n")
		truncated = true
	}
	if truncated {
		diff += marker
	}
	return diff
}
