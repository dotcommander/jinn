package jinn

import (
	"fmt"
	"path/filepath"
	"strings"
)

// isRedundantNotFound reports whether an applyEdit "not found" error should be
// skipped because the same old_text→new_text pair was already applied to this file
// (the model likely over-counted occurrences).
func isRedundantNotFound(err error, pairs map[pairKey]int, key pairKey) bool {
	if !strings.Contains(err.Error(), "old_text not found") {
		return false
	}
	return pairs[key] > 0
}

// applyPendingEdits runs applyEdit against accumulated per-file content for
// each rawEntry, collects successes into pendingEdit slice and failures into
// editStatus slice, then returns an error if any validation failures occurred.
// It does NOT write files; all writes are deferred to the caller.
func applyPendingEdits(rawEntries []rawEntry) ([]pendingEdit, error) {
	accumulatedContent := make(map[string]string)
	var edits []pendingEdit
	var statuses []editStatus

	// Track applied old_text→new_text pairs per file for redundant edit detection.
	appliedPairs := make(map[string]map[pairKey]int) // resolved -> pair -> count applied

	for _, re := range rawEntries {
		var data []byte
		if accumulated, ok := accumulatedContent[re.resolved]; ok {
			data = []byte(accumulated)
		} else {
			data = re.origData
		}

		updated, fuzzy, info, err := applyEdit(data, re.oldText, re.newText, re.fuzzyIndent)
		if err != nil {
			// Redundant edit skip: if the same old_text→new_text pair was already
			// applied in this file, the model likely over-counted occurrences.
			// Skip gracefully instead of aborting the entire batch.
			if isRedundantNotFound(err, appliedPairs[re.resolved], pairKey{re.oldText, re.newText}) {
				continue
			}
			statuses = append(statuses, editStatus{
				File:      re.path,
				EditIndex: re.idx,
				Status:    "error",
				ErrorCode: ErrCodeEditNotFound,
				Error:     err.Error(),
			})
			continue
		}

		if updated == string(data) {
			statuses = append(statuses, editStatus{
				File:      re.path,
				EditIndex: re.idx,
				Status:    "error",
				ErrorCode: ErrCodeEditNoChange,
				Error:     fmt.Sprintf("edits[%d] %s: edit produced no changes", re.idx, re.path),
			})
			continue
		}

		// Record applied pair for redundant detection.
		if appliedPairs[re.resolved] == nil {
			appliedPairs[re.resolved] = make(map[pairKey]int)
		}
		appliedPairs[re.resolved][pairKey{re.oldText, re.newText}]++

		accumulatedContent[re.resolved] = updated

		edits = append(edits, pendingEdit{
			path:        re.path,
			resolved:    re.resolved,
			oldText:     re.oldText,
			newText:     re.newText,
			updated:     updated,
			fuzzy:       fuzzy,
			matchInfo:   info,
			showContext: re.showContext,
			preContent:  data,
		})
	}

	if err := batchStatusError(statuses, len(rawEntries)); err != nil {
		return nil, err
	}

	return edits, nil
}

// writeResult aggregates the per-edit output of writePendingEdits.
type writeResult struct {
	results   []string
	firstLine int
	allDiffs  []string
}

// dryRunResult builds the [dry-run] preview ToolResult without writing files.
func dryRunResult(edits []pendingEdit) *ToolResult {
	var previews []string
	for _, ed := range edits {
		dr := generateEditDiff(string(ed.preContent), ed.updated, ed.path, ed.matchInfo, ed.oldText, ed.newText, 3)
		if dr.Diff != "" {
			previews = append(previews, dr.Diff)
		}
	}
	return &ToolResult{
		Text: fmt.Sprintf("[dry-run] %d edits validated:\n%s", len(edits), strings.Join(previews, "\n")),
	}
}

// writePendingEdits records snapshots and atomically writes each edit in order,
// returning per-edit result lines, the first changed line, and collected diffs.
func (e *Engine) writePendingEdits(edits []pendingEdit, correlation ...*MutationCorrelation) (writeResult, error) {
	var wr writeResult
	for _, ed := range edits {
		dr := generateEditDiff(string(ed.preContent), ed.updated, ed.path, ed.matchInfo, ed.oldText, ed.newText, 3)
		if dr.Diff != "" {
			wr.allDiffs = append(wr.allDiffs, dr.Diff)
		}
		if wr.firstLine == 0 || ed.matchInfo.startLine < wr.firstLine {
			wr.firstLine = ed.matchInfo.startLine
		}
	}
	order := make([]string, 0, len(edits))
	grouped := make(map[string]pendingEdit)
	for _, ed := range edits {
		if previous, ok := grouped[ed.resolved]; ok {
			ed.preContent = previous.preContent
		} else {
			order = append(order, ed.resolved)
		}
		grouped[ed.resolved] = ed
	}
	writes := make([]preparedWrite, 0, len(order))
	for _, resolved := range order {
		ed := grouped[resolved]
		writes = append(writes, preparedWrite{
			resolved:   ed.resolved,
			path:       ed.path,
			preContent: ed.preContent,
			updated:    ed.updated,
		})
	}
	if len(correlation) > 0 && correlation[0] != nil {
		if err := e.bindPreparedWrites(writes, order, correlation[0]); err != nil {
			return writeResult{}, err
		}
	}
	if err := e.commitPreparedWrites("multi_edit", writes, func(index int) {
		wr.results = append(wr.results, e.describePendingEdit(grouped[order[index]]))
	}); err != nil {
		return writeResult{}, err
	}
	return wr, nil
}

func (e *Engine) bindPreparedWrites(writes []preparedWrite, order []string, correlation *MutationCorrelation) error {
	bound := *correlation
	workspace, err := filepath.Abs(e.historyOwnerEngine().workDir)
	if err != nil {
		return err
	}
	bound.Workspace = workspace
	bound.Targets = make([]string, 0, len(order))
	for _, resolved := range order {
		target, err := e.historyOwnerEngine().rootRelative(resolved)
		if err != nil {
			return err
		}
		bound.Targets = append(bound.Targets, target)
	}
	for i := range writes {
		writes[i].correlation = &bound
	}
	return nil
}

func (e *Engine) describePendingEdit(ed pendingEdit) string {
	line := fmt.Sprintf("edited %s", ed.path)
	if ed.fuzzy {
		line += " (fuzzy match)"
	}
	if ed.showContext > 0 {
		if data, _, rerr := e.readRegularFile(ed.resolved, maxFileSize); rerr == nil {
			newLineCount := strings.Count(ed.newText, "\n") + 1
			line += fmt.Sprintf("\n--- context ---\n%s", formatEditContext(data, ed.matchInfo, newLineCount, ed.showContext))
		}
	}
	return line
}

// buildEditDetails aggregates per-edit match info into the editDetails summary.
func buildEditDetails(edits []pendingEdit, firstLine int, allDiffs []string) editDetails {
	var lastLine int
	var matchType string
	var fuzzyNormalized string
	for _, ed := range edits {
		newLineCount := strings.Count(ed.newText, "\n") + 1
		if lcl := ed.matchInfo.startLine + newLineCount - 1; lcl > lastLine {
			lastLine = lcl
		}
		if ed.fuzzy {
			matchType = "fuzzy"
			fuzzyNormalized = "whitespace_and_quotes"
		} else if matchType == "" {
			matchType = "exact"
		}
	}
	return editDetails{
		Diff:             strings.Join(allDiffs, "\n"),
		FirstChangedLine: firstLine,
		LastChangedLine:  lastLine,
		MatchType:        matchType,
		FuzzyNormalized:  fuzzyNormalized,
	}
}
