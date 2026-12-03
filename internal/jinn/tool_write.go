package jinn

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// atomicWriteJSON marshals v as indented JSON and atomically writes it to path
// (temp+chmod+fsync+rename) with mode 0o600. Returns a descriptive
// wrapped error on any failure.
func atomicWriteJSON(path string, v any) error {
	data, merr := json.MarshalIndent(v, "", "  ")
	if merr != nil {
		return fmt.Errorf("marshal: %w", merr)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}
	if err := atomicWriteBytes(path, data); err != nil {
		return fmt.Errorf("atomic write: %w", err)
	}
	return nil
}

// atomicWriteFile writes content to resolved via temp+rename and records the new mtime.
// It preserves existing file permissions and fsyncs before rename for crash safety.
// Returns a non-nil error on failure; caller is responsible for user-facing formatting.
func (e *Engine) atomicWriteFile(resolved, content string) error {
	_, err := e.atomicWriteFileStaged(resolved, content, false, nil)
	return err
}

// atomicWriteFileStaged writes content via a durable temp file and calls
// beforeRename after the staged data is durable but before replacing the target.
// The returned bool reports whether the target was replaced.
//
// Concurrency: callers hold the target locks (withTargetLocks, a cross-process
// flock) across the whole preflight-stage-recheck-rename sequence, so
// protocol-following processes are serialized. Changes from processes that
// ignore those locks are still detected by the beforeRename recheck and
// rejected, never silently overwritten: the recheck happens after staging
// and before publish. With noReplace, publish is atomic no-replace (hard
// link) and fails closed instead of falling back to rename-overwrite.
//
//nolint:gocyclo,gocognit,revive // The linear durability stages deliberately retain their distinct failure boundaries.
func (e *Engine) atomicWriteFileStaged(resolved, content string, noReplace bool, beforeRename func() error) (bool, error) {
	staged, err := e.stageFileWrite(resolved, content)
	if err != nil {
		return false, err
	}
	defer e.discardStagedWrite(staged)
	return e.publishStagedWrite(staged, noReplace, beforeRename)
}

type stagedFileWrite struct {
	resolved, rel, parent, tempName string
	parentInfo, tempInfo            os.FileInfo
}

func (e *Engine) discardStagedWrite(staged *stagedFileWrite) {
	info, err := e.root.Lstat(staged.tempName)
	if err == nil && staged.tempInfo != nil && os.SameFile(staged.tempInfo, info) {
		_ = e.root.Remove(staged.tempName)
	}
}

func (e *Engine) stageFileWrite(resolved, content string) (*stagedFileWrite, error) {
	// Capture existing file permissions before overwriting.
	perm := os.FileMode(0644)
	rel, relErr := e.rootRelative(resolved)
	if relErr != nil {
		return nil, relErr
	}
	info, statErr := e.root.Stat(rel)
	if statErr == nil {
		perm = info.Mode().Perm()
	}
	parent := filepath.Dir(rel)
	if mkdirErr := e.root.MkdirAll(parent, 0o750); mkdirErr != nil {
		return nil, mkdirErr
	}
	parentInfo, err := e.root.Lstat(parent)
	if err != nil {
		return nil, err
	}
	if !parentInfo.IsDir() {
		return nil, fmt.Errorf("staging parent is not a directory: %s", parent)
	}
	var nonce [8]byte
	if _, randErr := rand.Read(nonce[:]); randErr != nil {
		return nil, randErr
	}
	tempName := filepath.Join(parent, ".jinn-"+hex.EncodeToString(nonce[:]))
	temp, err := e.root.OpenFile(tempName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return nil, err
	}
	staged := &stagedFileWrite{resolved: resolved, rel: rel, parent: parent, tempName: tempName, parentInfo: parentInfo}
	staged.tempInfo, err = temp.Stat()
	ready := false
	defer func() {
		_ = temp.Close()
		if !ready {
			e.discardStagedWrite(staged)
		}
	}()
	if err != nil {
		return nil, err
	}
	if statErr == nil {
		if chmodErr := temp.Chmod(perm); chmodErr != nil {
			return nil, chmodErr
		}
	}
	if _, writeErr := temp.Write([]byte(content)); writeErr != nil {
		return nil, writeErr
	}
	if syncErr := temp.Sync(); syncErr != nil {
		return nil, syncErr
	}
	if closeErr := temp.Close(); closeErr != nil {
		return nil, closeErr
	}
	ready = true
	return staged, nil
}

