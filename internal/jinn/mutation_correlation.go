package jinn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// MutationCorrelationVersion is the optional multi_edit request/history protocol.
const MutationCorrelationVersion = 1

// MutationCorrelation binds a host request to native publication history.
// Workspace and Targets are native output fields; callers must leave them empty.
// ArgsSHA256 hashes the exact args object bytes in the request envelope, not a
// re-encoded or canonicalized object. Struct-based callers use json.Marshal(args).
// This association is evidence for inspection, not retry or restoration authority.
type MutationCorrelation struct {
	Version    int      `json:"version"`
	RequestID  string   `json:"request_id"`
	ArgsSHA256 string   `json:"args_sha256"`
	Workspace  string   `json:"workspace,omitempty"`
	Targets    []string `json:"targets,omitempty"`
}

// DispatchRequest preserves ordinary dispatch while explicitly carrying optional
// correlation through the multi_edit preparation path. No Engine state is shared
// between requests; native fields are computed after edit validation/grouping.
func (e *Engine) DispatchRequest(ctx context.Context, req Request) (*ToolResult, map[string]any, error) {
	if req.MutationCorrelation == nil {
		return e.Dispatch(ctx, req.Tool, req.Args)
	}
	correlation, err := validateMutationCorrelation(req)
	if err != nil {
		return nil, nil, &ErrWithSuggestion{Err: err, Code: ErrCodeInvalidArgs}
	}
	if argsErr := validateToolArgs(req.Tool, req.Args); argsErr != nil {
		return nil, nil, argsErr
	}
	result, err := e.multiEditCorrelated(req.Args, correlation)
	return result, nil, err
}

func validateMutationCorrelation(req Request) (*MutationCorrelation, error) {
	c := req.MutationCorrelation
	if req.Tool != "multi_edit" || c.Version != MutationCorrelationVersion {
		return nil, errors.New("mutation_correlation: unsupported tool or version")
	}
	if len(req.RequestID) > 256 || strings.TrimSpace(req.RequestID) == "" || c.RequestID != req.RequestID {
		return nil, errors.New("mutation_correlation: request_id must match the nonempty envelope request_id (maximum 256 bytes)")
	}
	if c.Workspace != "" || len(c.Targets) != 0 {
		return nil, errors.New("mutation_correlation: workspace and targets are native fields")
	}
	raw := req.rawArgs
	if len(raw) == 0 {
		var err error
		raw, err = json.Marshal(req.Args)
		if err != nil {
			return nil, fmt.Errorf("mutation_correlation: encode args: %w", err)
		}
	} else {
		var decoded map[string]interface{}
		if err := json.Unmarshal(raw, &decoded); err != nil || !reflect.DeepEqual(decoded, req.Args) {
			return nil, errors.New("mutation_correlation: args changed after request decoding")
		}
	}
	hash := sha256.Sum256(raw)
	if c.ArgsSHA256 != hex.EncodeToString(hash[:]) {
		return nil, errors.New("mutation_correlation: args_sha256 does not match transported args")
	}
	bound := *c
	bound.Targets = nil
	return &bound, nil
}
