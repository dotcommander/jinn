package jinn

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MutationRestoreRequest selects one exact native publication. Cooperative-Jinn
// scope coordinates protocol-following writers; it never grants strict CAS.
// The operation restores content only, preserving the live file's permissions.
type MutationRestoreRequest struct {
	AuthorityScope   string `json:"authority_scope"`
	SourceRequestID  string `json:"source_request_id"`
	ArgsSHA256       string `json:"args_sha256"`
	Path             string `json:"path"`
	HistoryID        string `json:"history_id"`
	RestoreRequestID string `json:"restore_request_id"`
}

// MutationRestoreReceipt is producer evidence, not a live-state inference.
// Existing attempts are never replayed, including prepared/uncertain attempts.
type MutationRestoreReceipt struct {
	Version int `json:"version"`
	MutationRestoreRequest
	Workspace        string          `json:"workspace"`
	State            string          `json:"state"`
	Before           historyIdentity `json:"before"`
	After            historyIdentity `json:"after"`
	Published        bool            `json:"published"`
	DirectoryDurable bool            `json:"directory_durable"`
}

func validRestoreDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32 && strings.ToLower(value) == value
}
func validRestoreUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	decoded, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	return err == nil && len(decoded) == 16 && strings.ToLower(value) == value
}
func validateMutationRestore(request MutationRestoreRequest) error {
	if request.AuthorityScope != "cooperative-jinn" {
		return errors.New("restore requires cooperative-jinn authority_scope; strict authority is unsupported")
	}
	if !mutationDirectoryDurable() {
		return errors.New("restore directory durability is unsupported")
	}
	if len(request.SourceRequestID) == 0 || len(request.SourceRequestID) > 256 || !validRestoreUUID(request.RestoreRequestID) {
		return errors.New("restore request identity is invalid")
	}
	if !validRestoreDigest(request.ArgsSHA256) || !validRestoreDigest(request.HistoryID) {
		return errors.New("restore requires exact digest and history identity")
	}
	if request.Path == "" || filepath.IsAbs(request.Path) || filepath.Clean(request.Path) != request.Path {
		return errors.New("restore requires a normalized relative path")
	}
	return nil
}

// RestoreMutation is a plain-CLI recovery seam, intentionally outside the model
// tool registry. Its caller must explicitly select the limited authority scope.
func (e *Engine) RestoreMutation(args map[string]any) (*ToolResult, map[string]any, error) {
	return e.RestoreMutationContext(context.Background(), args)
}

// RestoreMutationContext carries caller cancellation through lock acquisition and publication.
func (e *Engine) RestoreMutationContext(ctx context.Context, args map[string]any) (*ToolResult, map[string]any, error) {
	allowed := map[string]bool{"authority_scope": true, "source_request_id": true, "args_sha256": true, "path": true, "history_id": true, "restore_request_id": true}
	for key := range args {
		if !allowed[key] {
			return nil, nil, fmt.Errorf("unsupported restore argument %q", key)
		}
	}
	request := MutationRestoreRequest{AuthorityScope: strArg(args, "authority_scope"), SourceRequestID: strArg(args, "source_request_id"), ArgsSHA256: strArg(args, "args_sha256"), Path: strArg(args, "path"), HistoryID: strArg(args, "history_id"), RestoreRequestID: strArg(args, "restore_request_id")}
	owner := e.historyOwnerEngine()
	receipt, err := owner.restoreMutationReceipt(ctx, request, owner.saveMutationRestore, nil)
	var meta map[string]any
	if receipt.RestoreRequestID != "" {
		meta = map[string]any{"mutation_restore": receipt}
	}
	if err != nil {
		return nil, meta, err
	}
	result := textResult("restored exact target content under cooperative-jinn scope")
	result.Meta = meta
	return result, meta, nil
}

// MutationRestoreReceiptLookup is a read-only plain-CLI seam. It neither reserves
// an attempt nor infers publication from the live target.
func (e *Engine) MutationRestoreReceiptLookup(args map[string]any) (*ToolResult, map[string]any, error) {
	id, ok := args["restore_request_id"].(string)
	if len(args) != 1 || !ok || !validRestoreUUID(id) {
		return nil, nil, errors.New("multi_edit_restore_receipt requires only an exact restore_request_id")
	}
	owner := e.historyOwnerEngine()
	receipt, err := owner.loadMutationRestore(id)
	state, err := owner.restoreLookupState(id, err)
	if err != nil {
		return nil, nil, err
	}
	meta := map[string]any{"mutation_restore_lookup": map[string]any{"restore_request_id": id, "state": state}}
	if state == "found" {
		meta["mutation_restore"] = receipt
	}
	return &ToolResult{Meta: meta}, meta, nil
}

