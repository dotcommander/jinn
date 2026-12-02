package jinn

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
)

// withFileLock serializes cross-process critical sections using the platform
// file lock (created 0o600 if absent; parent dir created 0o700). Each call opens
// its own handle so concurrent goroutines also contend on the lock.
// IMPORTANT: lockPath must never be deleted while in use — callers keep it
// OUTSIDE any directory they RemoveAll (unlink-while-locked lets two
// processes hold the lock on different inodes).
func withFileLock(lockPath string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := lockFile(f); err != nil {
		return err
	}
	defer func() { _ = unlockFile(f) }()
	return fn()
}

func mutationLockForKey(key string) string {
	digest := sha256.Sum256([]byte(key))
	base := os.Getenv("JINN_CONFIG_DIR")
	if base == "" {
		if configDir, err := os.UserConfigDir(); err == nil {
			base = configDir
		} else {
			base = os.TempDir()
		}
	}
	return filepath.Join(base, "jinn", "locks", hex.EncodeToString(digest[:])+".lock")
}

func (e *Engine) mutationLockPath() string {
	return mutationLockForKey(e.workDir + "\x00<workspace-mutations>")
}

func (e *Engine) withTargetLocks(resolved []string, fn func() error) error {
	return withFileLock(e.mutationLockPath(), func() error {
		return e.withTargetLocksOnly(resolved, fn)
	})
}

func (e *Engine) withTargetLocksOnly(resolved []string, fn func() error) error {
	paths := make([]string, 0, len(resolved))
	for _, target := range resolved {
		abs, err := filepath.Abs(target)
		if err != nil {
			return err
		}
		paths = append(paths, abs)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	var lock func(int) error
	lock = func(index int) error {
		if index == len(paths) {
			return fn()
		}
		// Overlapping workspace roots share the same destination lock.
		return withFileLock(mutationLockForKey(paths[index]), func() error { return lock(index + 1) })
	}
	return lock(0)
}
