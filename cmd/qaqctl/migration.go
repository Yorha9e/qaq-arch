package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/Yorha9e/qaq-arch/internal/apierr"
	"github.com/Yorha9e/qaq-arch/internal/migration"
)

func runMigration(ctx context.Context, args []string) (migration.Report, error) {
	if len(args) == 0 {
		return migration.Report{}, badRequest("usage: qaqctl migration expand|backfill|verify|status|switch|rollback|clear|contract-plan")
	}
	stage := args[0]
	flagsArgs := args[1:]
	options := migration.Options{
		TenantID:      "internal",
		Actor:         strings.TrimSpace(os.Getenv("QAQ_ACTOR")),
		BatchSize:     migration.DefaultBatchSize,
		BusyTimeoutMS: migration.DefaultBusyTimeoutMS,
	}
	flags := newFlagSet("migration " + stage)
	flags.StringVar(&options.Actor, "actor", options.Actor, "actor identity (defaults to QAQ_ACTOR)")
	flags.StringVar(&options.TenantID, "tenant", options.TenantID, "tenant ID")
	flags.StringVar(&options.TenantID, "tenant-id", options.TenantID, "tenant ID (alias)")
	flags.IntVar(&options.BusyTimeoutMS, "busy-timeout-ms", options.BusyTimeoutMS, "SQLite busy timeout in milliseconds")

	switch stage {
	case "expand", "status":
		registerMigrationTargetFlags(flags, &options)
	case "backfill", "verify":
		registerMigrationTargetFlags(flags, &options)
		registerMigrationSourceFlags(flags, &options)
		if stage == "backfill" {
			flags.IntVar(&options.BatchSize, "batch-size", options.BatchSize, "maximum source rows per write transaction")
		}
	default:
		return migration.Report{}, badRequest("unknown migration command %q", stage)
	}
	if err := flags.Parse(flagsArgs); err != nil {
		return migration.Report{}, badRequest("%v", err)
	}
	if err := rejectPositionalArgs(flags); err != nil {
		return migration.Report{}, badRequest("%v", err)
	}
	if strings.TrimSpace(options.TargetPath) == "" {
		return migration.Report{}, badRequest("--target is required")
	}
	if stage == "backfill" || stage == "verify" {
		if strings.TrimSpace(options.SourcePath) == "" {
			return migration.Report{}, badRequest("--source is required")
		}
	}
	if strings.TrimSpace(options.TenantID) == "" {
		return migration.Report{}, badRequest("--tenant must not be empty")
	}
	options.Actor = strings.TrimSpace(options.Actor)
	if stage != "status" && options.Actor == "" {
		return migration.Report{}, badRequest("--actor is required (or set QAQ_ACTOR)")
	}
	if options.BatchSize <= 0 {
		return migration.Report{}, badRequest("--batch-size must be positive")
	}
	if options.BusyTimeoutMS < 0 {
		return migration.Report{}, badRequest("--busy-timeout-ms must be non-negative")
	}

	var report migration.Report
	var err error
	switch stage {
	case "expand":
		report, err = migration.Expand(ctx, options)
	case "backfill":
		report, err = migration.Backfill(ctx, options)
	case "verify":
		report, err = migration.Verify(ctx, options)
	case "status":
		report, err = migration.Status(ctx, options)
	}
	if err != nil {
		return report, migrationOperationError(stage, err, report)
	}
	return report, nil
}

func registerMigrationTargetFlags(flags *flag.FlagSet, options *migration.Options) {
	flags.StringVar(&options.TargetPath, "target", "", "target SQLite database path")
	flags.StringVar(&options.TargetPath, "target-path", "", "target SQLite database path (alias)")
}

func registerMigrationSourceFlags(flags *flag.FlagSet, options *migration.Options) {
	flags.StringVar(&options.SourcePath, "source", "", "legacy SQLite database path (opened read-only)")
	flags.StringVar(&options.SourcePath, "source-path", "", "legacy SQLite database path (alias)")
}

func migrationOperationError(stage string, cause error, report migration.Report) error {
	code := apierr.CodeInternal
	message := fmt.Sprintf("migration %s failed", stage)
	detail := report.Error
	if detail == "" {
		detail = cause.Error()
	}
	if strings.Contains(detail, "source/target mismatch") ||
		strings.Contains(detail, "existing target row differs") ||
		strings.Contains(detail, "disappeared after") ||
		strings.Contains(detail, "checkpoint") {
		code = apierr.CodeValidationFailed
	}
	envelope := apierr.New(code, message).
		WithDetail("stage", stage).
		WithDetail("cause", detail).
		WithDetail("report", report)
	return envelope
}