func (e *Engine) restoreLookupState(id string, loadErr error) (string, error) {
	if loadErr == nil {
		return "found", nil
	}
	if !os.IsNotExist(loadErr) {
		return "", loadErr
	}
	_, err := os.Lstat(e.mutationRestoreDir(id))
	if os.IsNotExist(err) {
		return "absent", nil
	}
	return "reserved_incomplete", err
}

func (e *Engine) mutationRestoreDir(id string) string {
	return filepath.Join(e.historyDir()+".restores", id)
}
func (e *Engine) saveMutationRestore(receipt MutationRestoreReceipt) error {
	return atomicWriteJSON(filepath.Join(e.mutationRestoreDir(receipt.RestoreRequestID), "receipt.json"), receipt)
}

func (e *Engine) loadMutationRestore(id string) (MutationRestoreReceipt, error) {
	var receipt MutationRestoreReceipt
	if !validRestoreUUID(id) {
		return receipt, errors.New("invalid restore request identity")
	}
	root, err := os.OpenRoot(e.mutationRestoreDir(id))
	if err != nil {
		return receipt, err
	}
	defer func() { _ = root.Close() }()
	file, err := root.Open("receipt.json")
	if err != nil {
		return receipt, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return receipt, err
	}
	if !info.Mode().IsRegular() || info.Size() > 16<<10 {
		return receipt, errors.New("invalid restore receipt file")
	}
	data, err := io.ReadAll(io.LimitReader(file, (16<<10)+1))
	if err != nil {
		return receipt, err
	}
	if len(data) > 16<<10 {
		return receipt, errors.New("restore receipt exceeds size limit")
	}
	if err := json.Unmarshal(data, &receipt); err != nil {
		return receipt, err
	}
	if err := validateMutationRestore(receipt.MutationRestoreRequest); err != nil {
		return receipt, err
	}
	if receipt.Version != 1 || receipt.RestoreRequestID != id || receipt.Workspace != e.workDir {
		return receipt, errors.New("restore receipt identity mismatch")
	}
	return receipt, validateRestoreReceiptState(receipt)
}

func validateRestoreReceiptState(receipt MutationRestoreReceipt) error {
	switch receipt.State {
	case "restored":
		if !receipt.Published || !receipt.DirectoryDurable {
			return errors.New("restore completion lacks publication evidence")
		}
	case "prepared", "aborted":
		if receipt.Published || receipt.DirectoryDurable {
			return errors.New("unpublished restore contains publication evidence")
		}
	case "uncertain":
	default:
		return errors.New("invalid restore receipt state")
	}
	return nil
}

// save and afterStage are task-local failure seams. Production uses the durable
// writer and no hook; no mutable Engine callback or shared request state exists.
func (e *Engine) restoreMutationReceipt(ctx context.Context, request MutationRestoreRequest, save func(MutationRestoreReceipt) error, afterStage func()) (receipt MutationRestoreReceipt, err error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return receipt, ctxErr
	}
	if validateErr := validateMutationRestore(request); validateErr != nil {
		return receipt, validateErr
	}
	// A failed save may leave only an older prepared record. Return what an
	// exact lookup could recover, including when the caller lost an earlier reply.
	defer func() { receipt, err = e.observedMutationRestore(request, err) }()
	resolved, err := e.checkPathForMutation(request.Path)
	if err != nil {
		return receipt, err
	}
	relative, err := e.rootRelative(resolved)
	if err != nil || relative != request.Path {
		return receipt, errors.New("restore target is not exact workspace-relative path")
	}
	err = e.withTargetLocks([]string{resolved}, func() error {
		return e.restoreMutationLocked(ctx, resolved, request, save, afterStage)
	})
	return receipt, err
}

func (e *Engine) observedMutationRestore(request MutationRestoreRequest, restoreErr error) (MutationRestoreReceipt, error) {
	stored, readErr := e.loadMutationRestore(request.RestoreRequestID)
	var receipt MutationRestoreReceipt
	if readErr == nil && stored.MutationRestoreRequest == request {
		receipt = stored
	}
	if restoreErr != nil || receipt.State == "restored" {
		return receipt, restoreErr
	}
	if readErr != nil {
		return receipt, fmt.Errorf("verify restore completion receipt: %w", readErr)
	}
	return receipt, errors.New("stored receipt does not confirm restore completion")
}

