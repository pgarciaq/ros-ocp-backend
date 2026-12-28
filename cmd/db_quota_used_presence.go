package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/spf13/cobra"

	"github.com/redhatinsights/ros-ocp-backend/internal/config"
	"github.com/redhatinsights/ros-ocp-backend/internal/db"
	"github.com/redhatinsights/ros-ocp-backend/internal/engine"
	"github.com/redhatinsights/ros-ocp-backend/internal/logging"
)

const quotaActivationConfirmation = "activate-quota-used-presence"

type quotaActivationResult struct {
	Active        bool       `json:"active"`
	Activated     bool       `json:"activated"`
	AlreadyActive bool       `json:"already_active"`
	ActivatedAt   *time.Time `json:"activated_at,omitempty"`
	ActivatedBy   *string    `json:"activated_by,omitempty"`
}

func newQuotaUsedWriterActivateCmd() *cobra.Command {
	var confirm, format string
	cmd := &cobra.Command{
		Use:          "activate-quota-used-writer",
		Short:        "Activate the quota writer fence after the approved writer drain",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if format != "json" {
				return fmt.Errorf("--format must be json")
			}
			if confirm != quotaActivationConfirmation {
				return fmt.Errorf("activation requires --confirm=%s", quotaActivationConfirmation)
			}
			dsn := os.Getenv("ROS_QUOTA_ACTIVATION_DSN")
			if strings.TrimSpace(dsn) == "" {
				return errors.New("activation requires ROS_QUOTA_ACTIVATION_DSN")
			}
			logging.SetOutput(cmd.ErrOrStderr())
			ctx, cancel := context.WithTimeout(cmd.Context(), 40*time.Second)
			defer cancel()
			cfg := config.GetConfig()
			result, err := activateQuotaUsedWriter(ctx, dsn, cfg.DBHost, cfg.DBPort, cfg.DBName, cfg.DBUser)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
		},
	}
	cmd.Flags().StringVar(&confirm, "confirm", "", "required exact activation confirmation")
	cmd.Flags().StringVar(&format, "format", "json", "output format (json)")
	return cmd
}

