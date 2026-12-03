package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/dotcommander/jinn/internal/jinn"
)

func TestSpanStaleRecoveryProtocol(t *testing.T) {
	t.Parallel()
	next := &jinn.NextCall{Tool: "read_file", Arguments: map[string]any{"path": "source.txt", "start_line": 2, "end_line": 3, "include_span_refs": true}}
	err := fmt.Errorf("copy rejected: %w", &jinn.ErrWithSuggestion{Err: errors.New("stale source reference"), Code: jinn.ErrCodeStaleFile, Suggestion: "re-read original window", NextCall: next})
	response := errorResponse(err, nil, "copy-request")
	if response.ErrorCode != jinn.ErrCodeStaleFile || response.Meta["next_call"] != next {
		t.Fatalf("stdio response = %+v", response)
	}
	result := newMCPCallError("edit_file", "", nil, err)
	encoded, marshalErr := json.Marshal(result.StructuredContent)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	var output mcpCallErrorOutput
	if decodeErr := json.Unmarshal(encoded, &output); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if !result.IsError || output.NextCall == nil || output.NextCall.Tool != "read_file" || output.NextCall.Arguments["path"] != "source.txt" {
		t.Fatalf("MCP error = %s", encoded)
	}
}
