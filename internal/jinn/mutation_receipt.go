package jinn

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const mutationReceiptMaxBytes = 1 << 20
const mutationReceiptMaxTargets = 256
const mutationReceiptMaxBackupBytes = 64 << 20
const mutationReceiptWorkspaceMaxBackupBytes int64 = 256 << 20

// MutationReceipt is recorded producer evidence, never a live-file inference.
// Prepared/uncertain targets require reconciliation; publication is per target.
type MutationReceipt struct {
	Version    int                     `json:"version"`
	RequestID  string                  `json:"request_id"`
	ArgsSHA256 string                  `json:"args_sha256"`
	Workspace  string                  `json:"workspace"`
	State      string                  `json:"state"`
	Targets    []MutationReceiptTarget `json:"targets"`
}

// MutationReceiptTarget records the expected identities and publication evidence for one file.
type MutationReceiptTarget struct {
	Path             string          `json:"path"`
	HistoryID        string          `json:"history_id"`
	Before           historyIdentity `json:"before"`
	After            historyIdentity `json:"after"`
	State            string          `json:"state"`
	DirectoryDurable bool            `json:"directory_durable"`
	Published        bool            `json:"published"`
}

func (e *Engine) mutationReceiptDir(requestID string) string {
	return filepath.Join(e.historyDir()+".attempts", sha256HexBytes([]byte(requestID)))
}

func (e *Engine) saveMutationReceipt(receipt MutationReceipt) error {
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > mutationReceiptMaxBytes {
		return errors.New("mutation receipt exceeds size limit")
	}
	return atomicWriteBytes(filepath.Join(e.mutationReceiptDir(receipt.RequestID), "receipt.json"), data)
}

// ensureMutationReceiptRoot syncs each newly created directory entry so the
// attempt reservation cannot outlive a missing ancestor after a supported fsync.
func ensureMutationReceiptRoot(path string) error {
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return errors.New("receipt storage is not a directory")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	parent := filepath.Dir(path)
	if parentErr := ensureMutationReceiptRoot(parent); parentErr != nil {
		return parentErr
	}
	if mkdirErr := os.Mkdir(path, 0o700); mkdirErr != nil && !os.IsExist(mkdirErr) {
		return mkdirErr
	}
	return syncMutationReceiptDir(parent)
}

// prepareMutationReceipt retains preparation evidence before writing any backup.
func (e *Engine) prepareMutationReceipt(writes []preparedWrite) (*MutationReceipt, error) {
	return e.prepareMutationReceiptWithBackup(writes, writeMutationReceiptBackup)
}

// The backup callback is a narrow failure/interruption seam for preparation tests.
func (e *Engine) prepareMutationReceiptWithBackup(writes []preparedWrite, backup func(string, []byte) error) (*MutationReceipt, error) {
	if len(writes) == 0 || writes[0].correlation == nil {
		return nil, nil
	}
	receipt, total, err := buildMutationReceipt(writes)
	if err != nil {
		return nil, err
	}
	base := e.historyDir() + ".attempts"
	if rootErr := ensureMutationReceiptRoot(base); rootErr != nil {
		return nil, rootErr
	}
	// The retained, protected attempts root keeps this lock inode stable.
	// Hold admission AND backup creation across owner-workspace writers.
	err = withFileLock(filepath.Join(base, ".lock"), func() error {
		return e.reserveMutationReceipt(base, receipt, writes, total, backup)
	})
	if err != nil {
		return nil, err
	}
	return receipt, nil
}

