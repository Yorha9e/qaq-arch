package main

import (
	"context"
	"errors"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/backup"
)

func runBackupCreate(ctx context.Context, options globalOptions, args []string) (backup.Report, error) {
	var outputDir string
	var mode string
	var confirmStopped bool
	flags := newFlagSet("backup create")
	flags.StringVar(&outputDir, "output", "", "backup bundle output directory")
	flags.StringVar(&mode, "mode", "online", "online or offline")
	flags.BoolVar(&confirmStopped, "confirm-stopped", false, "confirm all QAQ services are stopped for offline backup")
	if err := flags.Parse(args); err != nil {
		return backup.Report{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return backup.Report{}, badRequest("%v", err)
	}
	outputDir = strings.TrimSpace(outputDir)
	mode = strings.TrimSpace(mode)
	if outputDir == "" {
		return backup.Report{}, badRequest("--output is required")
	}
	if mode != "online" && mode != "offline" {
		return backup.Report{}, badRequest("--mode must be online or offline")
	}
	if mode == "offline" && !confirmStopped {
		return backup.Report{}, badRequest("offline backup requires --confirm-stopped")
	}
	deployment, err := loadValidatedConfig(options.configPath)
	if err != nil {
		return backup.Report{}, err
	}
	report, err := backup.Create(ctx, backup.CreateOptions{
		DatabasePath:   deployment.Storage.Path,
		SnapshotRoot:   deployment.Snapshot.Root,
		UploadRoot:     deployment.Upload.Root,
		OutputDir:      outputDir,
		Mode:           mode,
		ConfirmStopped: confirmStopped,
	})
	if err != nil {
		return backup.Report{}, backupCommandError(err)
	}
	return report, nil
}

func runBackupVerify(ctx context.Context, _ globalOptions, args []string) (backup.Report, error) {
	var backupDir string
	flags := newFlagSet("backup verify")
	flags.StringVar(&backupDir, "backup", "", "backup bundle directory")
	if err := flags.Parse(args); err != nil {
		return backup.Report{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return backup.Report{}, badRequest("%v", err)
	}
	backupDir = strings.TrimSpace(backupDir)
	if backupDir == "" {
		return backup.Report{}, badRequest("--backup is required")
	}
	report, err := backup.Verify(ctx, backupDir)
	if err != nil {
		return backup.Report{}, backupCommandError(err)
	}
	return report, nil
}

func runBackupRestore(ctx context.Context, _ globalOptions, args []string) (backup.Report, error) {
	var backupDir string
	var databasePath string
	var snapshotRoot string
	var uploadRoot string
	var force bool
	var confirmStopped bool
	flags := newFlagSet("backup restore")
	flags.StringVar(&backupDir, "backup", "", "backup bundle directory")
	flags.StringVar(&databasePath, "database", "", "restored SQLite database path")
	flags.StringVar(&snapshotRoot, "snapshot-root", "", "restored snapshot root")
	flags.StringVar(&uploadRoot, "upload-root", "", "restored upload root")
	flags.BoolVar(&force, "force", false, "overwrite existing bundle paths")
	flags.BoolVar(&confirmStopped, "confirm-stopped", false, "confirm all QAQ services are stopped before replacing an existing database")
	if err := flags.Parse(args); err != nil {
		return backup.Report{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return backup.Report{}, badRequest("%v", err)
	}
	backupDir = strings.TrimSpace(backupDir)
	databasePath = strings.TrimSpace(databasePath)
	snapshotRoot = strings.TrimSpace(snapshotRoot)
	uploadRoot = strings.TrimSpace(uploadRoot)
	if backupDir == "" || databasePath == "" || snapshotRoot == "" || uploadRoot == "" {
		return backup.Report{}, badRequest("--backup, --database, --snapshot-root, and --upload-root are required")
	}
	report, err := backup.Restore(ctx, backup.RestoreOptions{
		BackupDir:      backupDir,
		DatabasePath:   databasePath,
		SnapshotRoot:   snapshotRoot,
		UploadRoot:     uploadRoot,
		Force:          force,
		ConfirmStopped: confirmStopped,
	})
	if err != nil {
		return backup.Report{}, backupCommandError(err)
	}
	return report, nil
}

func backupCommandError(err error) error {
	switch {
	case errors.Is(err, backup.ErrConfirmationRequired):
		return badRequest("%v", err)
	case errors.Is(err, backup.ErrTargetExists), errors.Is(err, backup.ErrTargetNotEmpty):
		return apierr.New(apierr.CodeConflict, err.Error())
	case errors.Is(err, backup.ErrVerificationFailed):
		return apierr.New(apierr.CodeValidationFailed, err.Error())
	default:
		return internalError("%v", err)
	}
}
