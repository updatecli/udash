package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sirupsen/logrus"
)

// gcAdvisoryLockKey identifies the postgres advisory lock held while a garbage
// collection deletes, so that several udash replicas sharing a database do not
// run one at the same time. It spells "udashgc".
const gcAdvisoryLockKey int64 = 0x75646173686763

var (
	// ErrGCLocked is returned when another garbage collection is already running.
	ErrGCLocked = errors.New("another garbage collection is already running")
)

// GCParams defines what a garbage collection deletes.
type GCParams struct {
	// MaxHistoryDays is how many days of reports are kept. It must be at least 1,
	// anything lower would delete every report.
	MaxHistoryDays int
	// BatchSize is the maximum number of rows deleted by a single statement.
	BatchSize int
	// DryRun counts what would be deleted, without deleting anything.
	DryRun bool
}

// GCResult counts, per table, the rows a garbage collection deleted or would delete.
type GCResult struct {
	Reports          int64
	SCMs             int64
	Labels           int64
	ConfigSources    int64
	ConfigConditions int64
	ConfigTargets    int64
	ActionAcks       int64
	// InventoryUsages and InventoryPackages count the package inventory rows.
	InventoryUsages   int64
	InventoryPackages int64
	// Vulnerabilities counts the advisories no package version is linked to anymore.
	Vulnerabilities int64
	// NotificationDeliveries counts the notifications about what no rule matches anymore.
	NotificationDeliveries int64
}

func (r GCResult) String() string {
	return fmt.Sprintf(
		"%d reports, %d scms, %d labels, %d config sources, %d config conditions, %d config targets, %d action acknowledgements, %d inventory usages, %d inventory packages, %d vulnerabilities, %d notification deliveries",
		r.Reports, r.SCMs, r.Labels, r.ConfigSources, r.ConfigConditions, r.ConfigTargets, r.ActionAcks, r.InventoryUsages, r.InventoryPackages, r.Vulnerabilities, r.NotificationDeliveries,
	)
}

// gcTable describes the rows of a table which a garbage collection deletes.
type gcTable struct {
	name string
	// stale matches the rows to delete, on the table aliased as "t", $1 being the cutoff.
	stale string
	// result returns the field of a GCResult counting the rows of this table.
	result func(*GCResult) *int64
}

// unreferenced matches the rows last used before the cutoff which no report
// published since then references.
//
// Nothing in the schema enforces the references from a report to the scms, labels
// and resource configs it uses: they are held in arrays and hstore columns, so
// deleting a report leaves them behind.
//
// Only the reports published since the cutoff are looked at, which is the state once
// the older ones are deleted, so a dry run counts exactly what a run deletes. The age
// condition doubles as a grace period: InsertReport creates those rows before the
// report referencing them, and a row created in between is recent by definition.
//
// It does not cover a row last used before the cutoff which InsertReport looks up
// again at the very moment it is deleted: that report then keeps a dangling id. The
// window is a few milliseconds wide, and a dangling id only hides the resource.
func unreferenced(lastUsed, reference string) string {
	return fmt.Sprintf(`%s < $1 AND NOT EXISTS (
	SELECT 1 FROM pipelineReports r WHERE r.updated_at >= $1 AND %s
)`, lastUsed, reference)
}

// gcLastReportAt dates when an scm or a label was last used.
//
// last_pipeline_report_at is null for the rows no report was published for since
// migrations 000008 and 000009 started tracking it, hence the fallback.
const gcLastReportAt = "COALESCE(t.last_pipeline_report_at, t.updated_at, t.created_at)"

