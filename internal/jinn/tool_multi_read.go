package jinn

import (
	"encoding/json"
	"errors"
	"fmt"
)

// multiReadMaxFiles is the maximum number of files accepted in a single call.
const multiReadMaxFiles = 20

// multiReadGlobalCapBytes is the aggregate byte budget across all files in one call.
// Per-file cap (~50 KB) from readFileContent is a separate, independent guard.
const multiReadGlobalCapBytes = 512 * 1024 // 512 KB total

const multiReadSourceCapBytes = 100 << 20

// multiReadResult is the top-level JSON structure returned by multi_read.
type multiReadResult struct {
	Files           map[string]string         `json:"files"`
	Images          map[string]string         `json:"images,omitempty"`
	Checksums       map[string]string         `json:"checksums,omitempty"`
	Unchanged       map[string]string         `json:"unchanged,omitempty"`
	Errors          map[string]multiReadError `json:"errors,omitempty"`
	Truncation      map[string]truncationInfo `json:"truncation,omitempty"`
	TruncatedGlobal bool                      `json:"truncated_global,omitempty"`
	NextCalls       []NextCall                `json:"next_calls,omitempty"`
}

// multiReadError describes a per-file failure within a multi_read call.
type multiReadError struct {
	Error      string `json:"error"`
	Suggestion string `json:"suggestion,omitempty"`
	ErrorCode  string `json:"error_code,omitempty"`
}

func (e *Engine) multiRead(args map[string]interface{}) (*ToolResult, error) {
	// 1. Parse files array.
	rawFiles, err := parseMultiReadFiles(args)
	if err != nil {
		return nil, err
	}

	result := multiReadResult{
		Files:      make(map[string]string, len(rawFiles)),
		Errors:     make(map[string]multiReadError),
		Truncation: make(map[string]truncationInfo),
	}

	var imageBlocks []ContentBlock
	var totalBytes int
	var sourceBytes int64
	for index, raw := range rawFiles {
		entry, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		path, _ := entry["path"].(string)
		if path == "" {
			continue
		}

		content, image, trunc, used, checksum, unchanged, mrErr := e.readMultiReadEntry(path, entry, multiReadSourceCapBytes-sourceBytes)
		if mrErr != nil {
			result.Errors[path] = *mrErr
			continue
		}
		if unchanged {
			result.recordUnchanged(path, checksum)
			continue
		}
		sourceBytes += used
		if image != nil {
			// Images bypass the text-byte budget.
			imageBlocks = append(imageBlocks, *image)
			result.recordImage(path, image.MimeType)
			result.recordChecksum(path, checksum, entry)
			continue
		}

		// Success: check global byte budget before adding to result.
		if totalBytes+len(content) > multiReadGlobalCapBytes {
			result.Errors[path] = multiReadError{
				Error:      fmt.Sprintf("global cap exceeded: aggregate output reached %d bytes (limit %d)", totalBytes, multiReadGlobalCapBytes),
				Suggestion: "request fewer files per call or use start_line/end_line to read smaller slices",
				ErrorCode:  "global_cap_exceeded",
			}
			result.TruncatedGlobal = true
			result.NextCalls = append(result.NextCalls, NextCall{
				Tool:      "multi_read",
				Arguments: map[string]any{"files": rawFiles[index:]},
			})
			break
		}
		totalBytes += len(content)
		result.recordText(path, content, trunc)
		result.recordChecksum(path, checksum, entry)
	}

	return result.toolResult(imageBlocks)
}

func (r *multiReadResult) recordUnchanged(path, checksum string) {
	if r.Unchanged == nil {
		r.Unchanged = make(map[string]string)
	}
	r.Unchanged[path] = checksum
	delete(r.Files, path)
	delete(r.Images, path)
	delete(r.Checksums, path)
	delete(r.Truncation, path)
}

func (r *multiReadResult) recordImage(path, mime string) {
	if r.Images == nil {
		r.Images = make(map[string]string)
	}
	r.Images[path] = mime
	delete(r.Files, path)
	delete(r.Unchanged, path)
	delete(r.Checksums, path)
	delete(r.Truncation, path)
}

func (r *multiReadResult) recordChecksum(path, checksum string, entry map[string]any) {
	if include, _ := entry["include_checksum"].(bool); include {
		if r.Checksums == nil {
			r.Checksums = make(map[string]string)
		}
		r.Checksums[path] = checksum
	}
}

func (r *multiReadResult) recordText(path, content string, trunc *truncationInfo) {
	r.Files[path] = content
	delete(r.Unchanged, path)
	delete(r.Checksums, path)

	if trunc != nil {
		r.Truncation[path] = *trunc
		if trunc.NextCall != nil {
			r.NextCalls = append(r.NextCalls, *trunc.NextCall)
		}
	}
}

func (result *multiReadResult) toolResult(imageBlocks []ContentBlock) (*ToolResult, error) {
	// If ALL files failed, return a top-level error.
	if len(result.Files) == 0 && len(result.Unchanged) == 0 && len(imageBlocks) == 0 {
		return nil, &ErrWithSuggestion{
			Err:        fmt.Errorf("all %d files failed", len(result.Errors)),
			Suggestion: "check file paths and permissions; use list_dir to verify files exist",
			Code:       ErrCodeInvalidArgs,
		}
	}

	// json.Marshal sorts map keys by default in Go, so output is deterministic.
	data, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("marshal multi_read result: %w", err)
	}

	if len(imageBlocks) == 0 {
		return textResult(string(data)), nil
	}
	blocks := append([]ContentBlock{{Type: "text", Text: string(data)}}, imageBlocks...)
	return &ToolResult{Content: blocks}, nil
}

