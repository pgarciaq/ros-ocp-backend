package plugin

import (
	"context"
	"errors"
	"io"

	"github.com/jackc/pgx/v5/pgxpool"
)

// HookError pairs a hook name with the error it returned.
type HookError struct {
	HookName string
	Err      error
}

// FindCSVIngestor returns the first enabled CSVIngestor that claims csvType, or nil.
func FindCSVIngestor(csvType string) CSVIngestor {
	for _, ing := range ByTrait[CSVIngestor]() {
		for _, ct := range ing.SupportedCSVTypes() {
			if ct == csvType {
				return ing
			}
		}
	}
	return nil
}

// DispatchCSV finds the first enabled CSVIngestor that claims csvType, runs
// IngestCSV, then fires matching IngestHooks. Returns handled=false when no
// ingestor claims the type (caller should use a fallback path).
//
// Hooks are per-FILE, not per-row: they fire whenever the CSV was processed
// successfully, regardless of how many rows the ingestor returned (#1083).
// The streaming container ingestor returns no rows, so its hooks receive the
// per-file coverage instead; a row gate here made every production hook dead.
//
// Hook errors are collected in hookErrs (non-fatal by convention). The ingest
// error (if any) is returned as err.
//
// The classified csvType is passed to IngestCSVTyped. Ingestors that only
// implement the legacy parsing path inherit [BasePlugin]'s default, which
// returns [ErrUseLegacyCSVIngest]; the dispatcher then calls IngestCSV and
// preserves its [IngestResult] for hooks. The fallback is explicit control
// flow, not a second parse: exactly one of the two methods performs the work.
func DispatchCSV(ctx context.Context, pool *pgxpool.Pool, r io.Reader, orgID, clusterUUID, csvType string) (handled bool, result IngestResult, hookErrs []HookError, err error) {
	return dispatchCSVWith(
		ctx, pool, r, orgID, clusterUUID, csvType,
		FindCSVIngestor, ByTrait[IngestHook](),
	)
}

// dispatchCSVWith is DispatchCSV with the registry lookups injected. It exists
// so the per-file hook contract can be tested without polluting the global
// registry (#1083); production always passes [FindCSVIngestor] and the enabled
// [IngestHook] set.
func dispatchCSVWith(
	ctx context.Context,
	pool *pgxpool.Pool,
	r io.Reader,
	orgID, clusterUUID, csvType string,
	findIngestor func(string) CSVIngestor,
	hooks []IngestHook,
) (handled bool, result IngestResult, hookErrs []HookError, err error) {
	matched := findIngestor(csvType)
	if matched == nil {
		return false, IngestResult{}, nil, nil
	}

	// The type-aware call is the primary contract. BasePlugin's default returns
	// ErrUseLegacyCSVIngest; only then does the legacy path run, so a CSV is
	// never parsed twice.
	err = matched.IngestCSVTyped(ctx, pool, csvType, r, orgID, "", clusterUUID)
	if errors.Is(err, ErrUseLegacyCSVIngest) {
		// Backward-compatible default for legacy ingestors: the classified
		// type is irrelevant to them, and their IngestResult must still reach
		// the hook fan-out.
		result, err = matched.IngestCSV(ctx, pool, r, orgID, clusterUUID)
	}
	if err != nil {
		return true, result, nil, err
	}

	hookErrs = runIngestHooksWith(ctx, pool, csvType, result, orgID, clusterUUID, hooks)
	return true, result, hookErrs, nil
}

// RunIngestHooks fires all enabled IngestHooks that match csvType, in plugin phase order.
// Returns a slice of HookErrors for hooks that failed (non-fatal).
func RunIngestHooks(ctx context.Context, pool *pgxpool.Pool, csvType string, result IngestResult, orgID, clusterUUID string) []HookError {
	return runIngestHooksWith(ctx, pool, csvType, result, orgID, clusterUUID, ByTrait[IngestHook]())
}

// runIngestHooksWith is the registry-free core of [RunIngestHooks].
func runIngestHooksWith(ctx context.Context, pool *pgxpool.Pool, csvType string, result IngestResult, orgID, clusterUUID string, hooks []IngestHook) []HookError {
	var errs []HookError
	for _, hook := range hooks {
		for _, ht := range hook.HookAfterCSVTypes() {
			if ht == csvType {
				if hookErr := hook.AfterIngest(ctx, pool, result, orgID, clusterUUID); hookErr != nil {
					errs = append(errs, HookError{HookName: hook.Name(), Err: hookErr})
				}
				break
			}
		}
	}
	return errs
}
