package jinn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (e *Engine) prepareProposal(args map[string]any) (*changeProposalRecord, error) {
	raw, ok := args["files"].([]any)
	if !ok || len(raw) == 0 || len(raw) > proposalMaxFiles {
		return nil, proposalError(ErrCodeInvalidArgs, "files must contain 1..100 existing-file replacements")
	}
	files, err := e.captureProposalTargets(raw)
	if err != nil {
		return nil, err
	}
	if err = e.captureProposalInputs(args, files, len(raw)); err != nil {
		return nil, err
	}
	if len(files) > proposalMaxFiles {
		return nil, proposalError(ErrCodeResourceLimit, "proposal exceeds 100 captured files")
	}
	ordered := make([]proposalFile, 0, len(files))
	for _, file := range files {
		ordered = append(ordered, file)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	id, err := newProposalID()
	if err != nil {
		return nil, err
	}
	record := &changeProposalRecord{Version: 1, ID: id, Workspace: e.workDir, CreatedAt: time.Now().UTC(), State: "prepared", Files: ordered, ManifestSHA256: proposalManifest(ordered)}
	if err := e.saveProposal(record); err != nil {
		return nil, err
	}
	return record, nil
}

func (e *Engine) captureProposalFile(path string, target bool) (proposalFile, error) {
	resolved, err := e.checkPathForMutation(path)
	if err != nil {
		return proposalFile{}, err
	}
	data, info, err := e.rootedReadFile(resolved, historyMaxBlobBytes)
	if err != nil {
		return proposalFile{}, err
	}
	rel, err := e.rootRelative(resolved)
	if err != nil {
		return proposalFile{}, err
	}
	return proposalFile{Path: filepath.ToSlash(rel), Before: data, Content: data, BeforeSHA256: sha256HexBytes(data), AfterSHA256: sha256HexBytes(data), Mode: uint32(info.Mode().Perm()), Target: target}, nil
}

func (e *Engine) proposalResult(record *changeProposalRecord) (*ToolResult, error) {
	manifest := make([]map[string]any, 0, len(record.Files))
	for _, file := range record.Files {
		entry := map[string]any{"path": file.Path, "before_sha256": file.BeforeSHA256, "after_sha256": file.AfterSHA256, "target": file.Target}
		if file.Target {
			entry["diff"] = proposalFileDiff(file)
		}
		manifest = append(manifest, entry)
	}
	view := map[string]any{"proposal_id": record.ID, "state": record.State, "manifest_sha256": record.ManifestSHA256, "receipt_request_id": "proposal-" + record.ID, "files": manifest, "check": record.Check, "applied": record.Applied, "failure": record.Failure}
	if record.State == "applying" || record.State == "failed" || record.State == "applied" {
		receipt, err := e.loadMutationReceipt("proposal-" + record.ID)
		if err != nil {
			view["publication_receipt_error"] = err.Error()
		} else {
			view["publication_receipt"] = receipt
		}
	}
	data, err := json.Marshal(view)
	if err != nil {
		return nil, err
	}
	return &ToolResult{Text: string(data), Meta: map[string]any{"proposal_id": record.ID, "state": record.State, "manifest_sha256": record.ManifestSHA256}}, nil
}

func (e *Engine) captureProposalTarget(value any) (proposalFile, error) {
	entry, ok := value.(map[string]any)
	if !ok {
		return proposalFile{}, proposalError(ErrCodeInvalidArgs, "invalid proposal file entry")
	}
	content, ok := entry["content"].(string)
	if !ok {
		return proposalFile{}, proposalError(ErrCodeInvalidArgs, "proposal content must be a string")
	}
	if strArg(entry, "if_checksum") == "" {
		return proposalFile{}, proposalError(ErrCodeInvalidArgs, "proposal target requires if_checksum")
	}
	file, err := e.captureProposalFile(strArg(entry, "path"), true)
	if err != nil {
		return proposalFile{}, err
	}
	if err := verifyChecksum(strArg(entry, "if_checksum"), file.Path, file.Before, true); err != nil {
		return proposalFile{}, err
	}
	file.Content = []byte(content)
	file.AfterSHA256 = sha256HexBytes(file.Content)
	return file, nil
}

func (e *Engine) captureProposalTargets(raw []any) (map[string]proposalFile, error) {
	files := make(map[string]proposalFile)
	var total int
	for _, value := range raw {
		file, err := e.captureProposalTarget(value)
		if err != nil {
			return nil, err
		}
		if _, exists := files[file.Path]; exists {
			return nil, proposalError(ErrCodeInvalidArgs, "duplicate proposal target")
		}
		if len(file.Content) > historyMaxBlobBytes {
			return nil, proposalError(ErrCodeResourceLimit, "proposal target exceeds file limit")
		}
		if len(file.Before)+len(file.Content) > proposalMaxBytes-total {
			return nil, proposalError(ErrCodeResourceLimit, "proposal captured bytes exceed limit")
		}
		total += len(file.Before) + len(file.Content)
		files[file.Path] = file
	}
	return files, nil
}

func (e *Engine) captureProposalInputs(args map[string]any, files map[string]proposalFile, targetCount int) error {
	input, exists := args["inputs"]
	if !exists {
		return nil
	}
	inputs, ok := input.([]any)
	if !ok {
		return proposalError(ErrCodeInvalidArgs, "inputs must be an array of file paths")
	}
	if len(inputs)+targetCount > proposalMaxFiles {
		return proposalError(ErrCodeResourceLimit, "proposal exceeds 100 captured files")
	}
	var total int
	for _, file := range files {
		total += len(file.Before) + len(file.Content)
	}
	for _, rawPath := range inputs {
		path, ok := rawPath.(string)
		if !ok {
			return proposalError(ErrCodeInvalidArgs, "input path must be a string")
		}
		file, err := e.captureProposalFile(path, false)
		if err != nil {
			return err
		}
		if _, exists := files[file.Path]; exists {
			continue
		}
		if 2*len(file.Before) > proposalMaxBytes-total {
			return proposalError(ErrCodeResourceLimit, "proposal captured bytes exceed limit")
		}
		total += 2 * len(file.Before)
		files[file.Path] = file
	}
	return nil
}

func proposalFileDiff(file proposalFile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", file.Path, file.Path)
	if bytes.Count(file.Before, []byte{'\n'})+bytes.Count(file.Content, []byte{'\n'})+2 > diffMaxLines {
		b.WriteString("diff omitted: line limit exceeded\n")
	} else {
		script, err := linearSpaceEditScript(string(file.Before), string(file.Content), diffOperationBudget)
		if err == nil {
			formatHunks(script, computeHunks(script, 3), 3, &b)
		} else {
			b.WriteString("diff omitted: operation budget exceeded\n")
		}
	}
	diff := b.String()
	if len(diff) > 32768 {
		diff = strings.ToValidUTF8(diff[:32768], "") + "\n[diff truncated]"
	}
	return diff
}
