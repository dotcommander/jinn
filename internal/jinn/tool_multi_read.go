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

// multiReadResult is the top-level JSON structure returned by a batch read.
type multiReadResult struct {
	Excerpts        map[string][]readExcerpt  `json:"excerpts,omitempty"`
	Refs            map[string][]selectionRef `json:"span_refs,omitempty"`
	Files           map[string]string         `json:"files"`
	Images          map[string]string         `json:"images,omitempty"`
	Checksums       map[string]string         `json:"checksums,omitempty"`
	Unchanged       map[string]string         `json:"unchanged,omitempty"`
	Errors          map[string]multiReadError `json:"errors,omitempty"`
	Truncation      map[string]truncationInfo `json:"truncation,omitempty"`
	TruncatedGlobal bool                      `json:"truncated_global,omitempty"`
	NextCalls       []NextCall                `json:"next_calls,omitempty"`
}

// multiReadError describes a per-file failure within a batch read.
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

	batch := multiReadBatch{result: result}
	for index, raw := range rawFiles {
		entry, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		path, _ := entry["path"].(string)
		if path == "" {
			continue
		}
		page, mrErr := e.readMultiReadEntry(path, entry, multiReadSourceCapBytes-batch.sourceBytes, multiReadGlobalCapBytes-batch.totalBytes)
		if mrErr != nil {
			batch.result.Errors[path] = *mrErr
			continue
		}
		if !batch.addPage(path, entry, page) {
			batch.result.NextCalls = append(batch.result.NextCalls, NextCall{
				Tool: "read_file", Arguments: map[string]any{"files": rawFiles[index:]},
			})
			break
		}
	}
	return batch.result.toolResult(batch.imageBlocks)
}

type multiReadBatch struct {
	result      multiReadResult
	imageBlocks []ContentBlock
	totalBytes  int
	sourceBytes int64
}

func (batch *multiReadBatch) addPage(path string, entry map[string]any, page multiReadEntry) bool {
	if page.unchanged {
		batch.result.recordUnchanged(path, page.checksum)
		return true
	}
	batch.sourceBytes += page.used
	if page.image != nil {
		batch.imageBlocks = append(batch.imageBlocks, *page.image)
		batch.result.recordImage(path, page.image.MimeType)
		batch.result.recordChecksum(path, page.checksum, entry)
		return true
	}
	content, trunc := multiReadTextOutput(entry, page.text)
	size := len(content)
	for _, excerpt := range page.text.Excerpts {
		size += len(excerpt.Text)
	}
	if batch.totalBytes+size > multiReadGlobalCapBytes {
		batch.result.Errors[path] = multiReadError{
			Error:      fmt.Sprintf("global cap exceeded: aggregate output reached %d bytes (limit %d)", batch.totalBytes, multiReadGlobalCapBytes),
			Suggestion: "request fewer files per call or use start_line/end_line to read smaller slices",
			ErrorCode:  "global_cap_exceeded",
		}
		batch.result.TruncatedGlobal = true
		return false
	}
	if page.text.Excerpts != nil && page.text.Truncated && multiReadGlobalCapBytes-batch.totalBytes < readMaxBytes {
		batch.result.TruncatedGlobal = true
	}
	batch.totalBytes += size
	batch.result.recordTextPage(path, content, trunc, page.text)
	batch.result.recordChecksum(path, page.checksum, entry)
	return true
}

func (r *multiReadResult) recordTextPage(path, content string, trunc *truncationInfo, page *readContentResult) {
	r.recordText(path, content, trunc)
	if page.Excerpts != nil {
		if r.Excerpts == nil {
			r.Excerpts = make(map[string][]readExcerpt)
		}
		r.Excerpts[path] = page.Excerpts
		delete(r.Files, path)
	}
	if len(page.Refs) > 0 {
		if r.Refs == nil {
			r.Refs = make(map[string][]selectionRef)
		}
		r.Refs[path] = page.Refs
	}
}