func buildMutationReceipt(writes []preparedWrite) (*MutationReceipt, int64, error) {
	c := writes[0].correlation
	if len(writes) > mutationReceiptMaxTargets || len(c.Targets) != len(writes) {
		return nil, 0, fmt.Errorf("mutation receipt target count invalid or exceeds %d targets", mutationReceiptMaxTargets)
	}
	receipt := &MutationReceipt{Version: MutationCorrelationVersion, RequestID: c.RequestID, ArgsSHA256: c.ArgsSHA256, Workspace: c.Workspace, State: "preparing", Targets: make([]MutationReceiptTarget, 0, len(writes))}
	var total int64
	for i, w := range writes {
		if err := validateSnapshotSize(w.path, w.preContent); err != nil {
			return nil, 0, err
		}
		total += int64(len(w.preContent))
		if total > mutationReceiptMaxBackupBytes {
			return nil, 0, fmt.Errorf("mutation receipt backups exceed %d bytes", mutationReceiptMaxBackupBytes)
		}
		id := sha256HexBytes([]byte(c.RequestID + "\x00" + c.Targets[i]))
		target := MutationReceiptTarget{Path: c.Targets[i], HistoryID: id, Before: historyIdentity{Exists: w.preContent != nil}, After: historyIdentity{Exists: true, Hash: sha256HexBytes([]byte(w.updated))}, State: "unstarted"}
		if target.Before.Exists {
			target.Before.Hash = sha256HexBytes(w.preContent)
		}
		receipt.Targets = append(receipt.Targets, target)
	}
	encoded, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return nil, 0, err
	}
	if len(encoded)+64*len(writes) > mutationReceiptMaxBytes {
		return nil, 0, errors.New("mutation receipt exceeds size limit")
	}
	return receipt, total, nil
}

func (e *Engine) reserveMutationReceipt(base string, receipt *MutationReceipt, writes []preparedWrite, total int64, backup func(string, []byte) error) error {
	used, err := mutationReceiptBackupBytes(base)
	if err != nil {
		return err
	}
	if total > mutationReceiptWorkspaceMaxBackupBytes-used {
		return fmt.Errorf("mutation receipt workspace backups exceed %d bytes", mutationReceiptWorkspaceMaxBackupBytes)
	}
	dir := e.mutationReceiptDir(receipt.RequestID)
	// A prior directory, even a legacy reservation without JSON, fences replay.
	if mkdirErr := os.Mkdir(dir, 0o700); mkdirErr != nil {
		return fmt.Errorf("mutation attempt already reserved or inaccessible: %w", mkdirErr)
	}
	if syncErr := syncMutationReceiptDir(base); syncErr != nil {
		return syncErr
	}
	if saveErr := e.saveMutationReceipt(*receipt); saveErr != nil {
		return saveErr
	}
	for i, w := range writes {
		if receipt.Targets[i].Before.Exists {
			if backupErr := backup(filepath.Join(dir, receipt.Targets[i].HistoryID+".before"), w.preContent); backupErr != nil {
				return backupErr
			}
		}
	}
	receipt.State = "prepared"
	return e.saveMutationReceipt(*receipt)
}

func syncMutationReceiptDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := syncMutationDirectory(dir)
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func writeMutationReceiptBackup(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// Count logical lengths (including sparse, legacy and partial retained files).
// Streaming directory batches avoid loading an unbounded attempt listing.
func mutationReceiptBackupBytes(path string) (int64, error) {
	dir, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = dir.Close() }()
	var total int64
	for {
		entries, readErr := dir.ReadDir(128)
		for _, entry := range entries {
			size, err := mutationBackupEntryBytes(path, entry)
			if err != nil {
				return 0, err
			}
			// Saturation suffices for admission and prevents integer overflow.
			if size > mutationReceiptWorkspaceMaxBackupBytes-total {
				return mutationReceiptWorkspaceMaxBackupBytes + 1, nil
			}
			total += size
		}
		if readErr == io.EOF {
			return total, nil
		}
		if readErr != nil {
			return 0, readErr
		}
	}
}

func mutationBackupEntryBytes(path string, entry os.DirEntry) (int64, error) {
	if entry.IsDir() {
		return mutationReceiptBackupBytes(filepath.Join(path, entry.Name()))
	}
	if !strings.HasSuffix(entry.Name(), ".before") {
		return 0, nil
	}
	info, err := entry.Info()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("nonregular mutation backup: %s", filepath.Join(path, entry.Name()))
	}
	return info.Size(), nil
}