// gcTables lists what a garbage collection deletes, reports first so the lookups of
// the other tables scan fewer of them.
//
// These statements are not built with bob, which takes the hstore ? operator for a
// placeholder. The config hstore columns are keyed by the config id.
var gcTables = []gcTable{
	{
		// Reports are never updated, so updated_at, which is indexed, is their creation date.
		name:   "pipelineReports",
		stale:  "t.updated_at < $1",
		result: func(r *GCResult) *int64 { return &r.Reports },
	},
	{
		// A usage is kept as long as its last report: reports are collected on
		// updated_at, while a usage is dated from the creation of its report.
		name: "inventory_usages",
		stale: `t.last_pipeline_report_at < $1 AND NOT EXISTS (
	SELECT 1 FROM pipelineReports r WHERE r.id = t.last_report_id AND r.updated_at >= $1
)`,
		result: func(r *GCResult) *int64 { return &r.InventoryUsages },
	},
	{
		// A package version goes along with its last usages, read as the usage
		// collection leaves them so that a dry run counts what a run deletes. A skip
		// mark is a decision somebody took, so it is kept.
		name: "inventory_packages",
		stale: `t.last_pipeline_report_at < $1 AND NOT t.skipped AND NOT EXISTS (
	SELECT 1 FROM inventory_usages u WHERE u.package_id = t.id AND (
		u.last_pipeline_report_at >= $1
		OR EXISTS (SELECT 1 FROM pipelineReports r WHERE r.id = u.last_report_id AND r.updated_at >= $1)
	)
)`,
		result: func(r *GCResult) *int64 { return &r.InventoryPackages },
	},
	{
		// An advisory goes once no package version is linked to it anymore, the links
		// going along with their package versions. It is read as the package collection
		// leaves them, so that a dry run counts what a run deletes. The age condition
		// leaves alone an advisory a scan records right before linking it.
		name: "vulnerabilities",
		stale: `t.updated_at < $1 AND NOT EXISTS (
	SELECT 1 FROM inventory_package_vulnerabilities l
	INNER JOIN inventory_packages p ON p.id = l.package_id
	WHERE l.source = t.source AND l.vulnerability_id = t.id AND (
		p.skipped
		OR p.last_pipeline_report_at >= $1
		OR EXISTS (
			SELECT 1 FROM inventory_usages u WHERE u.package_id = p.id AND (
				u.last_pipeline_report_at >= $1
				OR EXISTS (SELECT 1 FROM pipelineReports r WHERE r.id = u.last_report_id AND r.updated_at >= $1)
			)
		)
	)
)`,
		result: func(r *GCResult) *int64 { return &r.Vulnerabilities },
	},
	{
		name:   "scms",
		stale:  unreferenced(gcLastReportAt, "r.target_db_scm_ids && ARRAY[t.id]"),
		result: func(r *GCResult) *int64 { return &r.SCMs },
	},
	{
		name:   "labels",
		stale:  unreferenced(gcLastReportAt, "r.label_ids && ARRAY[t.id]"),
		result: func(r *GCResult) *int64 { return &r.Labels },
	},
	{
		name:   configSourceTableName,
		stale:  unreferenced("t.updated_at", "r.config_source_ids ? t.id::text"),
		result: func(r *GCResult) *int64 { return &r.ConfigSources },
	},
	{
		name:   configConditionTableName,
		stale:  unreferenced("t.updated_at", "r.config_condition_ids ? t.id::text"),
		result: func(r *GCResult) *int64 { return &r.ConfigConditions },
	},
	{
		name:   configTargetTableName,
		stale:  unreferenced("t.updated_at", "r.config_target_ids ? t.id::text"),
		result: func(r *GCResult) *int64 { return &r.ConfigTargets },
	},
	{
		// An expired acknowledgement no longer hides anything, but it is kept for the
		// report retention period as a record of who handled the action.
		name:   "action_acks",
		stale:  "t.until < $1",
		result: func(r *GCResult) *int64 { return &r.ActionAcks },
	},
	{
		// A delivery is refreshed as long as its rule matches it. One which stopped
		// matching, such as when a pipeline succeeds again, can match later on, so it is
		// also kept as long as a report or an acknowledgement is about its key. Forgetting
		// it would announce the same pull request again.
		//
		// The latest delivery of a rule to a channel is always kept. The key of a digest is
		// a time, which nothing else tells is still the last one.
		//
		// The others are kept for a year at least. With a short retention, the reports of a
		// pipeline which seldom runs are gone before it reports the same pull request again.
		name: "notification_deliveries",
		stale: `t.updated_at < LEAST($1::timestamp, now() AT TIME ZONE 'UTC' - interval '1 year')
AND EXISTS (
	SELECT 1 FROM notification_deliveries n
	WHERE n.rule = t.rule AND n.channel = t.channel AND n.updated_at > t.updated_at
)
AND NOT EXISTS (
	SELECT 1 FROM action_acks k WHERE k.until >= $1 AND ` + notificationURLKeySQL("k.url") + ` = t.key
)
AND NOT EXISTS (
	SELECT 1 FROM pipelineReports r CROSS JOIN LATERAL jsonb_path_query(r.data, '$.Actions.*') AS a(action)
	WHERE r.updated_at >= $1 AND ` + notificationURLKeySQL("(a.action ->> 'actionUrl')") + ` = t.key
)`,
		result: func(r *GCResult) *int64 { return &r.NotificationDeliveries },
	},
}

