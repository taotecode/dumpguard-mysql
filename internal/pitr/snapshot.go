package pitr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type privateSnapshotFile interface {
	io.Reader
	io.Writer
	io.Seeker
	Name() string
	Stat() (os.FileInfo, error)
	Sync() error
	Close() error
}

type applySnapshot struct {
	file           privateSnapshotFile
	directory      string
	summary        sqlSummary
	sourceCloseErr error
}

func (service *Service) createApplySnapshot(
	ctx context.Context,
	source readSeekStatCloser,
	sourcePath string,
	expectedHash string,
	ops fileOps,
) (*applySnapshot, error) {
	directory, err := service.TempFactory()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create PITR snapshot directory: %w", err), source.Close())
	}
	directory, err = validateTempDirectory(directory, ops)
	if err != nil {
		return nil, errors.Join(err, source.Close())
	}
	canonicalSourcePath, err := ops.evalSymlinks(sourcePath)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("canonicalize original PITR SQL file: %w", err), source.Close())
	}
	canonicalSourcePath, err = filepath.Abs(canonicalSourcePath)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("make original PITR SQL file absolute: %w", err), source.Close())
	}
	if pathWithinDirectory(directory, canonicalSourcePath) {
		return nil, errors.Join(errors.New("PITR snapshot directory contains the original SQL file"), source.Close())
	}

	file, err := ops.createSnapshot(directory, "dumpguard-apply-*.sql")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create PITR SQL snapshot: %w", err), source.Close(), ops.removeAll(directory))
	}
	if file == nil {
		return nil, errors.Join(errors.New("create PITR SQL snapshot: factory returned a nil file"), source.Close(), ops.removeAll(directory))
	}
	path := file.Name()
	abandon := func(cause error) error {
		return errors.Join(cause, file.Close(), ops.removeAll(directory))
	}
	if !filepath.IsAbs(path) || filepath.Clean(filepath.Dir(path)) != directory {
		return nil, abandon(errors.New("PITR SQL snapshot escaped its private directory"))
	}
	if err := ops.chmod(path, 0o600); err != nil {
		return nil, abandon(fmt.Errorf("secure PITR SQL snapshot: %w", err))
	}

	summary, copyErr := summarizeSQL(ctx, io.TeeReader(source, file))
	sourceCloseErr := source.Close()
	syncErr := file.Sync()
	if err := errors.Join(copyErr, syncErr); err != nil {
		return nil, errors.Join(abandon(fmt.Errorf("copy PITR SQL snapshot: %w", err)), sourceCloseErr)
	}
	if summary.sha256 != expectedHash {
		return nil, errors.Join(
			abandon(fmt.Errorf("SQL SHA-256 mismatch: got %s, want %s", summary.sha256, expectedHash)),
			sourceCloseErr,
		)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, errors.Join(abandon(fmt.Errorf("rewind PITR SQL snapshot: %w", err)), sourceCloseErr)
	}
	openedIdentity, err := file.Stat()
	if err != nil {
		return nil, errors.Join(abandon(fmt.Errorf("inspect PITR SQL snapshot: %w", err)), sourceCloseErr)
	}
	if err := validatePrivateRegular(openedIdentity); err != nil {
		return nil, errors.Join(abandon(fmt.Errorf("validate PITR SQL snapshot: %w", err)), sourceCloseErr)
	}
	pathIdentity, err := ops.lstat(path)
	if err != nil {
		return nil, errors.Join(abandon(fmt.Errorf("inspect PITR SQL snapshot path: %w", err)), sourceCloseErr)
	}
	if !os.SameFile(openedIdentity, pathIdentity) {
		return nil, errors.Join(abandon(errors.New("PITR SQL snapshot identity changed before unlink")), sourceCloseErr)
	}
	if err := ops.remove(path); err != nil {
		return nil, errors.Join(abandon(fmt.Errorf("unlink PITR SQL snapshot: %w", err)), sourceCloseErr)
	}

	return &applySnapshot{
		file:           file,
		directory:      directory,
		summary:        summary,
		sourceCloseErr: sourceCloseErr,
	}, nil
}

func pathWithinDirectory(directory, path string) bool {
	relative, err := filepath.Rel(directory, filepath.Clean(path))
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func finishApplySnapshot(snapshot *applySnapshot, ops fileOps) error {
	if snapshot == nil {
		return nil
	}
	return errors.Join(snapshot.file.Close(), ops.removeAll(snapshot.directory))
}

func validateAppliedSQL(
	ctx context.Context,
	path string,
	expectedIdentity os.FileInfo,
	expectedHash string,
	ops fileOps,
) (string, error) {
	summary, currentIdentity, err := summarizeSQLPath(ctx, path, ops)
	if err != nil {
		return "", err
	}
	if !os.SameFile(expectedIdentity, currentIdentity) {
		return "", errors.New("applied SQL path no longer identifies the verified file")
	}
	if summary.sha256 != expectedHash {
		return "", fmt.Errorf("applied SQL no longer matches verified SHA-256: got %s, want %s", summary.sha256, expectedHash)
	}
	return retainedPrivateSQL(path, expectedIdentity, ops)
}
