package jinn

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

func invalidSpanArgs(message string) error {
	return &ErrWithSuggestion{Err: fmt.Errorf("%s", message), Suggestion: "use target_ref with exactly one of new_text or source_ref", Code: ErrCodeInvalidArgs}
}

func parseSpanRef(value any, name string) (spanRef, error) {
	var ref spanRef
	encoded, err := json.Marshal(value)
	if err != nil {
		return ref, invalidSpanArgs(name + " must be a span reference")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(encoded, &fields) != nil || fields == nil || json.Unmarshal(encoded, &ref) != nil {
		return ref, invalidSpanArgs(name + " must be a span reference")
	}
	for _, key := range []string{"path", "sha256", "start_byte", "end_byte", "start_line", "end_line"} {
		if raw, ok := fields[key]; !ok || string(raw) == "null" {
			return ref, invalidSpanArgs(name + " requires " + key)
		}
	}
	if err := validateSpanRefShape(ref, name); err != nil {
		return ref, err
	}
	return ref, nil
}

func validateSpanRefShape(ref spanRef, name string) error {
	digest, err := hex.DecodeString(ref.SHA256)
	if err != nil || len(digest) != 32 {
		return invalidSpanArgs(name + " has an invalid checksum or span")
	}
	if ref.StartByte < 0 || ref.EndByte < ref.StartByte || ref.StartLine < 1 || ref.EndLine < ref.StartLine {
		return invalidSpanArgs(name + " has an invalid checksum or span")
	}
	clean := filepath.Clean(ref.Path)
	if ref.Path == "" || filepath.IsAbs(ref.Path) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return invalidSpanArgs(name + " path must be workspace-relative")
	}
	return nil
}

func staleSpanError(ref spanRef, role string) error {
	next := &NextCall{Tool: "read_file", Arguments: map[string]any{
		"path": ref.Path, "start_line": ref.StartLine, "end_line": ref.EndLine, "include_span_refs": true,
	}}
	return &ErrWithSuggestion{
		Err:        fmt.Errorf("stale %s reference: %s changed since read", role, ref.Path),
		Suggestion: "re-read the original window and reconsider the edit", Code: ErrCodeStaleFile, NextCall: next,
	}
}

func (e *Engine) resolveSpanPath(ref spanRef, role string) (string, error) {
	var resolved string
	var err error
	if role == "target" {
		resolved, err = e.checkPathForMutation(ref.Path)
	} else {
		resolved, err = e.checkPathForRead(ref.Path)
	}
	if err != nil {
		return "", err
	}
	// References always belong to the workspace, including read-only sources.
	if _, err := e.rootRelative(resolved); err != nil {
		return "", outsideWorkdirErr(ref.Path)
	}
	return resolved, nil
}

type spanEditRequest struct {
	target, source         spanRef
	targetPath, sourcePath string
	newText, position      string
}

func (e *Engine) editFileSpan(args map[string]interface{}) (*ToolResult, error) {
	target, err := parseSpanRef(args["target_ref"], "target_ref")
	if err != nil {
		return nil, err
	}
	for _, incompatible := range []string{"path", "old_text", "if_checksum", "fuzzy_indent"} {
		if _, ok := args[incompatible]; ok {
			return nil, invalidSpanArgs(incompatible + " cannot accompany target_ref")
		}
	}
	textValue, hasText := args["new_text"]
	newText, validText := textValue.(string)
	if hasText && !validText {
		return nil, invalidSpanArgs("new_text must be a string")
	}
	sourceValue, hasSource := args["source_ref"]
	if hasText == hasSource {
		return nil, invalidSpanArgs("provide exactly one of new_text or source_ref")
	}
	position := strArg(args, "position")
	if position == "" {
		position = "replace"
	}
	if position != "replace" && position != "before" && position != "after" {
		return nil, invalidSpanArgs("position must be replace, before, or after")
	}
	resolved, err := e.checkPathForMutation(target.Path)
	if err != nil {
		return nil, err
	}
	locks := []string{resolved}
	var source spanRef
	var sourcePath string
	if hasSource {
		source, err = parseSpanRef(sourceValue, "source_ref")
		if err != nil {
			return nil, err
		}
		var pathErr error
		sourcePath, pathErr = e.checkPathForRead(source.Path)
		if pathErr != nil {
			return nil, pathErr
		}
		locks = append(locks, sourcePath)
	}
	edit := spanEditRequest{target: target, source: source, targetPath: resolved, sourcePath: sourcePath, newText: newText, position: position}
	var result *ToolResult
	err = e.withTargetLocks(locks, func() error {
		var editErr error
		result, editErr = e.editSpanLocked(args, edit)
		return editErr
	})
	return result, err
}