// Activation is isolated from the runtime pool. Only report state after
// commit, and never return connection errors that may contain DSN values.
func activateQuotaUsedWriter(ctx context.Context, dsn, host, port, database, principal string) (quotaActivationResult, error) {
	connConfig, err := pgx.ParseConfig(dsn)
	if err != nil {
		return quotaActivationResult{}, errors.New("invalid ROS_QUOTA_ACTIVATION_DSN")
	}
	if connConfig.Database != database || connConfig.User != principal {
		return quotaActivationResult{}, errors.New("activation connection does not match the configured database and principal")
	}
	expectedPort, err := strconv.ParseUint(port, 10, 16)
	if err != nil || !strings.EqualFold(connConfig.Host, host) || uint64(connConfig.Port) != expectedPort {
		return quotaActivationResult{}, errors.New("activation connection does not match the configured database endpoint")
	}
	// pgx may fall back for TLS negotiation at the same endpoint. Do not
	// allow a DSN with alternate hosts to activate another installation.
	for _, fallback := range connConfig.Fallbacks {
		if fallback.Host != connConfig.Host || fallback.Port != connConfig.Port {
			return quotaActivationResult{}, errors.New("activation connection has an alternate database endpoint")
		}
	}
	// Use the same role/database defaults and inherited PGOPTIONS as the
	// runtime connection. DSN-only session options must not hide a schema
	// mismatch. Transport settings and credentials come from the DSN.
	connConfig.RuntimeParams = map[string]string{"application_name": "rosocp-quota-activation"}
	if options := os.Getenv("PGOPTIONS"); options != "" {
		connConfig.RuntimeParams["options"] = options
	}
	conn, err := pgx.ConnectConfig(ctx, connConfig)
	if err != nil {
		return quotaActivationResult{}, errors.New("could not connect using ROS_QUOTA_ACTIVATION_DSN")
	}
	defer func() { _ = conn.Close(context.Background()) }()
	// The second activator must see the winning commit after taking the
	// migration's table/singleton locks, regardless of database defaults.
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite})
	if err != nil {
		return quotaActivationResult{}, quotaActivationError("begin activation", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var schema string
	if err := tx.QueryRow(ctx, `
		SELECT application_schema::text
		FROM ros_quota_control.quota_used_installation
		WHERE id AND pg_catalog.current_database() = $1 AND session_user = $2`,
		database, principal).Scan(&schema); err != nil {
		return quotaActivationResult{}, quotaActivationError("verify quota installation and database identity", err)
	}
	if err := verifyQuotaActivationSchema(ctx, tx, schema); err != nil {
		return quotaActivationResult{}, err
	}
	var result quotaActivationResult
	function := pgx.Identifier{schema, "activate_quota_used_writer_fence"}.Sanitize()
	if err := tx.QueryRow(ctx, "SELECT "+function+"()").Scan(&result.Activated); err != nil {
		return quotaActivationResult{}, quotaActivationError("activate quota writer fence", err)
	}
	if err := tx.QueryRow(ctx, `
		SELECT active, activated_at, activated_by
		FROM ros_quota_control.quota_used_writer_fence WHERE id`,
	).Scan(&result.Active, &result.ActivatedAt, &result.ActivatedBy); err != nil {
		return quotaActivationResult{}, quotaActivationError("read activation result", err)
	}
	if !result.Active || result.ActivatedAt == nil || result.ActivatedBy == nil {
		return quotaActivationResult{}, errors.New("activation did not produce a complete active fence state")
	}
	if err := tx.Commit(ctx); err != nil {
		return quotaActivationResult{}, quotaActivationError("commit activation; verify committed fence state before proceeding", err)
	}
	result.AlreadyActive = !result.Activated
	return result, nil
}

func quotaActivationError(stage string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Errorf("%s: PostgreSQL SQLSTATE %s", stage, pgErr.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", stage, err)
	}
	return errors.New(stage + " failed")
}

func verifyQuotaActivationSchema(ctx context.Context, tx pgx.Tx, schema string) error {
	var version int
	var dirty bool
	ledger := pgx.Identifier{schema, "schema_migrations"}.Sanitize()
	if err := tx.QueryRow(ctx, "SELECT version, dirty FROM "+ledger).Scan(&version, &dirty); err != nil {
		return quotaActivationError("read migration ledger", err)
	}
	if version != 243 || dirty {
		return errors.New("activation requires clean migration 243")
	}

	// Keep the exact pairs in sync with validate-schema-243.sql. A missing
	// constraint fails the same gate as an unvalidated one.
	var ready, runtimeMatches bool
	if err := tx.QueryRow(ctx, `
		WITH expected(table_name, constraint_name) AS (
			VALUES
				('daily_namespace_quota_digests', 'chk_used_semantics'),
				('daily_namespace_quota_digests', 'chk_used_input_mask_range'),
				('daily_namespace_quota_digests', 'chk_used_semantics_mask'),
				('daily_cluster_quota_digests', 'chk_used_semantics'),
				('daily_cluster_quota_digests', 'chk_used_input_mask_range'),
				('daily_cluster_quota_digests', 'chk_used_semantics_mask'),
				('quota_recommendation_sets', 'chk_used_semantics'),
				('quota_recommendation_sets', 'chk_used_input_mask_range'),
				('quota_recommendation_sets', 'chk_used_semantics_mask'),
				('quota_recommendation_sets', 'chk_capacity_complete_requires_presence'),
				('cluster_quota_recommendation_sets', 'chk_used_semantics'),
				('cluster_quota_recommendation_sets', 'chk_used_input_mask_range'),
				('cluster_quota_recommendation_sets', 'chk_used_semantics_mask'),
				('cluster_quota_recommendation_sets', 'chk_capacity_complete_requires_presence'),
				('quota_recommendation_history', 'chk_used_semantics'),
				('cluster_quota_recommendation_history', 'chk_used_semantics'),
				('namespace_metric_samples_staging', 'chk_used_input_mask_range')
		), resolved AS (
			SELECT r.oid, c.convalidated
			FROM expected e
			LEFT JOIN pg_catalog.pg_namespace n ON n.nspname = $1
			LEFT JOIN pg_catalog.pg_class r ON r.relnamespace = n.oid
				AND r.relname = e.table_name AND r.relkind IN ('r', 'p') AND r.relpersistence <> 't'
			LEFT JOIN pg_catalog.pg_constraint c ON c.conrelid = r.oid
				AND c.conname = e.constraint_name AND c.contype = 'c'
		)
		SELECT bool_and(convalidated IS TRUE),
		       bool_and(oid IS NOT NULL AND pg_catalog.pg_table_is_visible(oid))
		FROM resolved`, schema).Scan(&ready, &runtimeMatches); err != nil {
		return quotaActivationError("verify migration 243 constraints", err)
	}
	if !ready {
		return errors.New("activation requires all migration 243 constraints to be validated")
	}
	if !runtimeMatches {
		return errors.New("runtime application schema does not match the recorded quota installation")
	}
	return nil
}

type quotaReconcileOutput struct {
	AsOf      time.Time                      `json:"as_of"`
	Selection engine.ReconcileSelection      `json:"selection"`
	Targets   []engine.ReconcileTargetReport `json:"targets"`
}

func newQuotaUsedReconcileCmd() *cobra.Command {
	var dryRun bool
	opts := engine.ReconcileOptions{
		TargetTimeout: 2 * time.Minute,
	}
	var format, asOf, reviewed string
	cmd := &cobra.Command{
		Use:          "reconcile-quota-used-presence",
		Short:        "Preview or apply reviewed current quota recommendation repairs",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if dryRun == opts.Apply {
				return errors.New("exactly one of --dry-run or --apply must be true")
			}
			if format != "json" {
				return errors.New("--format must be json")
			}
			opts.OrgID = strings.TrimSpace(opts.OrgID)
			if cmd.Flags().Changed("org-id") && opts.OrgID == "" {
				return errors.New("--org-id must not be empty when supplied")
			}
			if cmd.Flags().Changed("cluster-uuid") {
				cluster, err := uuid.Parse(strings.TrimSpace(opts.ClusterUUID))
				if err != nil {
					return errors.New("--cluster-uuid must be a UUID")
				}
				opts.ClusterUUID = cluster.String()
			}
			if cmd.Flags().Changed("as-of") {
				when, err := time.Parse(time.RFC3339Nano, asOf)
				if err != nil || when.IsZero() {
					return errors.New("--as-of must be a nonzero RFC3339 timestamp")
				}
				opts.AsOf = when.UTC()
			}
			if opts.Apply {
				if opts.AsOf.IsZero() || reviewed == "" {
					return errors.New("--apply requires --as-of and --reviewed-plan")
				}
				plan, err := readQuotaReviewedPlan(reviewed, opts)
				if err != nil {
					return err
				}
				opts.Reviewed = plan
			} else if cmd.Flags().Changed("reviewed-plan") {
				return errors.New("--reviewed-plan is only valid with --apply")
			}

			logging.SetOutput(cmd.ErrOrStderr())
			progress := json.NewEncoder(cmd.ErrOrStderr())
			opts.OnTarget = func(target engine.ReconcileTargetReport) {
				event := struct {
					Event string `json:"event"`
					engine.ReconcileTargetReport
				}{Event: "quota_reconciliation_target", ReconcileTargetReport: target}
				// The final report is written separately. A progress sink
				// failure cannot change a target's transaction outcome.
				_ = progress.Encode(event)
			}
			report, err := engine.ReconcileQuotaUsedPresence(cmd.Context(), db.GetPool(), opts)
			if report.Targets == nil {
				report.Targets = []engine.ReconcileTargetReport{}
			}
			output := quotaReconcileOutput{AsOf: report.AsOf, Selection: report.Selection, Targets: report.Targets}
			return errors.Join(err, json.NewEncoder(cmd.OutOrStdout()).Encode(output))
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview changes without writing")
	cmd.Flags().BoolVar(&opts.Apply, "apply", false, "apply the reviewed plan")
	cmd.Flags().StringVar(&opts.OrgID, "org-id", "", "select one organization")
	cmd.Flags().StringVar(&opts.ClusterUUID, "cluster-uuid", "", "select one cluster")
	cmd.Flags().StringVar(&format, "format", "json", "output format (json)")
	cmd.Flags().StringVar(&asOf, "as-of", "", "RFC3339 snapshot time (required on apply)")
	cmd.Flags().StringVar(&reviewed, "reviewed-plan", "", "JSON dry-run output to apply")
	return cmd
}

func readQuotaReviewedPlan(path string, opts engine.ReconcileOptions) (*engine.ReviewedReconcilePlan, error) {
	file, err := os.Open(path) //nolint:gosec // operator-selected reviewed plan
	if err != nil {
		return nil, fmt.Errorf("open reviewed plan: %w", err)
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	// Counts of zero are valid and must be explicit in the reviewed input.
	var reviewed struct {
		quotaReconcileOutput
		Targets []struct {
			engine.ReconcileTargetReport
			NamespaceRows *int `json:"namespace_rows"`
			ClusterRows   *int `json:"cluster_rows"`
		} `json:"targets"`
	}
	if err := decoder.Decode(&reviewed); err != nil {
		return nil, fmt.Errorf("decode reviewed plan: %w", err)
	}
	var extra json.RawMessage
	if decoder.Decode(&extra) != io.EOF {
		return nil, errors.New("reviewed plan must contain exactly one JSON document")
	}
	if reviewed.Selection != (engine.ReconcileSelection{OrgID: opts.OrgID, ClusterUUID: opts.ClusterUUID}) {
		return nil, errors.New("reviewed plan selector does not match apply")
	}
	if !reviewed.AsOf.Equal(opts.AsOf) || reviewed.Targets == nil {
		return nil, errors.New("reviewed plan must have matching as_of and a target manifest")
	}
	plan := &engine.ReviewedReconcilePlan{AsOf: reviewed.AsOf}
	for _, target := range reviewed.Targets {
		if target.Status != engine.ReconcileTargetStatusPreviewed || !target.AsOf.Equal(reviewed.AsOf) {
			return nil, errors.New("reviewed plan must contain only previewed targets with matching as_of")
		}
		if target.NamespaceRows == nil || target.ClusterRows == nil {
			return nil, errors.New("reviewed plan must contain explicit row counts for each target")
		}
		plan.Targets = append(plan.Targets, engine.ReviewedReconcileTarget{
			OrgID: target.OrgID, ClusterUUID: target.ClusterUUID,
			NamespaceRows: *target.NamespaceRows, ClusterRows: *target.ClusterRows, ResultSHA256: target.ResultSHA256,
		})
	}
	return plan, nil
}