// parseMultiReadFiles validates the files argument and returns the raw entries.
func parseMultiReadFiles(args map[string]interface{}) ([]interface{}, error) {
	rawFiles, ok := args["files"].([]interface{})
	if !ok || len(rawFiles) == 0 {
		return nil, &ErrWithSuggestion{
			Err:        fmt.Errorf("files must be a non-empty array (1-%d items)", multiReadMaxFiles),
			Suggestion: `valid shape: {"files":[{"path":"..."}]} (1-20 files)`,
			Code:       ErrCodeInvalidArgs,
		}
	}
	if len(rawFiles) > multiReadMaxFiles {
		return nil, &ErrWithSuggestion{
			Err:        fmt.Errorf("too many files requested: %d (max %d)", len(rawFiles), multiReadMaxFiles),
			Suggestion: fmt.Sprintf(`valid shape: {"files":[{"path":"..."}]} (max %d files); split into batches`, multiReadMaxFiles),
			Code:       ErrCodeInvalidArgs,
		}
	}
	return rawFiles, nil
}

// readMultiReadEntry validates one file request, performs sandbox + image checks,
// and delegates to readFileContent. It returns the file content (with byte hint
// appended), truncation info if any, or a per-file error to record.
//
//nolint:revive // result fields preserve the established multi-read partial-success contract.
func (e *Engine) readMultiReadEntry(path string, entry map[string]interface{}, remainingSource int64) (string, *ContentBlock, *truncationInfo, int64, string, bool, *multiReadError) {
	// Build per-file args for readFileContent.
	perFileArgs := make(map[string]interface{})
	for _, key := range []string{"start_line", "end_line", "tail", "line_numbers", "truncate", "include_checksum", "if_checksum"} {
		if v, exists := entry[key]; exists {
			perFileArgs[key] = v
		}
	}

	// Sandbox validation.
	resolved, err := e.checkPathForRead(path)
	if err != nil {
		mrErr := errToMultiRead(err)
		return "", nil, nil, 0, "", false, &mrErr
	}
	info, err := e.statForRead(resolved)
	if err != nil {
		mrErr := errToMultiRead(err)
		return "", nil, nil, 0, "", false, &mrErr
	}
	ifChecksum, _ := perFileArgs["if_checksum"].(string)
	if info.Size() > remainingSource && ifChecksum == "" {
		return "", nil, nil, 0, "", false, &multiReadError{Error: fmt.Sprintf("aggregate source cap exceeded: %d MiB", multiReadSourceCapBytes>>20), Suggestion: "request fewer or smaller files", ErrorCode: ErrCodeResourceLimit}
	}

	// Image/binary detection via the shared detector (same as readFile).
	if detected, isImage := e.detectIsImage(resolved, path); isImage {
		if info.Size() > remainingSource {
			return "", nil, nil, 0, "", false, &multiReadError{Error: fmt.Sprintf("aggregate source cap exceeded: %d MiB", multiReadSourceCapBytes>>20), Suggestion: "request fewer or smaller files", ErrorCode: ErrCodeResourceLimit}
		}
		perFileArgs["include_checksum"] = true
		imageResult, imageErr := e.readImageFile(resolved, path, detected, perFileArgs)
		if imageErr != nil {
			mrErr := errToMultiRead(imageErr)
			return "", nil, nil, 0, "", false, &mrErr
		}
		if imageResult.Text != "" {
			return "", nil, nil, 0, ifChecksum, true, nil
		}
		checksum, _ := imageResult.Meta["sha256"].(string)
		return "", &imageResult.Content[0], nil, info.Size(), checksum, false, nil
	}

	// Delegate to shared content reader.
	cr, err := e.readFileContent(resolved, perFileArgs, false)
	if err != nil {
		mrErr := errToMultiRead(err)
		return "", nil, nil, 0, "", false, &mrErr
	}
	if ifChecksum != "" && ifChecksum == cr.Checksum {
		return "", nil, nil, 0, cr.Checksum, true, nil
	}
	if info.Size() > remainingSource {
		return "", nil, nil, 0, "", false, &multiReadError{Error: fmt.Sprintf("aggregate source cap exceeded: %d MiB", multiReadSourceCapBytes>>20), Suggestion: "request fewer or smaller files", ErrorCode: ErrCodeResourceLimit}
	}

	content, trunc := multiReadTextOutput(entry, cr)
	return content, nil, trunc, info.Size(), cr.Checksum, false, nil
}

func multiReadTextOutput(entry map[string]any, content *readContentResult) (string, *truncationInfo) {
	text := content.Content + content.ByteHint
	if !content.Truncated {
		return text, nil
	}
	return text, &truncationInfo{
		Truncated: true, TotalLines: content.TotalLines, OutputLines: content.OutputLines,
		NextCall: readNextCall(entry, content.NextLine),
	}
}

// errToMultiRead converts an error (typically ErrWithSuggestion) to a multiReadError.
func errToMultiRead(err error) multiReadError {
	var sErr *ErrWithSuggestion
	if errors.As(err, &sErr) {
		return multiReadError{
			Error:      sErr.Err.Error(),
			Suggestion: sErr.Suggestion,
			ErrorCode:  sErr.Code,
		}
	}
	return multiReadError{
		Error: err.Error(),
	}
}