func (e *Engine) editSpanLocked(args map[string]interface{}, edit spanEditRequest) (*ToolResult, error) {
	target, source := edit.target, edit.source
	targetPath, sourcePath := edit.targetPath, edit.sourcePath
	newText := edit.newText
	data, err := e.loadLockedSpan(target, "target", targetPath)
	if err != nil {
		return nil, err
	}
	checkInputs := func() error {
		return e.recheckSpanVersion(target, "target", targetPath)
	}
	if sourcePath != "" {
		sourceData, sourceErr := e.loadSpanSource(source, sourcePath, targetPath, data)
		if sourceErr != nil {
			return nil, sourceErr
		}
		newText = string(sourceData[source.StartByte:source.EndByte])
		checkInputs = func() error {
			return e.recheckSpanInputs(target, source, targetPath, sourcePath)
		}
	}
	start, end := target.StartByte, target.EndByte
	if edit.position == "before" {
		end = start
	}
	if edit.position == "after" {
		start = end
	}
	updated := string(data[:start]) + newText + string(data[end:])
	if updated == string(data) {
		return nil, &ErrWithSuggestion{Err: errors.New("edit produced no changes"), Suggestion: "provide replacement bytes that change the selected span", Code: ErrCodeEditNoChange}
	}
	info := matchInfo{startLine: strings.Count(string(data[:start]), "\n") + 1, endLine: strings.Count(string(data[:end]), "\n") + 1}
	boundedDiff := spanEditDiff(string(data), updated, target.Path, info)
	details := singleEditDetails(boundedDiff, info, false, newText)
	if boolArg(args, "dry_run") {
		return &ToolResult{Text: boundedDiff, Meta: map[string]any{"edit": details}}, nil
	}
	id, err := e.snapshotAndPublishChecked("edit_file", preparedWrite{resolved: targetPath, path: target.Path, preContent: data, updated: updated}, nil, nil, checkInputs)
	if err != nil {
		return nil, err
	}
	return &ToolResult{
		Text: e.editResultText(editResultParams{resolved: targetPath, path: target.Path, oldText: string(data[start:end]), newText: newText, info: info, showContext: intArg(args, "show_context", 0)}),
		Meta: map[string]any{"edit": details, "undo_id": id},
	}, nil
}

func (e *Engine) loadSpanSource(source spanRef, sourcePath, targetPath string, targetData []byte) ([]byte, error) {
	if sourcePath != targetPath {
		return e.loadLockedSpan(source, "source", sourcePath)
	}
	if err := e.validateLockedSpanPath(source, "source", sourcePath); err != nil {
		return nil, err
	}
	if err := validateSpanBytes(source, "source", targetData); err != nil {
		return nil, err
	}
	return targetData, nil
}

func (e *Engine) recheckSpanInputs(target, source spanRef, targetPath, sourcePath string) error {
	if err := e.recheckSpanVersion(target, "target", targetPath); err != nil {
		return err
	}
	if sourcePath == targetPath {
		return e.validateLockedSpanPath(source, "source", sourcePath)
	}
	return e.recheckSpanVersion(source, "source", sourcePath)
}