func (r *multiReadResult) recordUnchanged(path, checksum string) {
	delete(r.Refs, path)
	delete(r.Excerpts, path)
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
	delete(r.Refs, path)
	delete(r.Excerpts, path)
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
	delete(r.Refs, path)
	if _, previouslyRanged := r.Excerpts[path]; previouslyRanged {
		delete(r.Truncation, path)
	}
	delete(r.Excerpts, path)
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
	if len(result.Files) == 0 && len(result.Excerpts) == 0 && len(result.Unchanged) == 0 && len(imageBlocks) == 0 {
		return nil, &ErrWithSuggestion{
			Err:        fmt.Errorf("all %d files failed", len(result.Errors)),
			Suggestion: "check file paths and permissions; use list_dir to verify files exist",
			Code:       ErrCodeInvalidArgs,
		}
	}

	// json.Marshal sorts map keys by default in Go, so output is deterministic.
	data, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("marshal batch read result: %w", err)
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

type multiReadEntry struct {
	text      *readContentResult
	image     *ContentBlock
	used      int64
	checksum  string
	unchanged bool
}

func (e *Engine) readMultiReadEntry(path string, entry map[string]any, remainingSource int64, remainingOutput int) (multiReadEntry, *multiReadError) {
	failed := func(err error) (multiReadEntry, *multiReadError) {
		detail := errToMultiRead(err)
		return multiReadEntry{}, &detail
	}
	resolved, err := e.checkPathForRead(path)
	if err != nil {
		return failed(err)
	}
	info, err := e.statForRead(resolved)
	if err != nil {
		return failed(err)
	}
	ifChecksum := strArg(entry, "if_checksum")
	if info.Size() > remainingSource && ifChecksum == "" {
		return multiReadSourceLimit()
	}

	_, ranged := entry["ranges"]
	if !ranged {
		if detected, isImage := e.detectIsImage(resolved, path); isImage {
			return e.readMultiReadImage(resolved, path, detected, multiReadImageRequest{
				size: info.Size(), remainingSource: remainingSource, ifChecksum: ifChecksum,
			})
		}
	}
	cr, err := e.readTextWindow(resolved, entry, checksumRequested(entry) || wantsSpanRefs(entry), remainingOutput)
	if err != nil {
		return failed(err)
	}
	if ifChecksum != "" && ifChecksum == cr.Checksum {
		return multiReadEntry{checksum: cr.Checksum, unchanged: true}, nil
	}
	if info.Size() > remainingSource {
		return multiReadSourceLimit()
	}
	return multiReadEntry{text: cr, used: info.Size(), checksum: cr.Checksum}, nil
}

type multiReadImageRequest struct {
	size            int64
	remainingSource int64
	ifChecksum      string
}

func (e *Engine) readMultiReadImage(resolved, path, detected string, request multiReadImageRequest) (multiReadEntry, *multiReadError) {
	if request.size > request.remainingSource {
		return multiReadSourceLimit()
	}
	args := map[string]any{"include_checksum": true, "if_checksum": request.ifChecksum}
	result, err := e.readImageFile(resolved, path, detected, args)
	if err != nil {
		detail := errToMultiRead(err)
		return multiReadEntry{}, &detail
	}
	if result.Text != "" {
		return multiReadEntry{checksum: request.ifChecksum, unchanged: true}, nil
	}
	checksum, _ := result.Meta["sha256"].(string)
	return multiReadEntry{image: &result.Content[0], used: request.size, checksum: checksum}, nil
}

func multiReadSourceLimit() (multiReadEntry, *multiReadError) {
	return multiReadEntry{}, &multiReadError{
		Error:      fmt.Sprintf("aggregate source cap exceeded: %d MiB", multiReadSourceCapBytes>>20),
		Suggestion: "request fewer or smaller files", ErrorCode: ErrCodeResourceLimit,
	}
}

func multiReadTextOutput(entry map[string]any, content *readContentResult) (string, *truncationInfo) {
	text := content.Content + content.ByteHint
	if content.Truncated {
		return text, content.truncation(entry)
	}
	return text, nil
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
