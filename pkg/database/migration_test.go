package database

import (
	"context"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/test"
)

// firstReversibleVersion is where this test starts rolling back from.
//
// Everything from here up must be reversible. Going further down does not work
// today: migration 000003 recreates its index with jsonb_path_ops while the
// column it migrates back to is json, so postgres rejects it. That predates the
// migrations this test covers and is left alone.
const firstReversibleVersion = 11

// TestMigrationsAreReversible walks the recent migrations down and back up.
//
// A migration which cannot be undone is only discovered when a rollback is
// needed, which is the worst moment to find out.
func TestMigrationsAreReversible(t *testing.T) {
	ctx := context.Background()

	postgresContainer, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)

	dbURL, err := postgresContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	require.NoError(t, Connect(ctx, Options{URI: dbURL}))

	source, err := iofs.New(fs, "migrations")
	require.NoError(t, err)

	m, err := migrate.NewWithSourceInstance("iofs", source, URI)
	require.NoError(t, err)

	require.NoError(t, m.Up())
	require.NoError(t, m.Migrate(firstReversibleVersion))
	require.NoError(t, m.Up())

	// The tables the latest migrations add must be back.
	for _, table := range []string{"api_tokens", "pipelinereports", "inventory_packages", "inventory_usages",
		"vulnerabilities", "inventory_package_vulnerabilities", "inventory_package_scans",
		"notification_rules", "notification_deliveries", "notification_api_rules"} {
		var exists bool
		require.NoError(t, DB.QueryRow(ctx,
			"SELECT EXISTS (SELECT FROM information_schema.tables WHERE table_name = $1)", table,
		).Scan(&exists))
		require.True(t, exists, "table %q must exist after migrating back up", table)
	}

	var count int
	require.NoError(t, DB.QueryRow(ctx,
		`SELECT count(*) FROM information_schema.columns
		 WHERE table_name = 'pipelinereports'
		   AND column_name IN ('created_by_subject', 'created_by_token_id')`,
	).Scan(&count))
	require.Equal(t, 2, count, "the attribution columns must exist after migrating back up")

	// The indexes the report queries rely on must be back, and the unused ones gone again.
	indexExists := func(name string) bool {
		exists := false
		require.NoError(t, DB.QueryRow(ctx,
			"SELECT EXISTS (SELECT FROM pg_indexes WHERE indexname = $1)", name,
		).Scan(&exists))
		return exists
	}

	for _, index := range []string{
		"idx_pipelinereports_id",
		"idx_pipelinereports_pipeline_id_updated_at",
		"idx_pipelinereports_open_action",
		"idx_config_sources_config",
		"idx_config_conditions_config",
		"idx_config_targets_config",
	} {
		require.True(t, indexExists(index), "index %q must exist after migrating back up", index)
	}

	// The indexes the garbage collector relies on. Migration 000015 leaves them alone, so
	// they must survive the roll back and forth just like the ones above.
	for _, index := range []string{
		"idx_pipelinereports_label_ids",
		"idx_config_sources_updated_at",
		"idx_config_conditions_updated_at",
		"idx_config_targets_updated_at",
	} {
		require.True(t, indexExists(index), "index %q must exist after migrating back up", index)
	}

	for _, index := range []string{
		"idx_pipelinereports_updated_at_result_open_action",
		"idx_pipelinereports_data_jsonb",
		"idx_pipelinereports_data_name",
		"idx_pipelinereports_data_result",
		"idx_pipelinereports_distinct",
	} {
		require.False(t, indexExists(index), "index %q must be dropped after migrating back up", index)
	}
}

// TestRunMigrationUpStopsWhenCancelled checks that a migration blocked on a lock does not
// keep the startup waiting once the context is done.
func TestRunMigrationUpStopsWhenCancelled(t *testing.T) {
	ctx := context.Background()

	postgresContainer, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)

	dbURL, err := postgresContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	require.NoError(t, Connect(ctx, Options{URI: dbURL}))
	require.NoError(t, RunMigrationUp(ctx))

	// Holding this lock blocks the migration as soon as it reads the current version.
	tx, err := DB.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, "LOCK TABLE schema_migrations IN ACCESS EXCLUSIVE MODE")
	require.NoError(t, err)

	cancelCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()

	start := time.Now()
	err = RunMigrationUp(cancelCtx)

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 5*time.Second)
}