// GarbageCollect deletes the reports older than the retention, the package inventory
// rows no report found since, then the scms, labels and resource configs no remaining
// report references, and the action acknowledgements that expired before the retention
// cutoff. The notification deliveries are kept for a year at least.
//
// Only one garbage collection deletes at a time across every udash instance sharing
// the database, the others return ErrGCLocked. A dry run does not take the lock.
func GarbageCollect(ctx context.Context, params GCParams) (GCResult, error) {
	result := GCResult{}

	if params.MaxHistoryDays < 1 {
		return result, fmt.Errorf("garbage collection must keep at least 1 day of reports, got %d", params.MaxHistoryDays)
	}

	if params.BatchSize < 1 {
		return result, fmt.Errorf("garbage collection batch size must be at least 1, got %d", params.BatchSize)
	}

	// The timestamp columns hold the UTC wall clock, and the driver sends the one of
	// the time location.
	cutoff := time.Now().UTC().AddDate(0, 0, -params.MaxHistoryDays)

	// The advisory lock belongs to a session, so every statement runs on the same
	// connection.
	conn, err := DB.Acquire(ctx)
	if err != nil {
		return result, fmt.Errorf("acquiring a database connection: %w", err)
	}
	defer conn.Release()

	if !params.DryRun {
		unlock, err := lockGC(ctx, conn)
		if err != nil {
			return result, err
		}
		defer unlock()
	}

	for _, table := range gcTables {
		// A report published meanwhile can deadlock with a batch. The batches deleted
		// before stay deleted, the retry carries on from there.
		total := int64(0)
		err := retryOnConflict(ctx, func() error {
			count, err := collect(ctx, conn, table, cutoff, params.BatchSize, params.DryRun)
			total += count
			return err
		})
		*table.result(&result) = total
		if err != nil {
			return result, err
		}
	}

	return result, nil
}

// lockGC takes the garbage collection lock, and returns the function releasing it.
func lockGC(ctx context.Context, conn *pgxpool.Conn) (func(), error) {
	return tryAdvisoryLock(ctx, conn.Conn(), gcAdvisoryLockKey, "garbage collection", ErrGCLocked)
}

// holdAdvisoryLock is tryAdvisoryLock on a connection taken out of the pool, for a job
// whose queries use the pool. Holding one of the pool instead would leave a small pool
// without any connection for those queries, which would then wait forever.
func holdAdvisoryLock(ctx context.Context, key int64, what string, lockedErr error) (func(), error) {
	pooled, err := DB.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquiring a database connection: %w", err)
	}
	conn := pooled.Hijack()

	unlock, err := tryAdvisoryLock(ctx, conn, key, what, lockedErr)
	if err != nil {
		_ = conn.Close(context.Background())
		return nil, err
	}

	return func() {
		unlock()
		_ = conn.Close(context.Background())
	}, nil
}

// tryAdvisoryLock takes the postgres advisory lock key on conn without waiting, and
// returns the function releasing it. It returns lockedErr when another session holds it.
// what names the lock in the errors.
func tryAdvisoryLock(ctx context.Context, conn *pgx.Conn, key int64, what string, lockedErr error) (func(), error) {
	locked := false
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&locked); err != nil {
		return nil, fmt.Errorf("acquiring the %s lock: %w", what, err)
	}

	if !locked {
		return nil, lockedErr
	}

	return func() {
		// The connection goes back to the pool, still holding the lock if it could not
		// be released. Closing it is what guarantees the lock is gone.
		if _, err := conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", key); err != nil {
			logrus.Errorf("releasing the %s lock: %s", what, err)
			if err := conn.Close(context.Background()); err != nil {
				logrus.Errorf("closing the %s connection: %s", what, err)
			}
		}
	}, nil
}

// collect deletes the stale rows of a table in batches, or only counts them on a dry run.
//
// Batches keep every statement short, rather than locking and rewriting years of rows
// at once. Most of these tables have no primary key, so a batch is addressed by ctid,
// which postgres resolves with a tid scan.
func collect(ctx context.Context, conn *pgxpool.Conn, table gcTable, cutoff time.Time, batchSize int, dryRun bool) (int64, error) {
	if dryRun {
		count := int64(0)
		query := fmt.Sprintf("SELECT count(*) FROM %s AS t WHERE %s", table.name, table.stale)
		if err := conn.QueryRow(ctx, query, cutoff).Scan(&count); err != nil {
			return 0, fmt.Errorf("counting stale %s: %w", table.name, err)
		}
		return count, nil
	}

	query := fmt.Sprintf(
		"DELETE FROM %[1]s WHERE ctid = ANY(ARRAY(SELECT t.ctid FROM %[1]s AS t WHERE %[2]s LIMIT $2))",
		table.name, table.stale,
	)

	deleted := int64(0)
	for {
		tag, err := conn.Exec(ctx, query, cutoff, batchSize)
		if err != nil {
			return deleted, fmt.Errorf("deleting stale %s: %w", table.name, err)
		}

		deleted += tag.RowsAffected()
		logrus.Debugf("garbage collection deleted a batch of %d rows from %s", tag.RowsAffected(), table.name)

		if tag.RowsAffected() < int64(batchSize) {
			return deleted, nil
		}
	}
}