// loadMutationReceipt is exact-ID, bounded, read-only, and never reconciles state.
func (e *Engine) loadMutationReceipt(requestID string) (MutationReceipt, error) {
	var receipt MutationReceipt
	if len(requestID) == 0 || len(requestID) > 256 {
		return receipt, errors.New("request_id must contain 1..256 bytes")
	}
	f, err := os.Open(filepath.Join(e.mutationReceiptDir(requestID), "receipt.json"))
	if err != nil {
		return receipt, classifyMissingMutationReceipt(e.mutationReceiptDir(requestID), err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, mutationReceiptMaxBytes+1))
	if err != nil {
		return receipt, err
	}
	if len(data) > mutationReceiptMaxBytes {
		return receipt, errors.New("mutation receipt exceeds size limit")
	}
	if decodeErr := json.Unmarshal(data, &receipt); decodeErr != nil {
		return receipt, decodeErr
	}
	workspace, err := filepath.Abs(e.historyOwnerEngine().workDir)
	if err != nil {
		return receipt, err
	}
	if receipt.Version != 1 || receipt.RequestID != requestID || receipt.Workspace != workspace || len(receipt.Targets) > mutationReceiptMaxTargets {
		return receipt, errors.New("mutation receipt identity mismatch")
	}
	return receipt, nil
}

func classifyMissingMutationReceipt(path string, err error) error {
	if !os.IsNotExist(err) {
		return err
	}
	info, statErr := os.Stat(path)
	if os.IsNotExist(statErr) {
		return &ErrWithSuggestion{Err: err, Code: "absent"}
	}
	if statErr != nil {
		return statErr
	}
	if !info.IsDir() {
		return errors.New("mutation attempt storage is not a directory")
	}
	return &ErrWithSuggestion{Err: fmt.Errorf("mutation attempt reserved but preparation incomplete: %w", err), Code: "reserved_incomplete"}
}

// readMutationReceiptBackup returns only an exact retained target's verified
// preimage. It is an internal recovery seam, never exposed by receipt lookup.
func (e *Engine) readMutationReceiptBackup(requestID, historyID string) ([]byte, error) {
	receipt, err := e.loadMutationReceipt(requestID)
	if err != nil {
		return nil, err
	}
	for _, target := range receipt.Targets {
		if target.HistoryID != historyID {
			continue
		}
		if !target.Before.Exists {
			return nil, errors.New("target has no existing preimage")
		}
		if historyID != sha256HexBytes([]byte(requestID+"\x00"+target.Path)) {
			return nil, errors.New("history identity mismatch")
		}
		f, err := os.Open(filepath.Join(e.mutationReceiptDir(requestID), historyID+".before"))
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(io.LimitReader(f, historyMaxBlobBytes+1))
		if err != nil {
			return nil, err
		}
		if len(data) > historyMaxBlobBytes || sha256HexBytes(data) != target.Before.Hash {
			return nil, errors.New("mutation receipt backup integrity mismatch")
		}
		return data, nil
	}
	return nil, errors.New("history_id not found in exact mutation attempt")
}

func (e *Engine) mutationReceiptResult(args map[string]interface{}) (*ToolResult, map[string]any, error) {
	if len(args) > 1 {
		return nil, nil, errors.New("multi_edit_receipt accepts only request_id")
	}
	meta := map[string]any{"mutation_receipt_version": MutationCorrelationVersion}
	if len(args) > 0 {
		requestID, ok := args["request_id"].(string)
		if !ok || requestID == "" {
			return nil, nil, errors.New("request_id must be a nonempty string")
		}
		receipt, err := e.loadMutationReceipt(requestID)
		if err != nil {
			return nil, nil, err
		}
		meta["mutation_receipt"] = receipt
	}
	return &ToolResult{Meta: meta}, nil, nil
}

func mutationDirectoryDurable() bool { return runtime.GOOS != "windows" }