func (e *Engine) publishStagedWrite(staged *stagedFileWrite, noReplace bool, beforeRename func() error) (bool, error) {
	resolved, rel, parent := staged.resolved, staged.rel, staged.parent
	if beforeRename != nil {
		if callbackErr := beforeRename(); callbackErr != nil {
			return false, callbackErr
		}
	}
	if !e.stagedWriteIsCurrent(staged) {
		return false, fmt.Errorf("staging directory or file changed before publication: %s", resolved)
	}
	dir, err := e.root.Open(parent)
	if err != nil {
		return false, fmt.Errorf("open parent directory for durability: %w", err)
	}
	defer func() { _ = dir.Close() }()
	openedParent, err := dir.Stat()
	if err != nil {
		return false, fmt.Errorf("stat opened parent directory: %w", err)
	}
	if !os.SameFile(staged.parentInfo, openedParent) {
		return false, fmt.Errorf("opened parent directory changed before publication: %s", resolved)
	}
	published, err := e.replaceStagedWrite(staged, noReplace)
	if err != nil {
		return published, err
	}
	if syncErr := syncMutationDirectory(dir); syncErr != nil {
		return true, fmt.Errorf("sync parent directory for durability: %w", syncErr)
	}
	parentAfter, parentErr := e.root.Lstat(parent)
	publishedInfo, publishedErr := e.root.Lstat(rel)
	if parentErr != nil || publishedErr != nil || !os.SameFile(openedParent, parentAfter) || !os.SameFile(staged.tempInfo, publishedInfo) {
		return true, fmt.Errorf("published file or parent directory changed before durability could be confirmed: %s", resolved)
	}
	if closeErr := dir.Close(); closeErr != nil {
		return true, fmt.Errorf("close parent directory after durability sync: %w", closeErr)
	}

	e.tracker.record(resolved, publishedInfo.ModTime(), publishedInfo.Size())
	return true, nil
}

func (e *Engine) stagedWriteIsCurrent(staged *stagedFileWrite) bool {
	parent, parentErr := e.root.Lstat(staged.parent)
	temp, tempErr := e.root.Lstat(staged.tempName)
	return parentErr == nil && tempErr == nil && os.SameFile(staged.parentInfo, parent) && os.SameFile(staged.tempInfo, temp)
}

func (e *Engine) replaceStagedWrite(staged *stagedFileWrite, noReplace bool) (bool, error) {
	if !noReplace {
		err := e.root.Rename(staged.tempName, staged.rel)
		return err == nil, err
	}
	if linkErr := e.root.Link(staged.tempName, staged.rel); linkErr != nil {
		if os.IsExist(linkErr) {
			return false, &ErrWithSuggestion{
				Err:        fmt.Errorf("stale write rejected: %s appeared since preflight", staged.resolved),
				Suggestion: "re-read the file, reconcile the external change, and retry",
				Code:       ErrCodeStaleFile,
			}
		}
		return false, fmt.Errorf("exclusive create: %w", linkErr)
	}

	if rmErr := e.root.Remove(staged.tempName); rmErr != nil {
		return true, fmt.Errorf("remove staged temp after exclusive create: %w", rmErr)
	}
	return true, nil
}

// removeFileDurable unlinks one rooted file and performs the supported parent
// directory sync. Unix fsyncs the exact parent; Windows has no directory-fsync
// guarantee beyond the native mutation's completion.
func (e *Engine) removeFileDurable(resolved string) error {
	rel, err := e.rootRelative(resolved)
	if err != nil {
		return err
	}
	parent := filepath.Dir(rel)
	dir, err := e.root.Open(parent)
	if err != nil {
		return fmt.Errorf("open parent directory for delete durability: %w", err)
	}
	defer func() { _ = dir.Close() }()
	if e.removeDurabilityHook != nil {
		if hookErr := e.removeDurabilityHook("open"); hookErr != nil {
			return hookErr
		}
	}
	if unlinkErr := unlinkRootedFile(e.root, dir, rel); unlinkErr != nil {
		return unlinkErr
	}
	if e.removeDurabilityHook != nil {
		if err := e.removeDurabilityHook("sync"); err != nil {
			_ = dir.Close()
			return err
		}
	}
	if err := syncMutationDirectory(dir); err != nil {
		_ = dir.Close()
		return fmt.Errorf("sync parent directory after delete: %w", err)
	}
	if e.removeDurabilityHook != nil {
		if err := e.removeDurabilityHook("close"); err != nil {
			_ = dir.Close()
			return err
		}
	}
	if err := dir.Close(); err != nil {
		return fmt.Errorf("close parent directory after delete sync: %w", err)
	}
	return nil
}

// snapshotAndWrite records an undo snapshot then atomically writes content.
// Combining them keeps the invariant structural: no mutating write skips
// history. Returns the undo id ("" when the snapshot was skipped).
func (e *Engine) snapshotAndWrite(resolved, displayPath, op string, preContent []byte, content string) (string, error) {
	return e.snapshotAndPublish(op, preparedWrite{resolved: resolved, path: displayPath, preContent: preContent, updated: content}, nil, nil)
}

