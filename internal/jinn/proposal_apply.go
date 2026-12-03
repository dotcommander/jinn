package jinn

import (
	"fmt"
	"path/filepath"
)

func (e *Engine) applyProposal(record *changeProposalRecord) error {
	if record.State == "applied" {
		return nil
	}
	if record.State != "checked" || record.Check == nil || !record.Check.Passed || record.Check.ManifestSHA256 != record.ManifestSHA256 {
		return proposalError(ErrCodeConflict, "proposal requires a passing check for its exact manifest")
	}
	paths, err := e.proposalApplyPaths(record.Files)
	if err != nil {
		return err
	}
	return e.withTargetLocks(paths, func() error {
		writes, writePaths, prepareErr := e.prepareProposalWrites(record.Files, paths)
		if prepareErr != nil {
			return prepareErr
		}
		correlation := &MutationCorrelation{Version: MutationCorrelationVersion, RequestID: "proposal-" + record.ID, ArgsSHA256: record.ManifestSHA256}
		if bindErr := e.bindPreparedWrites(writes, writePaths, correlation); bindErr != nil {
			return bindErr
		}
		return e.publishProposalWrites(record, writes)
	})
}

func (e *Engine) proposalApplyPaths(files []proposalFile) ([]string, error) {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		resolved, err := e.checkPathForMutation(file.Path)
		if err != nil {
			return nil, err
		}
		expected := filepath.Join(e.workDir, filepath.FromSlash(file.Path))
		if resolved != expected {
			return nil, proposalError(ErrCodeStaleFile, "proposal path resolution changed: "+file.Path)
		}
		paths = append(paths, resolved)
	}
	return paths, nil
}

func (e *Engine) prepareProposalWrites(files []proposalFile, paths []string) ([]preparedWrite, []string, error) {
	writes := make([]preparedWrite, 0)
	writePaths := make([]string, 0)
	for index, file := range files {
		data, info, err := e.rootedReadFile(paths[index], historyMaxBlobBytes)
		if err != nil {
			return nil, nil, err
		}
		if err := verifyChecksum(file.BeforeSHA256, file.Path, data, true); err != nil {
			return nil, nil, err
		}
		if uint32(info.Mode().Perm()) != file.Mode {
			return nil, nil, proposalError(ErrCodeStaleFile, "proposal file mode changed: "+file.Path)
		}
		if file.Target {
			writePaths = append(writePaths, paths[index])
			writes = append(writes, preparedWrite{resolved: paths[index], path: file.Path, preContent: data, updated: string(file.Content)})
		}
	}
	return writes, writePaths, nil
}

func (e *Engine) publishProposalWrites(record *changeProposalRecord, writes []preparedWrite) error {
	// Persist the replay fence before any file can be published. An
	// interrupted or failed publication remains inspectable, never retried.
	record.State = "applying"
	if err := e.saveProposal(record); err != nil {
		return err
	}
	err := e.commitPreparedWrites("change_proposal", writes, func(index int) {
		record.Applied = append(record.Applied, writes[index].path)
	})
	if err != nil {
		record.State = "failed"
		record.Failure = err.Error()
		if saveErr := e.saveProposal(record); saveErr != nil {
			return fmt.Errorf("%w; proposal state: %w", err, saveErr)
		}
		return err
	}
	record.State = "applied"
	if err := e.saveProposal(record); err != nil {
		return fmt.Errorf("targets published; proposal completion persistence failed: %w", err)
	}
	return nil
}
