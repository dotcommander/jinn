package jinn

import (
	"errors"
	"fmt"
	"strings"
)

// appliedRef records one file already written during a batch, for
// partial-failure reporting. undoID may be "" (snapshots are best-effort).
type appliedRef struct{ path, undoID, resolved string }

// uncertain identifies a rename that succeeded before a later durability,
// history, or receipt error. Retrying it could overwrite current content.
type partialApplyInfo struct {
	op        string
	applied   []appliedRef
	unstarted []string
	failed    string
	uncertain *appliedRef
	total     int
}

func partialApplyErr(info partialApplyInfo, failErr error) error {
	op, applied, unstarted, failed, total := info.op, info.applied, info.unstarted, info.failed, info.total
	if len(applied) == 0 && info.uncertain == nil {
		return failErr
	}
	parts := make([]string, len(applied))
	committed := make(map[string]bool)
	for i, a := range applied {
		key := a.resolved
		if key == "" {
			key = a.path
		}
		committed[key] = true
		if a.undoID != "" {
			parts[i] = fmt.Sprintf("%s (undo id=%s)", a.path, a.undoID)
		} else {
			parts[i] = a.path
		}
	}
	if u := info.uncertain; u != nil {
		return &ErrWithSuggestion{
			Err: fmt.Errorf("%s: %w [batch: partial=%d; committed=[%s]; uncertain=%s (undo id=%s); publication=%d; unstarted=[%s]]",
				op, failErr, len(committed), strings.Join(parts, ", "), u.path, u.undoID, total, strings.Join(unstarted, ", ")),
			Suggestion: "the rename succeeded. Reconcile the uncertain target's current checksum and history ID before another mutation. Only unstarted members are candidates for a fresh retry",
			Code:       ErrCodeConflict,
		}
	}
	receipt := fmt.Sprintf(" [batch: partial=%d; failed=%s; publication=%d; unstarted=%s]",
		len(parts), failed, total, strings.Join(unstarted, ", "))
	code := ErrCodeConflict
	var sErr *ErrWithSuggestion
	if errors.As(failErr, &sErr) && sErr.Code != "" {
		code = sErr.Code
	}
	return &ErrWithSuggestion{
		Err: fmt.Errorf("%s: partial apply — %d of %d files already written: %s; %w%s",
			op, len(committed), total, strings.Join(parts, ", "), failErr, receipt),
		Suggestion: `restore already-applied files with undo action="restore" id=<id>, then fix the error and retry only the failed and unstarted members`,
		Code:       code,
	}
}
