package jinn

import (
	"errors"
	"fmt"
)

// preparedWrite is one validated file replacement ready for the mutation
// phase. Callers retain their operation-specific formatting and metadata.
type preparedWrite struct {
	resolved    string
	path        string
	preContent  []byte
	updated     string
	correlation *MutationCorrelation
}

// commitPreparedWrites applies prepared writes in order, reporting partial
// applies against the canonical target count (callers may coalesce several
// inputs into one file write). committed runs after each successful write
// and before the next preflight, preserving caller-owned timing.
func (e *Engine) commitPreparedWrites(op string, writes []preparedWrite, committed func(index int)) error {
	targets := make(map[string]bool)
	for _, write := range writes {
		targets[write.resolved] = true
	}
	total := len(targets)
	receipt, err := e.prepareMutationReceipt(writes)
	if err != nil {
		return err
	}
	staged, err := e.stagePreparedWrites(writes, receipt)
	defer func() {
		for _, target := range staged {
			e.discardStagedWrite(target)
		}
	}()
	if err != nil {
		return err
	}
	var applied []appliedRef
	for index, write := range writes {
		unstarted := make([]string, 0, len(writes)-index-1)
		for _, rest := range writes[index+1:] {
			unstarted = append(unstarted, rest.path)
		}
		info := partialApplyInfo{op: op, applied: applied, unstarted: unstarted, failed: write.path, total: total}
		id, published, err := e.publishPreparedTarget(op, write, staged[index], receipt, index)
		if err != nil {
			if published {
				info.uncertain = &appliedRef{path: write.path, undoID: id}
			}
			return partialApplyErr(info, err)
		}
		applied = append(applied, appliedRef{path: write.path, undoID: id, resolved: write.resolved})
		if committed != nil {
			committed(index)
		}
	}
	if receipt != nil {
		receipt.State = "completed"
		if err := e.saveMutationReceipt(*receipt); err != nil {
			return &ErrWithSuggestion{
				Err:        fmt.Errorf("%s: all %d targets published, saving completion for request %q failed: %w", op, total, receipt.RequestID, err),
				Suggestion: "look up the exact request ID and reconcile its per-target evidence before further mutation",
				Code:       ErrCodeConflict,
			}
		}
	}
	return nil
}

func (e *Engine) abortPreparedTarget(receipt *MutationReceipt, index int, cause error) error {
	if receipt != nil {
		receipt.Targets[index].State = "aborted"
		receipt.State = "failed"
		if saveErr := e.saveMutationReceipt(*receipt); saveErr != nil {
			return fmt.Errorf("%w; receipt update: %w", cause, saveErr)
		}
	}
	return cause
}

func (e *Engine) stagePreparedWrites(writes []preparedWrite, receipt *MutationReceipt) ([]*stagedFileWrite, error) {
	staged := make([]*stagedFileWrite, 0, len(writes))
	for index, write := range writes {
		target, stageErr := e.stageFileWrite(write.resolved, write.updated)
		if stageErr != nil {
			return staged, e.abortPreparedTarget(receipt, index, fmt.Errorf("stage %s: %w", write.path, stageErr))
		}
		staged = append(staged, target)
	}
	// Reject drift in any target before the first rename. Publication still
	// checks each preimage again immediately before replacing that file.
	for index, write := range writes {
		if err := e.verifyPreflightState(write.resolved, write.preContent, true); err != nil {
			return staged, e.abortPreparedTarget(receipt, index, fmt.Errorf("batch preflight %s: %w", write.path, err))
		}
	}
	return staged, nil
}

func (e *Engine) publishPreparedTarget(op string, write preparedWrite, staged *stagedFileWrite, receipt *MutationReceipt, index int) (string, bool, error) {
	var observation mutationPublicationObservation
	if receipt != nil {
		receipt.Targets[index].State = "prepared"
		observation.historyID = receipt.Targets[index].HistoryID
		if err := e.saveMutationReceipt(*receipt); err != nil {
			return "", false, fmt.Errorf("persist intent for %s: %w", write.path, err)
		}
	}
	if err := e.verifyPreflightState(write.resolved, write.preContent, true); err != nil {
		return "", false, e.abortPreparedTarget(receipt, index, fmt.Errorf("%s: %w", write.path, err))
	}
	id, err := e.snapshotAndPublish(op, write, &observation, staged)
	err = e.recordPreparedOutcome(receipt, index, write.path, observation, err)
	if err != nil {
		err = fmt.Errorf("%s: %w", write.path, err)
	}
	return id, observation.published, err
}

func (e *Engine) recordPreparedOutcome(receipt *MutationReceipt, index int, path string, observation mutationPublicationObservation, err error) error {
	if receipt == nil {
		return err
	}
	target := &receipt.Targets[index]
	target.Published = observation.published
	target.DirectoryDurable = observation.directoryDurable
	switch {
	case err == nil && target.DirectoryDurable:
		target.State = "published"
	case observation.published:
		target.State = "uncertain"
	default:
		target.State = "aborted"
	}
	if err != nil {
		receipt.State = "failed"
	}
	if saveErr := e.saveMutationReceipt(*receipt); saveErr != nil {
		err = errors.Join(err, fmt.Errorf("persist outcome for %s: %w", path, saveErr))
	}
	return err
}
