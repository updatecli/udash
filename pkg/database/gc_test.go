package database

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/test"
	"github.com/updatecli/updatecli/pkg/core/reports"
	"github.com/updatecli/updatecli/pkg/core/result"
)

// gcSeed lists, per table, the rows seeded for a garbage collection according to the
// fate expected for them, and what the garbage collection must report.
type gcSeed struct {
	deleted map[string][]string
	kept    map[string][]string
	want    GCResult
}

func TestGarbageCollect(t *testing.T) {
	ctx := context.Background()

	postgresContainer, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)

	dbURL, err := postgresContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	require.NoError(t, Connect(ctx, Options{URI: dbURL}))
	require.NoError(t, RunMigrationUp(ctx))

	// Every garbage collection below keeps 30 days of reports. The seeded rows are far
	// enough from that cutoff for the time elapsed during the test not to matter.
	const maxHistoryDays = 30
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -40)
	ancient := now.AddDate(0, 0, -400)
	recent := now.AddDate(0, 0, -1)

	configTables := map[string]string{
		configSourceType:    configSourceTableName,
		configConditionType: configConditionTableName,
		configTargetType:    configTargetTableName,
	}

	insertSCM := func(t *testing.T, name string, createdAt time.Time, lastReportAt *time.Time) string {
		t.Helper()
		id, err := InsertSCM(ctx, "https://example.com/"+name+".git", "main")
		require.NoError(t, err)
		_, err = DB.Exec(ctx,
			"UPDATE scms SET created_at = $1, updated_at = $1, last_pipeline_report_at = $2 WHERE id = $3",
			createdAt, lastReportAt, id)
		require.NoError(t, err)
		return id
	}

	insertLabel := func(t *testing.T, name string, createdAt time.Time, lastReportAt *time.Time) string {
		t.Helper()
		id, err := InsertLabel(ctx, "gc", name)
		require.NoError(t, err)
		_, err = DB.Exec(ctx,
			"UPDATE labels SET created_at = $1, updated_at = $1, last_pipeline_report_at = $2 WHERE id = $3",
			createdAt, lastReportAt, id)
		require.NoError(t, err)
		return id
	}

	insertConfig := func(t *testing.T, resourceType string, createdAt time.Time) string {
		t.Helper()
		id, err := InsertConfigResource(ctx, resourceType, "shell", `{"command": "true"}`)
		require.NoError(t, err)
		_, err = DB.Exec(ctx,
			fmt.Sprintf("UPDATE %s SET created_at = $1, updated_at = $1 WHERE id = $2", configTables[resourceType]),
			createdAt, id)
		require.NoError(t, err)
		return id
	}

	// insertReport publishes a report, then backdates it and points it at the given
	// rows, which InsertReport only does for a complete Updatecli report. configs is
	// keyed by resource type.
	insertReport := func(t *testing.T, at time.Time, scms, labels []string, configs map[string][]string) string {
		t.Helper()
		id, err := InsertReport(ctx, reports.Report{
			Name:       "gc",
			Result:     result.SUCCESS,
			ID:         "gc",
			PipelineID: "gc",
		}, Publisher{})
		require.NoError(t, err)
		_, err = DB.Exec(ctx, `UPDATE pipelineReports SET
			created_at = $1,
			updated_at = $1,
			target_db_scm_ids = $2::text[]::uuid[],
			label_ids = $3::text[]::uuid[],
			config_source_ids = hstore($4::text[], $4::text[]),
			config_condition_ids = hstore($5::text[], $5::text[]),
			config_target_ids = hstore($6::text[], $6::text[])
			WHERE id = $7`,
			at, scms, labels,
			configs[configSourceType], configs[configConditionType], configs[configTargetType],
			id)
		require.NoError(t, err)
		return id
	}

	// seed starts from empty tables, and publishes oldReports reports older than the
	// cutoff next to a single recent one.
	seed := func(t *testing.T, oldReports int) gcSeed {
		t.Helper()
		_, err := DB.Exec(ctx,
			"TRUNCATE pipelineReports, scms, labels, config_sources, config_conditions, config_targets, inventory_usages, inventory_packages, inventory_package_vulnerabilities, inventory_package_scans")
		require.NoError(t, err)

		s := gcSeed{deleted: map[string][]string{}, kept: map[string][]string{}}

		scmOnlyOld := insertSCM(t, "only-old", ancient, &old)
		// Published for before migration 000009, so it never got a last report date.
		scmLegacyUnused := insertSCM(t, "legacy-unused", ancient, nil)
		scmStillUsed := insertSCM(t, "still-used", ancient, nil)
		scmFresh := insertSCM(t, "fresh", recent, nil)
		s.deleted["scms"] = []string{scmOnlyOld, scmLegacyUnused}
		s.kept["scms"] = []string{scmStillUsed, scmFresh}
		s.want.SCMs = 2

		labelOnlyOld := insertLabel(t, "only-old", ancient, &old)
		labelStillUsed := insertLabel(t, "still-used", ancient, &recent)
		labelFresh := insertLabel(t, "fresh", recent, nil)
		s.deleted["labels"] = []string{labelOnlyOld}
		s.kept["labels"] = []string{labelStillUsed, labelFresh}
		s.want.Labels = 1

		// The configs the old reports and the recent one point at, per resource type.
		oldConfigs := map[string][]string{}
		recentConfigs := map[string][]string{}
		for resourceType, table := range configTables {
			onlyOld := insertConfig(t, resourceType, ancient)
			stillUsed := insertConfig(t, resourceType, ancient)
			fresh := insertConfig(t, resourceType, recent)
			s.deleted[table] = []string{onlyOld}
			s.kept[table] = []string{stillUsed, fresh}
			oldConfigs[resourceType] = []string{onlyOld, stillUsed}
			recentConfigs[resourceType] = []string{stillUsed}
		}
		s.want.ConfigSources, s.want.ConfigConditions, s.want.ConfigTargets = 1, 1, 1

		for range oldReports {
			id := insertReport(t, old,
				[]string{scmOnlyOld, scmStillUsed}, []string{labelOnlyOld, labelStillUsed}, oldConfigs)
			s.deleted["pipelineReports"] = append(s.deleted["pipelineReports"], id)
		}
		s.want.Reports = int64(oldReports)

		s.kept["pipelineReports"] = []string{
			insertReport(t, recent, []string{scmStillUsed}, []string{labelStillUsed}, recentConfigs),
		}

		return s
	}

	countRows := func(t *testing.T, table string, ids []string) int {
		t.Helper()
		count := 0
		require.NoError(t, DB.QueryRow(ctx,
			fmt.Sprintf("SELECT count(*) FROM %s WHERE id = ANY($1::text[]::uuid[])", table), ids,
		).Scan(&count))
		return count
	}

	assertNothingDeleted := func(t *testing.T, s gcSeed) {
		t.Helper()
		for table, ids := range s.deleted {
			assert.Equal(t, len(ids), countRows(t, table, ids), "nothing must be deleted from %s", table)
		}
	}

	t.Run("a dry run counts what a run then deletes", func(t *testing.T) {
		s := seed(t, 3)

		dryRun, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 5000, DryRun: true})
		require.NoError(t, err)
		assert.Equal(t, s.want, dryRun)
		assertNothingDeleted(t, s)

		// A batch of a single row forces every table to be deleted over several batches.
		run, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 1})
		require.NoError(t, err)
		assert.Equal(t, s.want, run)

		for table, ids := range s.deleted {
			assert.Zero(t, countRows(t, table, ids), "unused rows must be deleted from %s", table)
		}
		for table, ids := range s.kept {
			assert.Equal(t, len(ids), countRows(t, table, ids), "used or recent rows must be kept in %s", table)
		}

		again, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 1})
		require.NoError(t, err)
		assert.Equal(t, GCResult{}, again, "a second run must have nothing left to delete")
	})

	t.Run("a last batch exactly full ends with an empty batch", func(t *testing.T) {
		s := seed(t, 2)

		run, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 2})
		require.NoError(t, err)
		assert.Equal(t, s.want, run)
	})

	t.Run("refuses a retention under one day", func(t *testing.T) {
		s := seed(t, 1)

		for _, params := range []GCParams{
			{MaxHistoryDays: 0, BatchSize: 5000},
			{MaxHistoryDays: -1, BatchSize: 5000},
			{MaxHistoryDays: maxHistoryDays, BatchSize: 0},
		} {
			_, err := GarbageCollect(ctx, params)
			assert.Error(t, err, "%+v must be refused", params)
		}

		assertNothingDeleted(t, s)
	})

	t.Run("only one run deletes at a time", func(t *testing.T) {
		s := seed(t, 1)

		conn, err := DB.Acquire(ctx)
		require.NoError(t, err)
		// Cleanups run last in first out: the lock is gone before the connection goes
		// back to the pool, even when an assertion fails.
		t.Cleanup(conn.Release)
		t.Cleanup(func() {
			_, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock_all()")
		})

		_, err = conn.Exec(ctx, "SELECT pg_advisory_lock($1)", gcAdvisoryLockKey)
		require.NoError(t, err)

		_, err = GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 5000})
		require.ErrorIs(t, err, ErrGCLocked)
		assertNothingDeleted(t, s)

		dryRun, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 5000, DryRun: true})
		require.NoError(t, err, "a dry run does not need the lock")
		assert.Equal(t, s.want, dryRun)

		_, err = conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", gcAdvisoryLockKey)
		require.NoError(t, err)

		run, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 5000})
		require.NoError(t, err)
		assert.Equal(t, s.want, run)
	})

	t.Run("deletes the inventory rows no report found since the retention", func(t *testing.T) {
		_, err := DB.Exec(ctx,
			"TRUNCATE pipelineReports, scms, labels, config_sources, config_conditions, config_targets, inventory_usages, inventory_packages, inventory_package_vulnerabilities, inventory_package_scans")
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := DB.Exec(ctx, "TRUNCATE inventory_usages, inventory_packages, inventory_package_vulnerabilities, inventory_package_scans")
			require.NoError(t, err)
		})

		insertPackage := func(t *testing.T, name string, lastReportAt time.Time, skipped bool) string {
			t.Helper()
			id := ""
			require.NoError(t, DB.QueryRow(ctx, `INSERT INTO inventory_packages
				(purl, version, skipped, created_at, updated_at, last_pipeline_report_at)
				VALUES ($1, '1.0.0', $2, $3, $3, $3) RETURNING id`,
				"pkg:generic/"+name, skipped, lastReportAt).Scan(&id))
			return id
		}

		insertUsage := func(t *testing.T, packageID, pipelineID string, lastReportAt time.Time) {
			t.Helper()
			_, err := DB.Exec(ctx, `INSERT INTO inventory_usages
				(package_id, role, pipeline_id, last_report_id, created_at, updated_at, last_pipeline_report_at)
				VALUES ($1, 'in_use', $2, uuid_generate_v4(), $3, $3, $3)`,
				packageID, pipelineID, lastReportAt)
			require.NoError(t, err)
		}

		onlyOld := insertPackage(t, "only-old", old, false)
		insertUsage(t, onlyOld, "a", old)

		skipped := insertPackage(t, "skipped", old, true)
		insertUsage(t, skipped, "a", old)

		stillUsed := insertPackage(t, "still-used", recent, false)
		insertUsage(t, stillUsed, "a", old)
		insertUsage(t, stillUsed, "b", recent)

		// Not something InsertReport writes, but a recent usage must keep its package.
		recentUsageOnly := insertPackage(t, "recent-usage-only", old, false)
		insertUsage(t, recentUsageOnly, "a", recent)

		// The usage of a report created before the cutoff, but updated since, is kept
		// along with its report.
		updatedID, err := InsertReport(ctx, reports.Report{Name: "gc", ID: "gc", Result: result.SUCCESS}, Publisher{})
		require.NoError(t, err)
		_, err = DB.Exec(ctx, "UPDATE pipelineReports SET created_at = $1, updated_at = $2 WHERE id = $3", old, recent, updatedID)
		require.NoError(t, err)
		updatedReport := insertPackage(t, "updated-report", old, false)
		_, err = DB.Exec(ctx, `INSERT INTO inventory_usages
			(package_id, role, pipeline_id, last_report_id, created_at, updated_at, last_pipeline_report_at)
			VALUES ($1, 'in_use', 'gc', $2, $3, $3, $3)`, updatedReport, updatedID, old)
		require.NoError(t, err)

		want := GCResult{InventoryUsages: 3, InventoryPackages: 1}

		dryRun, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 5000, DryRun: true})
		require.NoError(t, err)
		assert.Equal(t, want, dryRun)

		run, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 1})
		require.NoError(t, err)
		assert.Equal(t, want, run)

		assert.Zero(t, countRows(t, "inventory_packages", []string{onlyOld}))
		assert.Equal(t, 4, countRows(t, "inventory_packages", []string{skipped, stillUsed, recentUsageOnly, updatedReport}))

		usages := 0
		require.NoError(t, DB.QueryRow(ctx, "SELECT count(*) FROM inventory_usages").Scan(&usages))
		assert.Equal(t, 3, usages)
	})

	t.Run("deletes the action acknowledgements expired before the retention", func(t *testing.T) {
		t.Cleanup(func() {
			_, err := DB.Exec(ctx, "DELETE FROM action_acks")
			require.NoError(t, err)
		})

		acknowledged := map[string]time.Time{
			"https://example.com/expired-long-ago": old,
			"https://example.com/expired-recently": recent,
			"https://example.com/still-running":    now.AddDate(0, 0, 7),
		}
		for url, until := range acknowledged {
			require.NoError(t, AcknowledgeAction(ctx, url, until, result.SUCCESS, ""))
		}

		run, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 5000})
		require.NoError(t, err)
		assert.Equal(t, int64(1), run.ActionAcks)

		urls := []string{}
		rows, err := DB.Query(ctx, "SELECT url FROM action_acks ORDER BY url")
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			url := ""
			require.NoError(t, rows.Scan(&url))
			urls = append(urls, url)
		}
		require.NoError(t, rows.Err())

		assert.Equal(t, []string{"https://example.com/expired-recently", "https://example.com/still-running"}, urls)
	})

	t.Run("deletes the notifications about what no rule matches anymore", func(t *testing.T) {
		old := now.AddDate(-1, 0, -1)
		require.NoError(t, AddNotificationDeliveries(ctx, "rule", []string{"mail"}, []string{"merged", "open"}, old))
		// The open pull request was told about long ago, and still matches.
		require.NoError(t, RecordNotificationSent(ctx, "rule", "mail", []string{"open"}, old))
		require.NoError(t, AddNotificationDeliveries(ctx, "rule", []string{"mail"}, []string{"open"}, now))

		run, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 5000})
		require.NoError(t, err)
		assert.Equal(t, int64(1), run.NotificationDeliveries)

		deliveries, err := ListNotificationDeliveries(ctx, "rule", []string{"merged", "open"})
		require.NoError(t, err)
		require.Len(t, deliveries, 1)
		assert.Equal(t, "open", deliveries[0].Key)
		assert.True(t, deliveries[0].Sent)
	})

	t.Run("keeps the notifications for a year, however short the retention", func(t *testing.T) {
		require.NoError(t, AddNotificationDeliveries(ctx, "seldom", []string{"mail"}, []string{"monthly"}, now.AddDate(0, -11, 0)))
		require.NoError(t, AddNotificationDeliveries(ctx, "seldom", []string{"mail"}, []string{"other"}, now))

		run, err := GarbageCollect(ctx, GCParams{MaxHistoryDays: 1, BatchSize: 5000})
		require.NoError(t, err)
		assert.Zero(t, run.NotificationDeliveries)
	})

	t.Run("keeps the notifications about what can match again", func(t *testing.T) {
		old := now.AddDate(-1, 0, -1)
		const reported, acknowledged, gone = "https://example.com/reported", "https://example.com/acknowledged", "https://example.com/gone"
		long := "https://example.com/" + strings.Repeat("long", 500)
		keys := []string{reported, acknowledged, gone, NotificationURLKey(long)}
		require.NoError(t, AddNotificationDeliveries(ctx, "again", []string{"mail"}, keys, old))
		// The latest one is kept, although nothing else is about it.
		require.NoError(t, AddNotificationDeliveries(ctx, "again", []string{"mail"}, []string{"2026-01-01T09:00"}, old.Add(time.Hour)))
		keys = append(keys, "2026-01-01T09:00")
		_, err := InsertReport(ctx, reports.Report{
			ID: "again", Name: "again", PipelineID: "again", Result: result.SUCCESS,
			Actions: map[string]*reports.Action{"default": {Title: "Bump", Link: reported}, "long": {Title: "Bump", Link: long}},
		}, Publisher{})
		require.NoError(t, err)
		require.NoError(t, AcknowledgeAction(ctx, acknowledged, now.AddDate(0, 0, 10), result.SUCCESS, ""))

		params := GCParams{MaxHistoryDays: maxHistoryDays, BatchSize: 5000, DryRun: true}
		dry, err := GarbageCollect(ctx, params)
		require.NoError(t, err)
		assert.Equal(t, int64(1), dry.NotificationDeliveries)
		params.DryRun = false
		run, err := GarbageCollect(ctx, params)
		require.NoError(t, err)
		assert.Equal(t, int64(1), run.NotificationDeliveries)

		deliveries, err := ListNotificationDeliveries(ctx, "again", keys)
		require.NoError(t, err)
		kept := []string{}
		for _, d := range deliveries {
			kept = append(kept, d.Key)
		}
		assert.ElementsMatch(t, []string{reported, acknowledged, NotificationURLKey(long), "2026-01-01T09:00"}, kept)
	})
}