type mutationPublicationObservation struct {
	historyID                   string
	published, directoryDurable bool
}

func (e *Engine) snapshotAndPublish(op string, write preparedWrite, observation *mutationPublicationObservation, staged *stagedFileWrite) (string, error) {
	return e.snapshotAndPublishChecked(op, write, observation, staged, nil)
}

// snapshotAndPublishChecked also validates any read-only inputs immediately
// before publication, while the caller still holds all participating locks.
func (e *Engine) snapshotAndPublishChecked(op string, write preparedWrite, observation *mutationPublicationObservation, staged *stagedFileWrite, checkInputs func() error) (string, error) {
	resolved, displayPath, preContent, content := write.resolved, write.path, write.preContent, write.updated
	transition := snapshotTransition{preContent: preContent, expectedAfter: []byte(content), expectedExists: true, correlation: write.correlation}
	if observation != nil {
		transition.historyID = observation.historyID
	}
	id, err := e.recordSnapshotForMutation(resolved, displayPath, op, transition)
	if err != nil {
		return "", err
	}
	if e.snapshotPreparedHook != nil {
		e.snapshotPreparedHook()
	}
	recheck := func() error {
		if checkInputs != nil {
			if inputErr := checkInputs(); inputErr != nil {
				return inputErr
			}
		}
		return e.verifyPreflightState(resolved, preContent, preContent != nil)
	}
	var mutated bool
	if staged == nil {
		mutated, err = e.atomicWriteFileStaged(resolved, content, preContent == nil, recheck)
	} else {
		mutated, err = e.publishStagedWrite(staged, preContent == nil, recheck)
	}
	if observation != nil {
		observation.published = mutated
		observation.directoryDurable = mutated && err == nil && mutationDirectoryDurable()
	}
	if err != nil {
		state := historyStateAborted
		if mutated {
			state = historyStateUncertain
		}
		_ = e.markSnapshotState(id, state)
		return id, err
	}
	if err := e.markSnapshotState(id, historyStateCommitted); err != nil {
		_ = e.markSnapshotState(id, historyStateUncertain)
		return id, fmt.Errorf("mutation committed but history state is uncertain: %w", err)
	}
	return id, nil
}

// verifyIfChecksum enforces the optional if_checksum write precondition:
// when args["if_checksum"] is a non-empty hex digest, current must hash to
// it. exists=false means the target file is missing (always a mismatch).
// This is the cross-process staleness guard — the in-memory tracker only
// covers the persistent-Engine (--inspect) case, since production runs one
// process per tool call.
func verifyIfChecksum(args map[string]interface{}, path string, current []byte, exists bool) error {
	return verifyChecksum(strArg(args, "if_checksum"), path, current, exists)
}

// verifyChecksum enforces a caller-supplied checksum against the bytes read
// during a mutation preflight. Batch tools use this with per-target checksums.
func verifyChecksum(want, path string, current []byte, exists bool) error {
	if want == "" {
		return nil
	}
	if !exists {
		return &ErrWithSuggestion{
			Err:        fmt.Errorf("stale write rejected: %s no longer exists (if_checksum was set)", path),
			Suggestion: "re-read the file, then retry with the new checksum",
			Code:       ErrCodeStaleFile,
		}
	}
	h := sha256.Sum256(current)
	got := hex.EncodeToString(h[:])
	if !strings.EqualFold(got, want) {
		hint := ""
		if len(want) != 64 {
			hint = fmt.Sprintf("; supplied checksum is %d hex chars, not a full 64-char SHA-256 digest — it was likely truncated or corrupted in transit", len(want))
		}
		return &ErrWithSuggestion{
			Err:        fmt.Errorf("stale write rejected: %s changed since read (checksum %s != expected %s%s)", path, got, want, hint),
			Suggestion: "re-read the file, then retry with the new checksum",
			Code:       ErrCodeStaleFile,
		}
	}
	return nil
}

// streamFileSHA256 hashes a regular file in bounded memory (copy chunks)
// instead of buffering the whole file. exists=false means the target is
// missing; any other open/read error is returned as-is.
func (e *Engine) streamFileSHA256(path string) (hexDigest string, exists bool, err error) {
	file, _, openErr := e.openRegularFile(path, maxFileSize, true)
	if openErr != nil {
		if os.IsNotExist(openErr) {
			return "", false, nil
		}
		return "", false, openErr
	}
	defer func() { _ = file.Close() }()
	hasher := sha256.New()
	if _, copyErr := io.Copy(hasher, file); copyErr != nil {
		return "", true, fmt.Errorf("stream recheck: %w", copyErr)
	}
	return hex.EncodeToString(hasher.Sum(nil)), true, nil
}

