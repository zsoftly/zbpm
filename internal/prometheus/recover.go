package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/prometheus/prometheus/tsdb"
)

// RecoverHead only accepts a caller-created writable copy. It never opens the
// protected source as a TSDB and writes the recovered block only below Output.
type RecoverHeadOptions struct {
	ProtectedSource string
	ScratchCopy     string
	Output          string
	Manifest        string
	AllowScratch    bool
}

type RecoveryManifest struct {
	Format          string `json:"format"`
	ProtectedSource string `json:"protected_source"`
	ScratchCopy     string `json:"scratch_copy"`
	RecoveredBlock  string `json:"recovered_block"`
	ProtectedDigest string `json:"protected_digest"`
	ScratchDigest   string `json:"scratch_digest"`
	RecoveredDigest string `json:"recovered_digest"`
	Complete        bool   `json:"complete"`
	Reason          string `json:"reason,omitempty"`
}

func RecoverHead(ctx context.Context, options RecoverHeadOptions) (RecoveryManifest, error) {
	if ctx.Err() != nil {
		return RecoveryManifest{}, ctx.Err()
	}
	if !options.AllowScratch {
		return RecoveryManifest{}, errors.New("head recovery requires explicit scratch-copy opt-in")
	}
	protected, err := absoluteExisting(options.ProtectedSource)
	if err != nil {
		return RecoveryManifest{}, err
	}
	scratch, err := absoluteExisting(options.ScratchCopy)
	if err != nil {
		return RecoveryManifest{}, err
	}
	output, err := absoluteNew(options.Output)
	if err != nil {
		return RecoveryManifest{}, err
	}
	if overlaps(protected, scratch) || overlaps(protected, output) || overlaps(scratch, output) {
		return RecoveryManifest{}, errors.New("protected source, scratch copy, and output must be disjoint paths")
	}
	protectedDigest, err := directorySHA256(protected)
	if err != nil {
		return RecoveryManifest{}, err
	}
	scratchDigest, err := directorySHA256(scratch)
	if err != nil {
		return RecoveryManifest{}, err
	}
	if protectedDigest != scratchDigest {
		return RecoveryManifest{}, errors.New("scratch copy does not exactly match protected source")
	}
	state, err := sourceState(scratch)
	if err != nil {
		return RecoveryManifest{}, err
	}
	if state.WBLFiles != "0" || state.ExemplarFiles != "0" {
		return RecoveryManifest{}, errors.New("WBL or exemplar recovery is unsupported; refusing incomplete recovery")
	}
	if err := os.Mkdir(output, 0o700); err != nil {
		return RecoveryManifest{}, err
	}
	db, err := tsdb.OpenDBReadOnly(scratch, output, slog.Default())
	if err != nil {
		return RecoveryManifest{}, err
	}
	if err := db.FlushWAL(output); err != nil {
		closeReadOnly(db)
		return RecoveryManifest{}, fmt.Errorf("recover copied WAL/head: %w", err)
	}
	if err := db.Close(); err != nil {
		return RecoveryManifest{}, fmt.Errorf("close copied WAL recovery: %w", err)
	}
	entries, err := os.ReadDir(output)
	if err != nil {
		return RecoveryManifest{}, err
	}
	var block string
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "tmp_dbro_sandbox" {
			block = filepath.Join(output, entry.Name())
		}
	}
	if block == "" {
		return RecoveryManifest{}, errors.New("WAL recovery wrote no block")
	}
	recoveredDigest, err := directorySHA256(block)
	if err != nil {
		return RecoveryManifest{}, err
	}
	manifest := RecoveryManifest{Format: "betterpulse-prometheus-head-recovery-v1", ProtectedSource: protected, ScratchCopy: scratch, RecoveredBlock: block, ProtectedDigest: protectedDigest, ScratchDigest: scratchDigest, RecoveredDigest: recoveredDigest, Complete: true}
	if options.Manifest != "" {
		data, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return RecoveryManifest{}, err
		}
		if err := os.WriteFile(options.Manifest, append(data, '\n'), 0o600); err != nil {
			return RecoveryManifest{}, err
		}
	}
	return manifest, nil
}

func absoluteExisting(path string) (string, error) {
	if path == "" {
		return "", errors.New("path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
func absoluteNew(path string) (string, error) {
	if path == "" {
		return "", errors.New("path is required")
	}
	parent, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}
func overlaps(left, right string) bool {
	return left == right || strings.HasPrefix(left, right+string(os.PathSeparator)) || strings.HasPrefix(right, left+string(os.PathSeparator))
}