func (e *Engine) restoreMutationLocked(ctx context.Context, resolved string, request MutationRestoreRequest, save func(MutationRestoreReceipt) error, afterStage func()) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	dir := e.mutationRestoreDir(request.RestoreRequestID)
	if _, statErr := os.Lstat(dir); statErr == nil {
		return errors.New("restore attempt already exists; inspect without replay")
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	target, backup, sourceErr := e.loadRestoreSource(request)
	if sourceErr != nil {
		return sourceErr
	}
	checkAfter := func() error { return e.verifyRestorePostimage(resolved, target.After) }
	if checkErr := checkAfter(); checkErr != nil {
		return checkErr
	}
	receipt := MutationRestoreReceipt{Version: 1, MutationRestoreRequest: request, Workspace: e.workDir, State: "prepared", Before: target.After, After: target.Before}
	if reserveErr := e.reserveMutationRestore(ctx, dir, receipt, save); reserveErr != nil {
		return reserveErr
	}
	return e.publishMutationRestore(resolved, backup, &receipt, save, func() error {
		if afterStage != nil {
			afterStage()
		}
		if checkErr := checkAfter(); checkErr != nil {
			return checkErr
		}
		return ctx.Err()
	})
}

func (e *Engine) verifyRestorePostimage(resolved string, expected historyIdentity) error {
	current, readErr := e.historyTargetIdentity(resolved)
	if readErr != nil {
		return readErr
	}
	if current != expected {
		return errors.New("restore rejected changed postimage")
	}
	return nil
}

func (e *Engine) loadRestoreSource(request MutationRestoreRequest) (*MutationReceiptTarget, []byte, error) {
	source, loadErr := e.loadMutationReceipt(request.SourceRequestID)
	if loadErr != nil {
		return nil, nil, loadErr
	}
	if source.ArgsSHA256 != request.ArgsSHA256 || source.Workspace != e.workDir {
		return nil, nil, errors.New("restore source identity mismatch")
	}
	var target *MutationReceiptTarget
	for i := range source.Targets {
		candidate := &source.Targets[i]
		if candidate.Path == request.Path && candidate.HistoryID == request.HistoryID {
			if target != nil {
				return nil, nil, errors.New("ambiguous restore source target")
			}
			target = candidate
		}
	}
	if target == nil || target.State != "published" || !target.Published || !target.DirectoryDurable {
		return nil, nil, errors.New("restore source publication is not corroborated")
	}
	backup, err := e.checkedRestoreBackup(request, target)
	if err != nil {
		return nil, nil, err
	}
	return target, backup, nil
}

func (e *Engine) checkedRestoreBackup(request MutationRestoreRequest, target *MutationReceiptTarget) ([]byte, error) {
	if !target.Before.Exists || !target.After.Exists || !validRestoreDigest(target.Before.Hash) || !validRestoreDigest(target.After.Hash) {
		return nil, errors.New("restore supports existing-file content only")
	}
	backup, backupErr := e.readMutationReceiptBackup(request.SourceRequestID, request.HistoryID)
	if backupErr != nil {
		return nil, backupErr
	}
	if sha256HexBytes(backup) != target.Before.Hash {
		return nil, errors.New("restore source preimage mismatch")
	}
	return backup, nil
}

func (e *Engine) reserveMutationRestore(ctx context.Context, dir string, receipt MutationRestoreReceipt, save func(MutationRestoreReceipt) error) error {
	base := e.historyDir() + ".restores"
	if mkdirErr := ensureMutationReceiptRoot(base); mkdirErr != nil {
		return mkdirErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if mkdirErr := os.Mkdir(dir, 0o700); mkdirErr != nil {
		return fmt.Errorf("reserve restore attempt: %w", mkdirErr)
	}
	if saveErr := save(receipt); saveErr != nil {
		return fmt.Errorf("restore intent persistence failed: %w", saveErr)
	}
	parent, openErr := os.Open(base)
	if openErr != nil {
		return openErr
	}
	syncErr := syncMutationDirectory(parent)
	closeErr := parent.Close()
	return errors.Join(syncErr, closeErr)
}

func (e *Engine) publishMutationRestore(resolved string, backup []byte, receipt *MutationRestoreReceipt, save func(MutationRestoreReceipt) error, recheck func() error) error {
	published, writeErr := e.atomicWriteFileStaged(resolved, string(backup), false, recheck)
	receipt.Published = published
	if writeErr != nil {
		receipt.State = "aborted"
		if published {
			receipt.State = "uncertain"
		}
		if saveErr := save(*receipt); saveErr != nil {
			return errors.Join(writeErr, fmt.Errorf("restore failure receipt: %w", saveErr))
		}
		return writeErr
	}
	receipt.State = "restored"
	receipt.DirectoryDurable = true
	if saveErr := save(*receipt); saveErr != nil {
		receipt.State = "uncertain"
		uncertainErr := save(*receipt)
		return errors.Join(fmt.Errorf("restore completion receipt failed: %w", saveErr), uncertainErr)
	}
	return nil
}
