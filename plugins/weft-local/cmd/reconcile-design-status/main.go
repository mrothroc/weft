package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"wefthq.dev/weft/plugins/weft-local/embeddedstorage"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

const usage = "usage: go run ./plugins/weft-local/cmd/reconcile-design-status -db /path/to/weft.db [-dry-run=false]"

func main() {
	flag.Usage = func() {
		_, _ = fmt.Fprintln(flag.CommandLine.Output(), usage)
		flag.PrintDefaults()
	}

	dbPath := flag.String("db", "", "path to the weft SQLite database")
	dryRun := flag.Bool("dry-run", true, "retained compatibility flag; both modes report approval authority without writes")
	flag.Parse()

	if *dbPath == "" {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	if err := run(*dbPath, *dryRun, os.Stdout, os.Stderr); err != nil {
		os.Exit(1)
	}
}

func run(dbPath string, dryRun bool, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	warnIfUncheckpointedWAL(dbPath, stderr)

	store, err := embeddedstorage.OpenSQLiteStoreReadOnly(dbPath)
	if err != nil {
		reportOpenError(stderr, err)
		return err
	}

	defer func() { _ = store.Close() }()
	// The shared opener returns the broad Store port; validate its optional
	// approval readers once at this adapter boundary.
	approvalStore, ok := store.(reconcileStore)
	if !ok {
		err := fmt.Errorf("store does not provide required design approval readers")
		outf(stderr, "reconcile design status: %v\n", err)
		return err
	}
	if err := reconcile(context.Background(), approvalStore, dryRun, stdout, stderr); err != nil {
		outf(stderr, "reconcile design status: %v\n", err)
		return err
	}
	return nil
}

// outf writes formatted command output. Writes are best-effort: a failed
// write to the operator's terminal is not actionable, so the error is
// intentionally discarded (errcheck-clean).
func outf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func reportOpenError(stderr io.Writer, err error) {
	var mismatch *embeddedstorage.SchemaVersionMismatchError
	if errors.As(err, &mismatch) {
		outf(stderr, "schema version mismatch: database is v%d, this tool expects v%d; no migration was applied. Open the project with weft to migrate the database, then re-run.\n", mismatch.Have, mismatch.Want)
		return
	}
	outf(stderr, "open sqlite store: %v\n", err)
}

func warnIfUncheckpointedWAL(dbPath string, stderr io.Writer) {
	info, err := os.Stat(dbPath + "-wal")
	if err != nil || info.Size() == 0 {
		return
	}
	outf(stderr, "warning: database has un-checkpointed WAL content at %s; the read-only snapshot may be stale. Stop weft or checkpoint the database before re-running for the freshest view.\n", dbPath+"-wal")
}

type reconcileStore interface {
	storage.DesignStore
	storage.ReviewResultStore
	storage.DesignAttestationReader
	storage.DesignApprovalGrandfatherReader
}

func reconcile(ctx context.Context, store reconcileStore, dryRun bool, stdout, stderr io.Writer) error {
	designs, err := store.ListDesigns(ctx, storage.DesignFilter{})
	if err != nil {
		return fmt.Errorf("list designs: %w", err)
	}
	matched := 0
	for _, design := range designs {
		overrides, _ := store.(storage.DesignOperatorOverrideReader)
		approval, err := designapproval.ResolveDesign(ctx, designapproval.Ports{Designs: store, Reviews: store, Attestations: store, Grandfathers: store, Overrides: overrides}, &design)
		if err != nil {
			return fmt.Errorf("resolve design %s: %w", design.ID, err)
		}
		if approval.ApprovalValid {
			matched++
		}
		outf(stdout, "design_id=%s task_id=%s approval_source=%s approval_valid=%t rule=%s\n", design.ID, design.TaskID, approval.ApprovalSource, approval.ApprovalValid, approval.Rule)
	}
	outf(stdout, "matched=%d updated=0 skipped=0 dry_run=%t\n", matched, dryRun)
	return nil
}
