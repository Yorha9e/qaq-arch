ROOT := $(dir $(abspath $(lastword $(MAKEFILE_LIST))))
CONFIG ?= deploy/config.example.toml
POWERSHELL ?= powershell
PYTHON ?= python
NODE ?= node
PACKAGE_VERSION ?= dev
PACKAGE_OUTPUT ?=
RELEASE_ARGS ?=

ifeq ($(OS),Windows_NT)
  BOOTSTRAP_CMD = $(POWERSHELL) -NoProfile -ExecutionPolicy Bypass -File scripts/bootstrap-tools.ps1
  GENERATE_CMD = $(POWERSHELL) -NoProfile -ExecutionPolicy Bypass -File scripts/generate.ps1
  GENERATE_CHECK_CMD = $(POWERSHELL) -NoProfile -ExecutionPolicy Bypass -File scripts/generate.ps1 -Check
  CHECK_CMD = $(POWERSHELL) -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1 -Mode check
  TEST_CMD = $(POWERSHELL) -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1 -Mode test
  RACE_CMD = $(POWERSHELL) -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1 -Mode race
  AUDIT_CMD = $(POWERSHELL) -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1 -Mode audit
  GOLDEN_CMD = bash scripts/export-legacy-golden.sh
  PARITY_CMD = $(POWERSHELL) -NoProfile -ExecutionPolicy Bypass -File scripts/parity.ps1
  SMOKE_CMD = bash scripts/smoke.sh
  SMOKE_MTLS_CMD = bash scripts/smoke-mtls.sh
  RUN_CMD = $(POWERSHELL) -NoProfile -ExecutionPolicy Bypass -File scripts/run.ps1 -Config "$(CONFIG)"
  CLEAN_CMD = $(POWERSHELL) -NoProfile -Command "Remove-Item -Force -Recurse -ErrorAction SilentlyContinue bin,out,dist,var,coverage.out,.tools/tmp"
else
  BOOTSTRAP_CMD = bash scripts/bootstrap-tools.sh
  GENERATE_CMD = bash scripts/generate.sh
  GENERATE_CHECK_CMD = bash scripts/generate.sh --check
  CHECK_CMD = bash scripts/check.sh check
  TEST_CMD = bash scripts/check.sh test
  RACE_CMD = bash scripts/check.sh race
  AUDIT_CMD = bash scripts/check.sh audit
  GOLDEN_CMD = bash scripts/export-legacy-golden.sh
  PARITY_CMD = bash scripts/parity.sh
  SMOKE_CMD = bash scripts/smoke.sh
  SMOKE_MTLS_CMD = bash scripts/smoke-mtls.sh
  RUN_CMD = bash scripts/run.sh --config "$(CONFIG)"
  CLEAN_CMD = rm -rf bin out dist var coverage.out .tools/tmp
endif

MIGRATION_DRILL_CMD = bash scripts/migration-drill.sh
BACKUP_RESTORE_DRILL_CMD = bash scripts/backup-restore-drill.sh

.PHONY: bootstrap tools generate generate-check golden parity check test race audit smoke smoke-mtls plugin-test plugin-smoke migration-drill backup-restore-drill package-test package package-verify release-check run clean help

bootstrap: tools

tools:
	@cd "$(ROOT)" && $(BOOTSTRAP_CMD)

generate: tools
	@cd "$(ROOT)" && $(GENERATE_CMD)

generate-check: tools
	@cd "$(ROOT)" && $(GENERATE_CHECK_CMD)

golden:
	@cd "$(ROOT)" && $(GOLDEN_CMD)

parity:
	@cd "$(ROOT)" && $(PARITY_CMD)

check:
	@cd "$(ROOT)" && $(CHECK_CMD)

test:
	@cd "$(ROOT)" && $(TEST_CMD)

race:
	@cd "$(ROOT)" && $(RACE_CMD)

audit: tools
	@cd "$(ROOT)" && $(AUDIT_CMD)

smoke:
	@cd "$(ROOT)" && $(SMOKE_CMD)

smoke-mtls:
	@cd "$(ROOT)" && $(SMOKE_MTLS_CMD)

plugin-test:
	@cd "$(ROOT)" && $(NODE) --test omkc-plugins/qaq-query/server.test.mjs

plugin-smoke:
	@cd "$(ROOT)" && $(PYTHON) scripts/plugin-smoke.py

migration-drill:
	@cd "$(ROOT)" && $(MIGRATION_DRILL_CMD)

backup-restore-drill:
	@cd "$(ROOT)" && $(BACKUP_RESTORE_DRILL_CMD)

package-test:
	@cd "$(ROOT)" && $(PYTHON) -m unittest scripts/test_release_gate.py delivery/scripts/test_package.py

package:
	@cd "$(ROOT)" && $(PYTHON) delivery/scripts/package.py --version "$(PACKAGE_VERSION)" $(if $(strip $(PACKAGE_OUTPUT)),--output "$(PACKAGE_OUTPUT)") $(RELEASE_ARGS)

package-verify:
	@cd "$(ROOT)" && $(PYTHON) -c "import sys; sys.argv[1] or sys.exit('PACKAGE_OUTPUT is required for package-verify')" "$(PACKAGE_OUTPUT)"
	@cd "$(ROOT)" && $(PYTHON) delivery/scripts/package.py --verify "$(PACKAGE_OUTPUT)"

release-check:
	@cd "$(ROOT)" && $(PYTHON) scripts/release_gate.py --version "$(PACKAGE_VERSION)" $(if $(strip $(PACKAGE_OUTPUT)),--output "$(PACKAGE_OUTPUT)") $(RELEASE_ARGS)

run:
	@cd "$(ROOT)" && $(RUN_CMD)

clean:
	@cd "$(ROOT)" && $(CLEAN_CMD)

help:
	@echo "bootstrap      Install pinned Go tools into .tools (alias: tools)"
	@echo "generate       Generate code from api/proto contracts"
	@echo "generate-check Verify generated outputs are current"
	@echo "golden         Export legacy recall golden through go test overlay"
	@echo "parity         Compare qaq-arch recall against checked-in golden"
	@echo "check          gofmt + go build + go vet"
	@echo "test           go test ./... -count=1"
	@echo "race           go test -race ./... -count=1"
	@echo "audit          Static audit + go mod tidy -diff + verify + govulncheck"
	@echo "smoke          Run the three-process ingest/search/verify-chain smoke"
	@echo "smoke-mtls     Run the three-process mTLS ingest/search/snapshot/admin smoke"
	@echo "plugin-test    Run the Plugin Node contract tests"
	@echo "plugin-smoke   Run the real Plugin stdio smoke in v1, auto, and legacy modes"
	@echo "migration-drill Run expand/backfill/verify/switch/rollback/contract-plan drill"
	@echo "backup-restore-drill Run online backup, index restart, restore and RPO/RTO drill"
	@echo "package-test   Run release/package unit tests"
	@echo "package        Build a delivery package (PACKAGE_VERSION/PACKAGE_OUTPUT/RELEASE_ARGS)"
	@echo "package-verify Verify PACKAGE_OUTPUT with delivery/scripts/package.py"
	@echo "release-check  Run all gates, build, verify, and smoke the delivery package"
	@echo "run            Build and run qaqd, qaq-worker, qaq-index"
	@echo "clean          Remove local build/runtime artifacts, keep .tools binaries"
