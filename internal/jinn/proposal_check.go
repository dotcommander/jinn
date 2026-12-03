package jinn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (e *Engine) checkProposal(ctx context.Context, record *changeProposalRecord, args map[string]any) error {
	command, timeout, err := e.proposalCheckRequest(record, args)
	if err != nil {
		return err
	}
	record.State = "checking"
	record.Check = nil
	if err = e.saveProposal(record); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "jinn-proposal-check-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err = materializeProposalFiles(dir, record.Files); err != nil {
		return err
	}
	checkEngine, err := NewWithConfig(dir, EngineConfig{Version: e.version, ShellMode: ShellModeSandboxed})
	if err != nil {
		return err
	}
	defer func() { _ = checkEngine.Close() }()
	checkEngine.shellExcludedReadRoot = e.workDir
	checkEngine.launchPolicy = e.launchPolicy
	checkEngine.execPath = append([]string(nil), e.execPath...)
	output, meta, runErr := checkEngine.runShell(ctx, map[string]any{"command": command, "timeout": timeout})
	exitCode, ok := meta["exit_code"].(int)
	if !ok {
		exitCode = -1
	}
	passed := runErr == nil && ok && exitCode == 0
	// A command that rewrites captured source checked a different version.
	passed = proposalFilesUnchanged(checkEngine, record.Files) && passed
	if runErr != nil {
		output += "\n" + runErr.Error()
	}
	if len(output) > 65536 {
		output = strings.ToValidUTF8(output[:65536], "") + "\n[output truncated]"
	}
	record.Check = &proposalCheck{Command: command, ManifestSHA256: record.ManifestSHA256, Passed: passed, Output: output, ExitCode: exitCode, At: time.Now().UTC()}
	record.State = "checked"
	return e.saveProposal(record)
}

func proposalMaterializedPath(dir, path string) (string, error) {
	if !filepath.IsLocal(filepath.FromSlash(path)) {
		return "", errors.New("invalid captured path")
	}
	return filepath.Join(dir, filepath.FromSlash(path)), nil
}

func (e *Engine) proposalCheckRequest(record *changeProposalRecord, args map[string]any) (string, int, error) {
	if record.State == "applying" || record.State == "applied" || record.State == "failed" {
		return "", 0, proposalError(ErrCodeConflict, "proposal cannot be checked in its current state")
	}
	if e.shellMode != ShellModeSandboxed {
		return "", 0, proposalError(ErrCodeCommandBlocked, "proposal checks require --shell-mode=sandboxed")
	}
	command := strArg(args, "command")
	if strings.TrimSpace(command) == "" {
		return "", 0, proposalError(ErrCodeInvalidArgs, "check requires command")
	}
	timeout := intArg(args, "timeout", 30)
	if timeout < 1 || timeout > 300 {
		return "", 0, proposalError(ErrCodeInvalidArgs, "timeout must be 1..300 seconds")
	}
	return command, timeout, nil
}

func materializeProposalFiles(dir string, files []proposalFile) error {
	for _, file := range files {
		path, err := proposalMaterializedPath(dir, file.Path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, file.Content, 0o600); err != nil {
			return err
		}
		if err := os.Chmod(path, os.FileMode(file.Mode)); err != nil {
			return err
		}
	}
	return nil
}

func proposalFilesUnchanged(engine *Engine, files []proposalFile) bool {
	passed := true
	for _, file := range files {
		path, err := engine.checkPath(file.Path)
		if err != nil {
			passed = false
			continue
		}
		data, info, err := engine.rootedReadFile(path, historyMaxBlobBytes)
		if err != nil || sha256HexBytes(data) != file.AfterSHA256 || uint32(info.Mode().Perm()) != file.Mode {
			passed = false
		}
	}
	return passed
}