// verifyPreflightState rejects a write when the target changed after phase-1
// validation. This closes the in-process preflight-to-write window even when
// the caller did not supply a cross-call checksum. The recheck hash streams
// in bounded memory; only the small digest is retained.
func (e *Engine) verifyPreflightState(path string, expected []byte, expectedExists bool) error {
	currentHex, exists, err := e.streamFileSHA256(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("re-read before write: %w", err)
	}
	if exists != expectedExists {
		change := "now exists"
		if !exists {
			change = "no longer exists"
		}
		return &ErrWithSuggestion{
			Err:        fmt.Errorf("stale write rejected: %s %s since preflight", path, change),
			Suggestion: "re-read the file, reconcile the external change, and retry",
			Code:       ErrCodeStaleFile,
		}
	}
	if !exists {
		return nil
	}
	if !strings.EqualFold(currentHex, sha256HexBytes(expected)) {
		return &ErrWithSuggestion{
			Err:        fmt.Errorf("stale write rejected: %s changed since read (checksum %s != expected %s)", path, currentHex, sha256HexBytes(expected)),
			Suggestion: "re-read the file, then retry with the new checksum",
			Code:       ErrCodeStaleFile,
		}
	}
	return nil
}

func sha256HexBytes(content []byte) string {
	h := sha256.Sum256(content)
	return hex.EncodeToString(h[:])
}

func (e *Engine) writeFile(args map[string]interface{}) (string, error) {
	return e.writeFileWithPreCommitHook(args, nil)
}

// writeFileWithPreCommitHook exposes the preflight-to-commit boundary to
// deterministic race tests. Production callers always pass a nil hook through
// writeFile.
func (e *Engine) writeFileWithPreCommitHook(args map[string]interface{}, beforeCommit func()) (string, error) {
	path, _ := args["path"].(string)
	content, _ := args["content"].(string)

	resolved, err := e.checkPathForMutation(path)
	if err != nil {
		return "", err
	}
	var result string
	err = e.withTargetLocks([]string{resolved}, func() error {
		var innerErr error
		result, innerErr = e.writeFileLocked(args, path, content, resolved, beforeCommit)
		return innerErr
	})
	return result, err
}

//nolint:gocyclo // preflight, dry-run, assertion, and commit branches must share one target lock.
func (e *Engine) writeFileLocked(args map[string]interface{}, path, content, resolved string, beforeCommit func()) (string, error) {
	if strArg(args, "if_checksum") != "" && boolArg(args, "if_absent") {
		return "", &ErrWithSuggestion{Err: errors.New("if_checksum and if_absent:true are mutually exclusive"), Suggestion: "use if_checksum for a replacement or if_absent:true for a creation", Code: ErrCodeInvalidArgs}
	}
	if staleErr := e.tracker.checkStale(resolved); staleErr != nil {
		return "", staleErr
	}

	// Read current state once: the if_checksum precondition, the dry-run
	// diff, and the undo snapshot all reuse these bytes. nil preContent =
	// file did not exist or was unreadable (skip snapshot, don't block write).
	preContent, _, readErr := e.readRegularFile(resolved, maxFileSize)
	exists := readErr == nil
	if readErr != nil && !os.IsNotExist(readErr) {
		return "", fmt.Errorf("read current target: %w", readErr)
	}
	if readErr != nil {
		preContent = nil
	}
	if err := verifyIfChecksum(args, path, preContent, exists); err != nil {
		return "", err
	}

	if boolArg(args, "dry_run") {
		if !exists {
			return fmt.Sprintf("[dry-run] would create %s (%d bytes)", path, len(content)), nil
		}
		return unifiedDiff(string(preContent), content, path), nil
	}
	if e.requireMutationPreconditions {
		if exists && strArg(args, "if_checksum") == "" {
			return "", &ErrWithSuggestion{Err: fmt.Errorf("if_checksum is required to replace existing file %s", path), Suggestion: "read the file with include_checksum=true and retry with that digest", Code: ErrCodeInvalidArgs}
		}
		if !exists && !boolArg(args, "if_absent") {
			return "", &ErrWithSuggestion{Err: fmt.Errorf("if_absent:true is required to create %s", path), Suggestion: "set if_absent:true after confirming the target should not exist", Code: ErrCodeInvalidArgs}
		}
	}

	if beforeCommit != nil {
		beforeCommit()
	}
	if err := e.verifyPreflightState(resolved, preContent, exists); err != nil {
		return "", err
	}
	if _, err := e.snapshotAndWrite(resolved, path, "write_file", preContent, content); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d bytes to %s", len(content), path), nil
}
