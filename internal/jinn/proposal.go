package jinn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const (
	proposalMaxFiles      = 100
	proposalMaxBytes      = 16 << 20
	proposalMaxRecords    = 20
	proposalStoreMaxBytes = 64 << 20
)

type proposalFile struct {
	Path         string `json:"path"`
	Before       []byte `json:"before"`
	Content      []byte `json:"content"`
	BeforeSHA256 string `json:"before_sha256"`
	AfterSHA256  string `json:"after_sha256"`
	Mode         uint32 `json:"mode"`
	Target       bool   `json:"target"`
}

type proposalCheck struct {
	Command        string    `json:"command"`
	ManifestSHA256 string    `json:"manifest_sha256"`
	Passed         bool      `json:"passed"`
	Output         string    `json:"output"`
	ExitCode       int       `json:"exit_code"`
	At             time.Time `json:"at"`
}

type changeProposalRecord struct {
	Version        int            `json:"version"`
	ID             string         `json:"proposal_id"`
	Workspace      string         `json:"workspace"`
	CreatedAt      time.Time      `json:"created_at"`
	State          string         `json:"state"`
	ManifestSHA256 string         `json:"manifest_sha256"`
	Files          []proposalFile `json:"files"`
	Check          *proposalCheck `json:"check,omitempty"`
	Applied        []string       `json:"applied,omitempty"`
	Failure        string         `json:"failure,omitempty"`
}

func (e *Engine) proposalDir() string {
	return filepath.Join(filepath.Dir(e.historyDir()), "proposals", filepath.Base(e.historyDir()))
}

func proposalError(code, message string) error {
	return &ErrWithSuggestion{Err: errors.New(message), Code: code, Suggestion: "inspect the proposal and prepare a fresh proposal when its inputs change"}
}

func (e *Engine) changeProposal(ctx context.Context, args map[string]any) (*ToolResult, error) {
	var result *ToolResult
	err := withFileLock(mutationLockForKey(e.workDir+"\x00<proposals>"), func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var record *changeProposalRecord
		var err error
		if strArg(args, "action") == "prepare" {
			record, err = e.prepareProposal(args)
		} else {
			record, err = e.loadProposal(strArg(args, "proposal_id"))
			if err != nil {
				return err
			}
			switch strArg(args, "action") {
			case "inspect":
			case "check":
				err = e.checkProposal(ctx, record, args)
			case "apply":
				err = e.applyProposal(record)
			case "discard":
				err = os.Remove(filepath.Join(e.proposalDir(), record.ID+".json"))
				record.State = "discarded"
			default:
				return proposalError(ErrCodeInvalidArgs, "unknown change_proposal action")
			}
		}
		if err != nil {
			return err
		}
		result, err = e.proposalResult(record)
		return err
	})
	return result, err
}

func proposalManifest(files []proposalFile) string {
	data, _ := json.Marshal(files)
	return sha256HexBytes(data)
}

func (e *Engine) saveProposal(record *changeProposalRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(data) > proposalMaxBytes*3 {
		return proposalError(ErrCodeResourceLimit, "proposal record exceeds storage limit")
	}
	if err := e.proposalCapacity(record.ID, int64(len(data))); err != nil {
		return err
	}
	return atomicWriteJSON(filepath.Join(e.proposalDir(), record.ID+".json"), record)
}

func (e *Engine) loadProposal(id string) (*changeProposalRecord, error) {
	decoded, err := hex.DecodeString(id)
	if err != nil || len(decoded) != 16 {
		return nil, proposalError(ErrCodeInvalidArgs, "proposal_id must be a 32-character hex ID")
	}
	f, err := os.Open(filepath.Join(e.proposalDir(), id+".json"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > proposalMaxBytes*3 {
		return nil, proposalError(ErrCodeResourceLimit, "invalid proposal record size")
	}
	var record changeProposalRecord
	if err := json.NewDecoder(io.LimitReader(f, proposalMaxBytes*3+1)).Decode(&record); err != nil {
		return nil, err
	}
	if err := e.validateProposalRecord(&record, id); err != nil {
		return nil, err
	}
	return &record, nil
}

func (e *Engine) validateProposalRecord(record *changeProposalRecord, id string) error {
	if record.Version != 1 || record.ID != id || record.Workspace != e.workDir {
		return proposalError(ErrCodeConflict, "proposal manifest identity mismatch")
	}
	if len(record.Files) == 0 || len(record.Files) > proposalMaxFiles || proposalManifest(record.Files) != record.ManifestSHA256 {
		return proposalError(ErrCodeConflict, "proposal manifest identity mismatch")
	}
	for _, file := range record.Files {
		if sha256HexBytes(file.Before) != file.BeforeSHA256 || sha256HexBytes(file.Content) != file.AfterSHA256 {
			return proposalError(ErrCodeConflict, "proposal content checksum mismatch")
		}
	}
	return nil
}

func (e *Engine) proposalCapacity(id string, bytes int64) error {
	entries, err := os.ReadDir(e.proposalDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	count := 1
	total := bytes
	for _, entry := range entries {
		if entry.Name() == id+".json" {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		count++
		total += info.Size()
	}
	if count > proposalMaxRecords || total > proposalStoreMaxBytes {
		return proposalError(ErrCodeResourceLimit, "proposal storage is full; discard completed or unused proposals")
	}
	return nil
}

func newProposalID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("proposal ID: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}
