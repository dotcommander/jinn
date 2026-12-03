package jinn

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

func (e *Engine) readFile(args map[string]interface{}) (*ToolResult, error) {
	path, _ := args["path"].(string)
	resolved, err := e.checkPathForRead(path)
	if err != nil {
		return nil, wrapBlockedReadErr(err)
	}
	if _, statErr := e.statForRead(resolved); statErr != nil {
		return nil, statErr
	}

	// Ranged text reads sniff the buffered stream and scan the file in one pass.
	if _, ranged := args["ranges"]; ranged {
		return e.readTextFile(resolved, args)
	}
	// Image detection: single source of truth in detectIsImage.
	detected, isImage := e.detectIsImage(resolved, resolved)
	if isImage {
		return e.readImageFile(resolved, path, detected, args)
	}

	return e.readTextFile(resolved, args)
}

// wrapBlockedReadErr re-wraps a path-check error with the "blocked:" prefix for
// backward compat, preserving any ErrWithSuggestion's suggestion and Code.
func wrapBlockedReadErr(err error) error {
	var sErr *ErrWithSuggestion
	if errors.As(err, &sErr) {
		code := sErr.Code
		if code == "" {
			code = ErrCodePathOutsideSandbox
		}
		return &ErrWithSuggestion{
			Err:        fmt.Errorf("blocked: %w", sErr.Err),
			Suggestion: sErr.Suggestion,
			Code:       code,
		}
	}
	return &ErrWithSuggestion{
		Err:        fmt.Errorf("blocked: %w", err),
		Suggestion: "path is blocked by sandbox policy; supply a path inside the workdir",
		Code:       ErrCodePathOutsideSandbox,
	}
}

// readTextFile delegates to the shared content reader, applies the binary
// fallback, and assembles the final ToolResult with truncation metadata and an
// optional checksum.
func (e *Engine) readTextFile(resolved string, args map[string]interface{}) (*ToolResult, error) {
	result, err := e.readFileContent(resolved, args, shouldComputeChecksum(args))
	if err != nil {
		checksum := ""
		if result != nil {
			checksum = result.Checksum
		}
		return binaryFallbackOrErr(err, checksum)
	}

	if ifChecksum, ok := args["if_checksum"].(string); ok && ifChecksum != "" {
		if ifChecksum == result.Checksum {
			return &ToolResult{
				Text: fmt.Sprintf(`{"unchanged":true,"path":%q,"checksum":%q}`, resolved, result.Checksum),
			}, nil
		}
	}

	// The digest is always computed by the streaming read; the include_checksum
	// flag only controls whether the caller sees it in the result.
	surface := result.Checksum
	if !shouldComputeChecksum(args) {
		surface = ""
	}

	// Build final text: content + byte/window hint.
	text := result.Content
	if result.ByteHint != "" {
		text += result.ByteHint
	}

	out := &ToolResult{Text: text, Meta: map[string]any{}}
	if result.Excerpts != nil {
		out.Meta["excerpts"] = result.Excerpts
	}
	if len(result.Refs) > 0 {
		out.Meta["span_refs"] = result.Refs
	}
	if result.Truncated {
		trunc := result.truncation(args)
		out.Meta["truncation"] = *trunc
		if trunc.NextCall != nil {
			out.Meta["next_call"] = trunc.NextCall
		}
	}
	if len(out.Meta) == 0 {
		out.Meta = nil
	}
	return withChecksum(out, surface), nil
}

func wantsSpanRefs(args map[string]any) bool {
	refs, _ := args["include_span_refs"].(bool)
	return refs
}

func (r *readContentResult) truncation(args map[string]any) *truncationInfo {
	next := r.NextCall
	if next == nil {
		next = readNextCall(args, r.NextLine)
	}
	return &truncationInfo{Truncated: true, TotalLines: r.TotalLines, OutputLines: r.OutputLines,
		NextCall: next, NextOffset: r.NextOffset, NextColumn: r.NextColumn}
}

func readNextCall(args map[string]interface{}, nextLine int) *NextCall {
	if nextLine <= 0 {
		return nil
	}
	path := strArg(args, "path")
	arguments := map[string]any{"path": path, "start_line": nextLine}
	startLine := intArg(args, "start_line", 1)
	if endLine := intArg(args, "end_line", 0); endLine >= startLine {
		if endLine < nextLine {
			endLine = nextLine + endLine - startLine
		}
		arguments["end_line"] = endLine
	}
	for _, key := range []string{"line_numbers", "truncate", "include_span_refs"} {
		if value, ok := args[key]; ok {
			arguments[key] = value
		}
	}
	return &NextCall{Tool: "read_file", Arguments: arguments}
}

// readImageFile reads an image file and returns it as a base64 image block,
// recording it in the tracker and attaching a checksum when requested.
func (e *Engine) readImageFile(resolved, path, detected string, args map[string]interface{}) (*ToolResult, error) {
	data, info, rerr := e.readRegularFile(resolved, maxFileSize)
	if rerr != nil {
		if os.IsPermission(rerr) {
			return nil, permissionDeniedErr(path)
		}
		return nil, rerr
	}

	if info != nil {
		e.tracker.record(resolved, info.ModTime(), info.Size())
	}

	var checksum string
	if checksumRequested(args) {
		h := sha256.Sum256(data)
		checksum = hex.EncodeToString(h[:])
	}
	if ifChecksum, _ := args["if_checksum"].(string); ifChecksum != "" && ifChecksum == checksum {
		return &ToolResult{Text: fmt.Sprintf(`{"unchanged":true,"path":%q,"checksum":%q}`, resolved, checksum)}, nil
	}

	mime := "image/svg+xml"
	if strings.HasPrefix(detected, "image/") {
		mime = detected
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	return withChecksum(&ToolResult{
		Content: []ContentBlock{{
			Type:     "image",
			Data:     encoded,
			MimeType: mime,
		}},
	}, checksum), nil
}

// checksumRequested returns true when any checksum-relevant input requires a file
// read.
func checksumRequested(args map[string]interface{}) bool {
	if inc, ok := args["include_checksum"].(bool); ok && inc {
		return true
	}
	if ifChecksum, _ := args["if_checksum"].(string); ifChecksum != "" {
		return true
	}
	return false
}

// binaryFallbackOrErr converts the binary-file ErrWithSuggestion from
// readFileContent into a backward-compatible bracketed text result; any other
// error is returned unchanged.
func binaryFallbackOrErr(err error, checksum string) (*ToolResult, error) {
	var sErr *ErrWithSuggestion
	if errors.As(err, &sErr) && sErr.Code == ErrCodeBinaryFile && strings.HasPrefix(sErr.Err.Error(), "binary file:") {
		return withChecksum(textResult(fmt.Sprintf("[%s — %s]", sErr.Err.Error(), sErr.Suggestion)), checksum), nil
	}
	return nil, err
}

// shouldComputeChecksum is a local alias for checksumRequested to keep caller intent clear.
func shouldComputeChecksum(args map[string]interface{}) bool {
	return checksumRequested(args)
}

// withChecksum adds a SHA-256 checksum to a ToolResult's Meta map.
// If checksum is empty, the result is returned unchanged.
func withChecksum(tr *ToolResult, checksum string) *ToolResult {
	if checksum == "" {
		return tr
	}
	if tr.Meta == nil {
		tr.Meta = map[string]any{}
	}
	tr.Meta["sha256"] = checksum
	return tr
}
