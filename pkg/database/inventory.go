package database

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	packageurl "github.com/package-url/packageurl-go"
	"github.com/sirupsen/logrus"
	"github.com/stephenafamo/bob"
	"github.com/stephenafamo/bob/dialect/psql"
	"github.com/stephenafamo/bob/dialect/psql/dialect"
	"github.com/stephenafamo/bob/dialect/psql/sm"
	"github.com/updatecli/udash/pkg/model"
	updatecliPurl "github.com/updatecli/updatecli/pkg/core/purl"
	"github.com/updatecli/updatecli/pkg/core/reports"
	"github.com/updatecli/updatecli/pkg/core/result"
)

const (
	// InventoryRoleAvailable marks the version a source found, such as the latest release.
	InventoryRoleAvailable = "available"
	// InventoryRoleInUse marks the version a target found in its scm before updating it.
	InventoryRoleInUse = "in_use"

	// maxInventoryVersionLength is the longest value recorded as a version. Targets
	// reading a file can report a whole line, or more.
	maxInventoryVersionLength = 128
	// maxInventoryPurlLength is the longest purl recorded. The purl is part of a unique
	// btree index, which rejects entries over about 2.7 kB.
	maxInventoryPurlLength = 512
	// maxInventoryAttempts is how many times a transaction is attempted when postgres
	// aborts it to break a deadlock with another report.
	maxInventoryAttempts = 3
)

// InventoryRoles lists the accepted inventory usage roles.
var InventoryRoles = []string{InventoryRoleAvailable, InventoryRoleInUse}

// vPrefixedPurlTypes lists the purl types whose versions are git tags or semver
// versions, where "v1.2.3" and "1.2.3" are the same version. Elsewhere, such as for
// docker images or helm charts, they can be two different artifacts.
var vPrefixedPurlTypes = []string{
	packageurl.TypeGolang,
	packageurl.TypeGithub,
	packageurl.TypeGitlab,
	packageurl.TypeBitbucket,
	packageurl.TypeNPM,
}

func appendUnique[T comparable](s []T, values ...T) []T {
	for _, v := range values {
		if !slices.Contains(s, v) {
			s = append(s, v)
		}
	}
	return s
}

// nullableUUID turns uuid.Nil, which stands for no scm, into NULL.
func nullableUUID(id uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: id != uuid.Nil}
}

// reportedPurl returns the purl a report holds, along with its type. It fails on a
// purl which does not parse or carries a version.
//
// Updatecli reports purls in their canonical form already. Canonicalising them again
// here would be wrong: canonicalisation checks registry hosts against the machine it
// runs on, which here is the udash server rather than the one which ran Updatecli.
func reportedPurl(s string) (string, string, error) {
	s = strings.TrimSpace(s)

	p, err := packageurl.FromString(s)
	if err != nil {
		return "", "", err
	}

	if p.Version != "" {
		return "", "", updatecliPurl.ErrVersion
	}

	return s, p.Type, nil
}

// canonicalPurl returns the canonical spelling of a purl given to a search, along with
// its type, so that it matches the one stored from a report. It fails on a purl
// carrying a version. Updatecli refuses a registry hosted on the machine it runs on,
// here the udash server, so such a purl is taken as written.
func canonicalPurl(s string) (string, string, error) {
	canonical, err := updatecliPurl.Canonical(strings.TrimSpace(s))
	if err != nil {
		if purl, purlType, reportedErr := reportedPurl(s); reportedErr == nil {
			return purl, purlType, nil
		}
		return "", "", err
	}

	return reportedPurl(canonical)
}

// normalizeVersion returns the version recorded for a value reported by a source or a
// target, and false when the value does not look like a version.
//
// A label such as "nginx:" is dropped, see trimVersionLabel. For vPrefixedPurlTypes, a
// leading "v" in front of a digit is dropped. Values that are empty, too long, hold
// whitespace or no digit at all are rejected: targets reading a file can report whole
// lines, and some plugins report placeholders such as "unknown".
func normalizeVersion(purlType, s string) (string, bool) {
	v := trimVersionLabel(strings.TrimSpace(s))

	if slices.Contains(vPrefixedPurlTypes, purlType) {
		v = trimVersionPrefix(v)
	}

	if v == "" || len(v) > maxInventoryVersionLength ||
		strings.IndexFunc(v, unicode.IsSpace) >= 0 ||
		strings.IndexFunc(v, unicode.IsDigit) < 0 {
		return "", false
	}

	return v, true
}

// trimVersionLabel drops the text naming what a version belongs to, such as the "nginx:"
// of "nginx:1.2.3": everything up to the last ":", "/", "@" or "=" before the first
// digit. A digest such as "sha256:0123" has a digit before its ":" and is kept whole.
//
// A comparison operator ending with "=", such as the ">=" of "requests>=2.31", is part
// of the value: it is kept, so that a range never passes for the exact version it
// starts at, while "package=1.2.3" still loses its label.
func trimVersionLabel(v string) string {
	firstDigit := strings.IndexFunc(v, unicode.IsDigit)
	if firstDigit < 0 {
		return v
	}
	head := v[:firstDigit]

	// operator is where a comparison operator such as ">=", "==" or "~=" starts, right
	// before the first digit. A lone "=" separates a label instead.
	operator := len(head)
	if strings.HasSuffix(head, "=") {
		operator = len(head) - 1
		for operator > 0 && strings.IndexByte("<>!~=", head[operator-1]) >= 0 {
			operator--
		}
		if len(head)-operator == 1 {
			operator = len(head)
		}
	}

	// A label holding whitespace is more likely a whole line, which is rejected as a
	// version.
	if operator < len(head) {
		if strings.IndexFunc(head[:operator], unicode.IsSpace) >= 0 {
			return v
		}
		return v[operator:]
	}
	if i := strings.LastIndexAny(head, ":/@="); i >= 0 && strings.IndexFunc(v[:i], unicode.IsSpace) < 0 {
		return v[i+1:]
	}
	return v
}

// trimVersionPrefix drops a leading "v" in front of a digit.
func trimVersionPrefix(v string) string {
	if len(v) >= 2 && (v[0] == 'v' || v[0] == 'V') && v[1] >= '0' && v[1] <= '9' {
		return v[1:]
	}
	return v
}

// sourceVersion returns the version a source found, along with the text its
// transformers wrapped around it, such as the "nginx:" of an addprefix transformer, to
// be removed from what the targets found. When the transformers rewrote the value
// instead, the transformed value is the version.
func sourceVersion(source *result.Source) (version, prefix, suffix string) {
	raw := strings.TrimSpace(source.Information)
	transformed := strings.TrimSpace(source.TransformedInformation)

	prefix, suffix = versionAffixes(transformed, raw)
	if prefix == "" && suffix == "" {
		return transformed, "", ""
	}

	return raw, prefix, suffix
}

// versionAffixes returns the text around version in value, such as "actions/setup-go@"
// in "actions/setup-go@v7.1.0". A separator must part them: otherwise the text
// continues the version, such as the "v" of an addprefix or the ".0" of an addsuffix.
// It returns empty strings when value is version, or does not hold it.
func versionAffixes(value, version string) (prefix, suffix string) {
	value, version = strings.TrimSpace(value), strings.TrimSpace(version)
	if value == "" || version == "" || value == version {
		return "", ""
	}

	i := strings.Index(value, version)
	if i < 0 {
		return "", ""
	}

	prefix, suffix = value[:i], value[i+len(version):]

	if (prefix != "" && !isVersionSeparator(prefix[len(prefix)-1])) ||
		(suffix != "" && !isVersionSeparator(suffix[0])) {
		return "", ""
	}

	return prefix, suffix
}

// isVersionSeparator tells whether a character parts a version from the text around it.
// A "." does not: it joins the components of a version.
func isVersionSeparator(c byte) bool {
	return strings.IndexByte(":-_/@+=", c) >= 0
}

// targetVersion returns the version a target found, without the prefix and suffix the
// transformers of its source add, when it carries them.
func targetVersion(information, prefix, suffix string) string {
	v := strings.TrimSpace(information)

	if (prefix != "" || suffix != "") && len(v) > len(prefix)+len(suffix) &&
		strings.HasPrefix(v, prefix) && strings.HasSuffix(v, suffix) {
		return v[len(prefix) : len(v)-len(suffix)]
	}

	return v
}

// sameVersionShape tells whether two versions both start with a digit, once a leading
// "v" is ignored, or both do not. A target value shaped unlike the version its source
// found most likely carries text added by the target rather than a version.
//
// Two commit ids of the same length are alike whatever their first character, "1a2b..."
// and "fe3d..." being the same kind of value.
func sameVersionShape(a, b string) bool {
	if len(a) == len(b) && isCommitID(a) && isCommitID(b) {
		return true
	}
	startsWithDigit := func(v string) bool {
		v = trimVersionPrefix(v)
		return v != "" && v[0] >= '0' && v[0] <= '9'
	}
	return startsWithDigit(a) == startsWithDigit(b)
}

// isCommitID tells whether v reads as a commit id: 7 to 64 hexadecimal characters, from
// an abbreviated git commit to a full sha256 one.
func isCommitID(v string) bool {
	if len(v) < 7 || len(v) > 64 {
		return false
	}
	for i := range len(v) {
		if !strings.ContainsRune("0123456789abcdefABCDEF", rune(v[i])) {
			return false
		}
	}
	return true
}

// inventoryScope is what a report tells about a package, for a role, in an scm.
type inventoryScope struct {
	purl string
	role string
	// scmID is uuid.Nil for a pipeline running without scm.
	scmID uuid.UUID
}

func compareScopes(a, b inventoryScope) int {
	return cmp.Or(
		cmp.Compare(a.purl, b.purl),
		cmp.Compare(a.role, b.role),
		bytes.Compare(a.scmID[:], b.scmID[:]),
	)
}

// inventoryEntry is a package version found by a report, with the scm it was found for.
type inventoryEntry struct {
	inventoryScope
	version string
}

// reportInventory is what a report tells about the packages it handles.
type reportInventory struct {
	entries []inventoryEntry
	// complete lists the scopes where every source and target of the package succeeded
	// and reported a version. What the pipeline found there before and the report did
	// not find again is superseded. It also lists the scope without scm of a package and
	// role when the report found every version of them and none of those is without scm.
	complete []inventoryScope
	// purls lists every purl the report's sources follow, whether they succeeded or not.
	purls []string
	// allPurls tells whether purls holds every package the pipeline follows. Updatecli
	// infers a purl the manifest does not set while the source runs, so a source which
	// did not succeed and reports none may still follow a package.
	allPurls bool
	// scmIDs lists the scms of every target of the report.
	scmIDs []uuid.UUID
}

// collectInventory lists the package versions a report found. Every source carrying a
// purl gives:
//   - an "available" entry with its version, see sourceVersion, for the scm of every
//     target it feeds. A source feeding no target, such as one a shell target only
//     depends on, is about the repositories the pipeline changes: its entry goes to
//     the scm of every target of the report, or without scm when none has one
//   - an "in_use" entry with the value found by each target it feeds, see
//     targetVersion, for the scm of that target
//
// Failed sources and targets, and values which do not look like a version, are left
// out and leave their scope incomplete.
//
// A source reading the repository itself, such as a file source with an scm, is still
// recorded as "available": nothing in the report tells it apart.
//
// targetSCMs maps a target ID to the ids of its scms.
func collectInventory(report reports.Report, targetSCMs map[string][]uuid.UUID) reportInventory {
	targetsBySource := map[string][]string{}
	for targetID, target := range report.Targets {
		if target != nil && target.SourceID != "" {
			targetsBySource[target.SourceID] = append(targetsBySource[target.SourceID], targetID)
		}
	}

	// reportSCMs are the scms of every target of the report, sorted so that entries come
	// in the same order whatever the map order.
	reportSCMs := []uuid.UUID{}
	for _, ids := range targetSCMs {
		reportSCMs = appendUnique(reportSCMs, ids...)
	}
	slices.SortFunc(reportSCMs, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })

	inventory := reportInventory{allPurls: true}
	seen := map[inventoryEntry]bool{}
	// complete tells, per scope, whether the report found every version in it.
	complete := map[inventoryScope]bool{}

	// record adds the version found for a package and a role in the given scms, or marks
	// these scopes incomplete when no version was found.
	record := func(purl, role string, scmIDs []uuid.UUID, version string, ok bool) {
		if len(scmIDs) == 0 {
			scmIDs = []uuid.UUID{uuid.Nil}
		}
		for _, id := range scmIDs {
			s := inventoryScope{purl: purl, role: role, scmID: id}
			previous, found := complete[s]
			complete[s] = ok && (!found || previous)
			e := inventoryEntry{inventoryScope: s, version: version}
			if ok && !seen[e] {
				seen[e] = true
				inventory.entries = append(inventory.entries, e)
			}
		}
	}

	for sourceID, source := range report.Sources {
		if source == nil || source.Purl == "" {
			if source == nil || source.Result != result.SUCCESS {
				inventory.allPurls = false
			}
			continue
		}

		purl, purlType, err := reportedPurl(source.Purl)
		if err != nil {
			logrus.Warningf("source %q of pipeline %q: ignoring invalid purl %q: %s", sourceID, report.ID, source.Purl, err)
			continue
		}

		if len(purl) > maxInventoryPurlLength {
			logrus.Warningf("source %q of pipeline %q: ignoring purl longer than %d characters", sourceID, report.ID, maxInventoryPurlLength)
			continue
		}

		inventory.purls = appendUnique(inventory.purls, purl)

		targetIDs := targetsBySource[sourceID]
		slices.Sort(targetIDs)

		// What is available is recorded in the scope of every target it feeds, a target
		// without scm included, so that its version in use always has one to compare to.
		scmIDs := []uuid.UUID{}
		for _, targetID := range targetIDs {
			if len(targetSCMs[targetID]) == 0 {
				scmIDs = appendUnique(scmIDs, uuid.Nil)
				continue
			}
			scmIDs = appendUnique(scmIDs, targetSCMs[targetID]...)
		}
		if len(targetIDs) == 0 {
			scmIDs = reportSCMs
		}

		found, prefix, suffix := sourceVersion(source)

		available, availableOK := normalizeVersion(purlType, found)
		availableOK = availableOK && source.Result != result.FAILURE
		record(purl, InventoryRoleAvailable, scmIDs, available, availableOK)

		for _, targetID := range targetIDs {
			target := report.Targets[targetID]
			targetPrefix, targetSuffix := prefix, suffix
			if targetPrefix == "" && targetSuffix == "" {
				targetPrefix, targetSuffix = versionAffixes(target.NewInformation, found)
			}
			version, ok := normalizeVersion(purlType, targetVersion(target.Information, targetPrefix, targetSuffix))
			ok = ok && target.Result != result.FAILURE && (!availableOK || sameVersionShape(version, available))
			record(purl, InventoryRoleInUse, targetSCMs[targetID], version, ok)
		}
	}

	// Concurrent reports upsert the same rows. Doing it in the same order everywhere
	// keeps their transactions from deadlocking on each other.
	slices.SortFunc(inventory.entries, func(a, b inventoryEntry) int {
		return cmp.Or(
			cmp.Compare(a.purl, b.purl),
			cmp.Compare(a.version, b.version),
			compareScopes(a.inventoryScope, b.inventoryScope),
		)
	})

	// settled tells, per purl and role, whether the report found every version of it,
	// and whether any of them is without scm.
	type settledState struct{ complete, withoutSCM bool }
	settled := map[[2]string]settledState{}
	for s, ok := range complete {
		if ok {
			inventory.complete = append(inventory.complete, s)
		}

		key := [2]string{s.purl, s.role}
		state, found := settled[key]
		settled[key] = settledState{
			complete:   ok && (!found || state.complete),
			withoutSCM: state.withoutSCM || s.scmID == uuid.Nil,
		}
	}

	// A report which found every version of a package and role, none of them without
	// scm, also tells that the pipeline has nothing left without scm there: what an
	// earlier report found without scm, before its target resolved to an scm, is
	// superseded. A target still without scm keeps that scope, as does a report which
	// failed to find a version anywhere for the package and role.
	for key, state := range settled {
		if state.complete && !state.withoutSCM {
			inventory.complete = append(inventory.complete, inventoryScope{purl: key[0], role: key[1], scmID: uuid.Nil})
		}
	}
	slices.SortFunc(inventory.complete, compareScopes)

	inventory.scmIDs = reportSCMs

	return inventory
}

const upsertInventoryPackageQuery = `
INSERT INTO inventory_packages (purl, version, created_at, updated_at, last_pipeline_report_at)
VALUES ($1, $2, $3, $3, $3)
ON CONFLICT ON CONSTRAINT inventory_packages_purl_version_unique DO UPDATE SET
	last_pipeline_report_at = GREATEST(inventory_packages.last_pipeline_report_at, EXCLUDED.last_pipeline_report_at),
	updated_at = EXCLUDED.updated_at
RETURNING id`

const upsertInventoryUsageQuery = `
INSERT INTO inventory_usages (package_id, role, pipeline_id, scm_id, last_report_id, created_at, updated_at, last_pipeline_report_at)
VALUES ($1, $2, $3, $4, $5, $6, $6, $6)
ON CONFLICT ON CONSTRAINT inventory_usages_unique DO UPDATE SET
	last_report_id = CASE
		WHEN EXCLUDED.last_pipeline_report_at >= inventory_usages.last_pipeline_report_at THEN EXCLUDED.last_report_id
		ELSE inventory_usages.last_report_id
	END,
	last_pipeline_report_at = GREATEST(inventory_usages.last_pipeline_report_at, EXCLUDED.last_pipeline_report_at),
	updated_at = EXCLUDED.updated_at`

// newerPipelineReportsQuery returns the reports of the pipeline $1 newer than $2, other
// than $3, with the scms they cover.
const newerPipelineReportsQuery = `
SELECT r.data, COALESCE(r.target_db_scm_ids, ARRAY[]::uuid[])
FROM pipelineReports r
WHERE r.pipeline_id = $1 AND r.created_at > $2 AND r.id <> $3`

// newerReports is what the reports of a pipeline newer than the one recorded tell.
type newerReports struct {
	inventories []reportInventory
	// scmIDs lists the scms the newer reports cover.
	scmIDs []uuid.UUID
}

// readNewerReports reads what the reports of pipelineID newer than seenAt, other than
// reportID, tell about the packages of the pipeline.
func readNewerReports(ctx context.Context, tx pgx.Tx, pipelineID string, seenAt time.Time, reportID uuid.UUID) (newerReports, error) {
	newer := newerReports{}

	rows, err := tx.Query(ctx, newerPipelineReportsQuery, pipelineID, seenAt, reportID)
	if err != nil {
		return newer, err
	}
	type stored struct {
		data   []byte
		scmIDs []uuid.UUID
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stored, error) {
		s := stored{}
		err := row.Scan(&s.data, &s.scmIDs)
		return s, err
	})
	if err != nil {
		return newer, err
	}

	// scms caches the scms of a url and branch, as InsertReport resolved them.
	scms := map[[2]string][]uuid.UUID{}
	for _, s := range all {
		newer.scmIDs = appendUnique(newer.scmIDs, s.scmIDs...)

		report := reports.Report{}
		if err := json.Unmarshal(s.data, &report); err != nil {
			return newer, fmt.Errorf("reading a newer report: %w", err)
		}

		targetSCMs := map[string][]uuid.UUID{}
		for targetID, target := range report.Targets {
			if target == nil || target.Scm.URL == "" || target.Scm.Branch.Target == "" {
				continue
			}
			key := [2]string{target.Scm.URL, target.Scm.Branch.Target}
			ids, ok := scms[key]
			if !ok {
				rows, err := tx.Query(ctx, "SELECT id FROM scms WHERE url = $1 AND branch = $2", key[0], key[1])
				if err != nil {
					return newer, err
				}
				if ids, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
					return newer, err
				}
				scms[key] = ids
			}
			// Only the scms the report was stored with count: one garbage collected and
			// created again since is not the one it told about.
			for _, id := range ids {
				if slices.Contains(s.scmIDs, id) {
					targetSCMs[targetID] = append(targetSCMs[targetID], id)
				}
			}
		}

		newer.inventories = append(newer.inventories, collectInventory(report, targetSCMs))
	}

	return newer, nil
}

// supersedes tells whether a newer report told what is current in the scope s: it found
// every version there, or it no longer follows the package there. A newer report which
// failed to find a version in s, or which may follow packages it did not report, told
// nothing about it, and what an older report found there still holds.
func (n newerReports) supersedes(s inventoryScope) bool {
	for _, newer := range n.inventories {
		if slices.Contains(newer.complete, s) {
			return true
		}
		if len(newer.purls) > 0 && newer.allPurls && !slices.Contains(newer.purls, s.purl) &&
			(s.scmID == uuid.Nil || slices.Contains(newer.scmIDs, s.scmID)) {
			return true
		}
	}
	return false
}

// pruneInventoryUsagesQuery deletes the older usages of a pipeline, in the scopes $4,
// $5 and $6 (purl, role, scm) the report found every version of, which it did not find
// again. A pipeline ID can be shared by the same manifest running against several
// repositories, hence the scm in the scope.
const pruneInventoryUsagesQuery = `
DELETE FROM inventory_usages u
USING inventory_packages p, unnest($4::text[], $5::text[], $6::uuid[]) AS s(purl, role, scm)
WHERE p.id = u.package_id
	AND u.pipeline_id = $1
	AND u.last_report_id <> $2
	AND u.last_pipeline_report_at <= $3
	AND p.purl = s.purl
	AND u.role = s.role
	AND u.scm_id IS NOT DISTINCT FROM s.scm`

// pruneUnfollowedInventoryUsagesQuery deletes the older usages of a pipeline, in the scms
// $4, or without scm when $6, of the packages its sources no longer follow: the purls
// missing from $5.
const pruneUnfollowedInventoryUsagesQuery = `
DELETE FROM inventory_usages u
USING inventory_packages p
WHERE p.id = u.package_id
	AND u.pipeline_id = $1
	AND u.last_report_id <> $2
	AND u.last_pipeline_report_at <= $3
	AND (u.scm_id = ANY($4::uuid[]) OR ($6 AND u.scm_id IS NULL))
	AND NOT (p.purl = ANY($5::text[]))`

// lockInventoryPackagesQuery locks the packages $1, in the order recordInventory upserts
// them.
const lockInventoryPackagesQuery = `
SELECT p.id FROM inventory_packages p
WHERE p.id = ANY($1::uuid[])
ORDER BY p.purl COLLATE "C", p.version COLLATE "C"
FOR UPDATE`

// deleteUnusedInventoryPackagesQuery deletes the packages $1 left without any usage,
// unless they are skipped or were found since $2 by a report published meanwhile.
const deleteUnusedInventoryPackagesQuery = `
DELETE FROM inventory_packages p
WHERE p.id = ANY($1::uuid[])
	AND NOT p.skipped
	AND p.last_pipeline_report_at <= $2
	AND NOT EXISTS (SELECT 1 FROM inventory_usages u WHERE u.package_id = p.id)`

// recordReportInventory records the inventory of a stored report in its own transaction,
// so that failing to record it never loses the report. It carries on when the
// publisher goes away, the report being stored already.
func recordReportInventory(ctx context.Context, reportID uuid.UUID, pipelineID string, seenAt time.Time, inventory reportInventory) error {
	if len(inventory.entries) == 0 && (pipelineID == "" || len(inventory.purls) == 0) {
		return nil
	}

	ctx = context.WithoutCancel(ctx)
	return retryOnConflict(ctx, func() error {
		return pgx.BeginFunc(ctx, DB, func(tx pgx.Tx) error {
			return recordInventory(ctx, tx, reportID, pipelineID, seenAt, inventory)
		})
	})
}

// recordInventory stores the package versions a report found, and deletes the usages of
// its pipeline the report superseded. seenAt is the creation date of the report.
//
// A newer report of the pipeline which told what is current in a scope, by finding every
// version there or no longer following the package there, leaves this one nothing to
// change in it. What a pipeline found without scm, such as a source feeding no target,
// is told by every report of it.
func recordInventory(ctx context.Context, tx pgx.Tx, reportID uuid.UUID, pipelineID string, seenAt time.Time, inventory reportInventory) error {
	// The report is recorded in a transaction of its own, so it may have been deleted
	// since, along with the inventory it had then, which was none. In that case its
	// inventory is left out. Otherwise, locking the report makes a concurrent deletion
	// wait and then see this inventory.
	locked := 0
	err := tx.QueryRow(ctx, "SELECT 1 FROM pipelineReports WHERE id = $1 FOR SHARE", reportID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("locking report %s: %w", reportID, err)
	}

	newer := newerReports{}

	if pipelineID != "" {
		// Reports of the same pipeline record their inventory one after the other, so
		// that the later one sees what the earlier one committed.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('udash-inventory:' || $1, 0))", pipelineID); err != nil {
			return fmt.Errorf("locking the inventory of pipeline %q: %w", pipelineID, err)
		}

		if newer, err = readNewerReports(ctx, tx, pipelineID, seenAt, reportID); err != nil {
			return fmt.Errorf("looking up newer reports: %w", err)
		}
	}
	newerSCMs := newer.scmIDs
	anyNewer := len(newer.inventories) > 0
	isSuperseded := newer.supersedes

	packageIDs := map[[2]string]uuid.UUID{}
	for _, e := range inventory.entries {
		if isSuperseded(e.inventoryScope) {
			continue
		}

		key := [2]string{e.purl, e.version}
		packageID, ok := packageIDs[key]
		if !ok {
			if err := tx.QueryRow(ctx, upsertInventoryPackageQuery, e.purl, e.version, seenAt).Scan(&packageID); err != nil {
				return fmt.Errorf("upserting package %s@%s: %w", e.purl, e.version, err)
			}
			packageIDs[key] = packageID
		}

		if _, err := tx.Exec(ctx, upsertInventoryUsageQuery, packageID, e.role, pipelineID, nullableUUID(e.scmID), reportID, seenAt); err != nil {
			return fmt.Errorf("upserting usage of package %s@%s: %w", e.purl, e.version, err)
		}
	}

	if pipelineID == "" {
		return nil
	}

	pruned := []uuid.UUID{}
	prune := func(query string, args ...any) error {
		rows, err := tx.Query(ctx, query+" RETURNING u.package_id", args...)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		pruned = append(pruned, ids...)
		return err
	}

	// A report with no purl at all, such as one published by an Updatecli version which
	// does not report purls, tells nothing about the packages its pipeline follows, nor
	// does one with a source which may have failed before inferring its purl.
	if len(inventory.purls) > 0 && inventory.allPurls {
		scmIDs := []uuid.UUID{}
		for _, id := range inventory.scmIDs {
			if !slices.Contains(newerSCMs, id) {
				scmIDs = append(scmIDs, id)
			}
		}
		if err := prune(pruneUnfollowedInventoryUsagesQuery, pipelineID, reportID, seenAt, scmIDs, inventory.purls, !anyNewer); err != nil {
			return fmt.Errorf("deleting the usages of packages no longer followed: %w", err)
		}
	}

	purls, roles, scms := []string{}, []string{}, []pgtype.UUID{}
	for _, s := range inventory.complete {
		if !isSuperseded(s) {
			purls = append(purls, s.purl)
			roles = append(roles, s.role)
			scms = append(scms, nullableUUID(s.scmID))
		}
	}

	if len(purls) > 0 {
		if err := prune(pruneInventoryUsagesQuery, pipelineID, reportID, seenAt, purls, roles, scms); err != nil {
			return fmt.Errorf("deleting superseded usages: %w", err)
		}
	}

	if len(pruned) > 0 {
		// Locked first, so that the deletion reads the usages a report published
		// meanwhile committed: a single statement would read them from the snapshot
		// taken before waiting on its rows, and cascade the new usages away.
		if _, err := tx.Exec(ctx, lockInventoryPackagesQuery, pruned); err != nil {
			return fmt.Errorf("locking packages left without usage: %w", err)
		}
		if _, err := tx.Exec(ctx, deleteUnusedInventoryPackagesQuery, pruned, seenAt); err != nil {
			return fmt.Errorf("deleting packages left without usage: %w", err)
		}
	}

	return nil
}

// isRetryable tells whether postgres aborted a statement to break a deadlock or a
// serialization conflict, which running it again can resolve.
func isRetryable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40P01" || pgErr.Code == "40001")
}

// retryOnConflict runs fn until it succeeds, fails for another reason than a conflict
// with a concurrent transaction, or maxInventoryAttempts is reached.
func retryOnConflict(ctx context.Context, fn func() error) error {
	var err error
	for attempt := 1; attempt <= maxInventoryAttempts; attempt++ {
		if err = fn(); err == nil || !isRetryable(err) || ctx.Err() != nil {
			return err
		}
		logrus.Debugf("attempt %d/%d conflicted with a concurrent transaction: %s", attempt, maxInventoryAttempts, err)
	}
	return err
}

// inventoryPackageColumns are the columns read into a model.InventoryPackage by
// scanInventoryPackage, on inventory_packages aliased as "p".
var inventoryPackageColumns = []any{
	"p.id", "p.purl", "p.version",
	"p.skipped", "p.skipped_reason", "p.skipped_by", "p.skipped_at",
	"p.created_at", "p.updated_at", "p.last_pipeline_report_at",
	"(SELECT count(*) FROM inventory_usages u WHERE u.package_id = p.id) AS usage_count",
	"(SELECT count(DISTINCT u.scm_id) FROM inventory_usages u WHERE u.package_id = p.id) AS scm_count",
}

// inventoryPackageFields returns where to scan inventoryPackageColumns into p.
func inventoryPackageFields(p *model.InventoryPackage) []any {
	return []any{
		&p.ID, &p.Purl, &p.Version,
		&p.Skipped, &p.SkippedReason, &p.SkippedBy, &p.SkippedAt,
		&p.CreatedAt, &p.UpdatedAt, &p.LastPipelineReportAt,
		&p.UsageCount, &p.SCMCount,
	}
}

func scanInventoryPackage(row pgx.Row) (model.InventoryPackage, error) {
	p := model.InventoryPackage{}
	err := row.Scan(inventoryPackageFields(&p)...)
	return p, err
}

// scmFromColumns returns the scm of a left joined scms row, nil when there is none. A
// usage whose scm was garbage collected meanwhile only has its id.
func scmFromColumns(id *uuid.UUID, url, branch *string) *model.SCM {
	if id == nil {
		return nil
	}
	scm := &model.SCM{ID: *id}
	if url != nil {
		scm.URL = *url
	}
	if branch != nil {
		scm.Branch = *branch
	}
	return scm
}

func queryRows(ctx context.Context, query bob.BaseQuery[*dialect.SelectQuery]) (pgx.Rows, error) {
	queryString, args, err := query.Build(ctx)
	if err != nil {
		return nil, fmt.Errorf("building query failed: %s\n\t%w", queryString, err)
	}

	rows, err := DB.Query(ctx, queryString, args...)
	if err != nil {
		return nil, fmt.Errorf("query failed: %q\n\t%w", queryString, err)
	}

	return rows, nil
}

// parseInventoryFilter validates the purl and version filters of a request, and returns
// them in the form stored in the inventory. versions lists the stored spellings the
// version filter matches, it is empty when the request filters on no version.
//
// Without a purl, the version is not known to belong to a type where a leading "v"
// is dropped, so both spellings are matched.
func parseInventoryFilter(purl, version string) (string, []string, error) {
	purlType := ""
	if purl != "" {
		canonical, t, err := canonicalPurl(purl)
		if err != nil {
			return "", nil, fmt.Errorf("%w: parsing purl %q: %w", ErrInvalidParameter, purl, err)
		}
		purl, purlType = canonical, t
	}

	if version == "" {
		return purl, nil, nil
	}

	normalized, ok := normalizeVersion(purlType, version)
	if !ok {
		return "", nil, fmt.Errorf("%w: version %q is not a version", ErrInvalidParameter, version)
	}

	versions := []string{normalized}
	if purl == "" {
		trimmed := trimVersionPrefix(normalized)
		for _, v := range []string{trimmed, "v" + trimmed} {
			if v != normalized && trimVersionPrefix(v) == trimmed && !slices.Contains(versions, v) {
				versions = append(versions, v)
			}
		}
	}

	return purl, versions, nil
}

func parseUUIDParameter(name, value string) (uuid.UUID, error) {
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: parsing %s %q: %w", ErrInvalidParameter, name, value, err)
	}
	return id, nil
}

func validateInventoryRole(role string) error {
	if role != "" && !slices.Contains(InventoryRoles, role) {
		return fmt.Errorf("%w: role %q must be one of %v", ErrInvalidParameter, role, InventoryRoles)
	}
	return nil
}

// SearchInventoryPackagesParams contains the filters used to search package versions.
// Empty fields do not filter anything out.
type SearchInventoryPackagesParams struct {
	Purl  string
	Types []string
	// Name matches the packages whose name contains it, case ignored.
	Name    string
	Version string
	Skipped *bool
	// Role, ScmID and PipelineID keep the package versions with at least one usage
	// matching all of them; ScmIDs adds more scms to ScmID, a usage of any of them
	// matches. The time range then applies to these usages.
	Role   string
	ScmID  string
	ScmIDs []string
	// Repositories keeps the usages of any branch of these repository urls, alongside
	// ScmID and ScmIDs.
	Repositories []string
	PipelineID   string
	StartTime    string
	EndTime      string
	// Limit lower than one returns every result. Page is one based.
	Limit int
	Page  int
}

// SearchInventoryPackages returns the package versions matching the params, the most
// recently found first, along with how many match in total.
func SearchInventoryPackages(ctx context.Context, params SearchInventoryPackagesParams) ([]model.InventoryPackage, int, error) {
	purl, versions, err := parseInventoryFilter(params.Purl, params.Version)
	if err != nil {
		return nil, 0, err
	}

	if err := validateInventoryRole(params.Role); err != nil {
		return nil, 0, err
	}

	typePatterns, err := inventoryTypePatterns(params.Types)
	if err != nil {
		return nil, 0, err
	}

	namePattern, err := inventoryNamePattern(params.Name)
	if err != nil {
		return nil, 0, err
	}

	query := psql.Select(
		sm.Columns("p.id"),
		sm.From("inventory_packages").As("p"),
	)

	if purl != "" {
		query.Apply(sm.Where(psql.Raw("p.purl = ?", purl)))
	}

	if namePattern != "" {
		query.Apply(sm.Where(psql.Raw(inventoryNameMatch, namePattern)))
	}

	if len(typePatterns) > 0 {
		query.Apply(sm.Where(psql.Raw("p.purl LIKE ANY(?)", typePatterns)))
	}

	if len(versions) > 0 {
		query.Apply(sm.Where(psql.Raw("p.version = ANY(?)", versions)))
	}

	if params.Skipped != nil {
		query.Apply(sm.Where(psql.Raw("p.skipped = ?", *params.Skipped)))
	}

	usageConditions := []string{}
	usageArgs := []any{}

	if params.Role != "" {
		usageConditions = append(usageConditions, "u.role = ?")
		usageArgs = append(usageArgs, params.Role)
	}

	scmCondition, scmArgs, err := inventoryScmCondition(params.ScmID, params.ScmIDs, params.Repositories)
	if err != nil {
		return nil, 0, err
	}
	if scmCondition != "" {
		usageConditions = append(usageConditions, scmCondition)
		usageArgs = append(usageArgs, scmArgs...)
	}

	if params.PipelineID != "" {
		usageConditions = append(usageConditions, "u.pipeline_id = ?")
		usageArgs = append(usageArgs, params.PipelineID)
	}

	if len(usageConditions) > 0 {
		// The time range then applies to the matching usages: a package found by another
		// pipeline within the range does not mean the requested one found it then.
		start, end, err := resolveTimeRange(0, params.StartTime, params.EndTime)
		if err != nil {
			return nil, 0, err
		}
		if !start.IsZero() {
			usageConditions = append(usageConditions, "u.last_pipeline_report_at >= ? AND u.last_pipeline_report_at < ?")
			usageArgs = append(usageArgs, start, end)
		}

		query.Apply(sm.Where(psql.Raw(
			"EXISTS (SELECT 1 FROM inventory_usages u WHERE u.package_id = p.id AND "+strings.Join(usageConditions, " AND ")+")",
			usageArgs...,
		)))
	} else if err := applyRangeFilter("p.last_pipeline_report_at", dateRangeFilterParams{
		Query:     &query,
		StartTime: params.StartTime,
		EndTime:   params.EndTime,
	}); err != nil {
		return nil, 0, err
	}

	totalCount, err := countRows(ctx, query)
	if err != nil {
		return nil, 0, err
	}

	query.Apply(
		sm.OrderBy("p.last_pipeline_report_at").Desc(),
		sm.OrderBy("p.purl"),
		sm.OrderBy("p.version"),
	)
	applyPagination(&query, params.Limit, params.Page)

	pageQuery := psql.Select(
		sm.Columns(inventoryPackageColumns...),
		sm.From(query).As("page"),
		sm.InnerJoin("inventory_packages").As("p").On(psql.Raw("p.id = page.id")),
		sm.OrderBy("p.last_pipeline_report_at").Desc(),
		sm.OrderBy("p.purl"),
		sm.OrderBy("p.version"),
	)

	rows, err := queryRows(ctx, pageQuery)
	if err != nil {
		return nil, 0, err
	}

	packages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.InventoryPackage, error) {
		return scanInventoryPackage(row)
	})
	if err != nil {
		return nil, 0, fmt.Errorf("reading results: %w", err)
	}

	page := make([]*model.InventoryPackage, 0, len(packages))
	for i := range packages {
		page = append(page, &packages[i])
	}
	if err := attachVulnerabilityStatus(ctx, page); err != nil {
		return nil, 0, err
	}

	return packages, totalCount, nil
}

func countRows(ctx context.Context, query bob.BaseQuery[*dialect.SelectQuery]) (int, error) {
	rows, err := queryRows(ctx, psql.Select(sm.From(query).As("q"), sm.Columns("count(*)")))
	if err != nil {
		return 0, err
	}

	return pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])
}

// GetInventoryPackage returns a package version by id. It returns pgx.ErrNoRows when
// none has that id.
func GetInventoryPackage(ctx context.Context, id string) (*model.InventoryPackage, error) {
	packageID, err := parseUUIDParameter("package id", id)
	if err != nil {
		return nil, err
	}

	query := psql.Select(
		sm.Columns(inventoryPackageColumns...),
		sm.From("inventory_packages").As("p"),
		sm.Where(psql.Raw("p.id = ?", packageID)),
	)

	rows, err := queryRows(ctx, query)
	if err != nil {
		return nil, err
	}

	p, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (model.InventoryPackage, error) {
		return scanInventoryPackage(row)
	})
	if err != nil {
		return nil, err
	}

	return &p, nil
}

// SearchInventoryUsagesParams contains the filters used to search package usages.
// Empty fields do not filter anything out.
//
// ScmIDs adds more scms to ScmID: a usage of any of them matches.
type SearchInventoryUsagesParams struct {
	PackageID string
	Purl      string
	Version   string
	Role      string
	ScmID     string
	ScmIDs    []string
	// Repositories keeps the usages of any branch of these repository urls, alongside
	// ScmID and ScmIDs.
	Repositories []string
	PipelineID   string
	StartTime    string
	EndTime      string
	// Limit lower than one returns every result. Page is one based.
	Limit int
	Page  int
}

// SearchInventoryUsages returns the usages matching the params, the most recently found
// first, along with how many match in total.
func SearchInventoryUsages(ctx context.Context, params SearchInventoryUsagesParams) ([]model.InventoryUsage, int, error) {
	purl, versions, err := parseInventoryFilter(params.Purl, params.Version)
	if err != nil {
		return nil, 0, err
	}

	if err := validateInventoryRole(params.Role); err != nil {
		return nil, 0, err
	}

	query := psql.Select(
		sm.Columns("u.package_id", "u.role", "u.pipeline_id", "u.scm_id", "u.last_pipeline_report_at"),
		sm.From("inventory_usages").As("u"),
		sm.InnerJoin("inventory_packages").As("p").On(psql.Raw("p.id = u.package_id")),
	)

	if params.PackageID != "" {
		packageID, err := parseUUIDParameter("package id", params.PackageID)
		if err != nil {
			return nil, 0, err
		}
		query.Apply(sm.Where(psql.Raw("u.package_id = ?", packageID)))
	}

	if purl != "" {
		query.Apply(sm.Where(psql.Raw("p.purl = ?", purl)))
	}

	if len(versions) > 0 {
		query.Apply(sm.Where(psql.Raw("p.version = ANY(?)", versions)))
	}

	if params.Role != "" {
		query.Apply(sm.Where(psql.Raw("u.role = ?", params.Role)))
	}

	scmCondition, scmArgs, err := inventoryScmCondition(params.ScmID, params.ScmIDs, params.Repositories)
	if err != nil {
		return nil, 0, err
	}
	if scmCondition != "" {
		query.Apply(sm.Where(psql.Raw(scmCondition, scmArgs...)))
	}

	if params.PipelineID != "" {
		query.Apply(sm.Where(psql.Raw("u.pipeline_id = ?", params.PipelineID)))
	}

	if err := applyRangeFilter("u.last_pipeline_report_at", dateRangeFilterParams{
		Query:     &query,
		StartTime: params.StartTime,
		EndTime:   params.EndTime,
	}); err != nil {
		return nil, 0, err
	}

	totalCount, err := countRows(ctx, query)
	if err != nil {
		return nil, 0, err
	}

	// The usages hold no id, so the page is ordered on its unique key to stay stable.
	query.Apply(
		sm.OrderBy("u.last_pipeline_report_at").Desc(),
		sm.OrderBy("u.package_id"),
		sm.OrderBy("u.role"),
		sm.OrderBy("u.pipeline_id"),
		sm.OrderBy("u.scm_id"),
	)
	applyPagination(&query, params.Limit, params.Page)

	pageQuery := psql.Select(
		sm.Columns(
			"u.package_id", "p.purl", "p.version", "u.role", "u.pipeline_id",
			"COALESCE(r.pipeline_name, '')",
			"u.scm_id", "s.url", "s.branch",
			"u.last_report_id", "u.created_at", "u.updated_at", "u.last_pipeline_report_at",
		),
		sm.From(query).As("page"),
		sm.InnerJoin("inventory_usages").As("u").On(psql.Raw(
			"u.package_id = page.package_id AND u.role = page.role AND u.pipeline_id = page.pipeline_id AND u.scm_id IS NOT DISTINCT FROM page.scm_id",
		)),
		sm.InnerJoin("inventory_packages").As("p").On(psql.Raw("p.id = u.package_id")),
		sm.LeftJoin("pipelineReports").As("r").On(psql.Raw("r.id = u.last_report_id")),
		sm.LeftJoin("scms").As("s").On(psql.Raw("s.id = u.scm_id")),
		sm.OrderBy("u.last_pipeline_report_at").Desc(),
		sm.OrderBy("u.package_id"),
		sm.OrderBy("u.role"),
		sm.OrderBy("u.pipeline_id"),
		sm.OrderBy("u.scm_id"),
	)

	rows, err := queryRows(ctx, pageQuery)
	if err != nil {
		return nil, 0, err
	}

	usages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.InventoryUsage, error) {
		u := model.InventoryUsage{}
		var scmID *uuid.UUID
		var scmURL, scmBranch *string
		err := row.Scan(
			&u.PackageID, &u.Purl, &u.Version, &u.Role, &u.PipelineID,
			&u.PipelineName,
			&scmID, &scmURL, &scmBranch,
			&u.LastReportID, &u.CreatedAt, &u.UpdatedAt, &u.LastPipelineReportAt,
		)
		u.SCM = scmFromColumns(scmID, scmURL, scmBranch)
		return u, err
	})
	if err != nil {
		return nil, 0, fmt.Errorf("reading results: %w", err)
	}

	return usages, totalCount, nil
}

// GroupInventoryUsagesBySCM groups usages by scm, keeping the order in which each scm
// first appears. The usages without scm are grouped together.
func GroupInventoryUsagesBySCM(usages []model.InventoryUsage) []model.InventorySCMUsage {
	groups := []model.InventorySCMUsage{}
	index := map[string]int{}

	for _, u := range usages {
		key := ""
		if u.SCM != nil {
			key = u.SCM.ID.String()
		}

		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			groups = append(groups, model.InventorySCMUsage{SCM: u.SCM})
		}

		groups[i].Usages = append(groups[i].Usages, u)
		if u.LastPipelineReportAt.After(groups[i].LastPipelineReportAt) {
			groups[i].LastPipelineReportAt = u.LastPipelineReportAt
		}
	}

	return groups
}

// SetInventoryPackageSkipped marks a package version as skipped, or clears the mark
// along with its reason, author and date, and returns it. It returns pgx.ErrNoRows when
// no package version has that id.
func SetInventoryPackageSkipped(ctx context.Context, id string, skipped bool, reason, by string, at time.Time) (*model.InventoryPackage, error) {
	packageID, err := parseUUIDParameter("package id", id)
	if err != nil {
		return nil, err
	}

	var skippedAt *time.Time
	if skipped {
		skippedAt = &at
	} else {
		reason, by = "", ""
	}

	columns := make([]string, 0, len(inventoryPackageColumns))
	for _, c := range inventoryPackageColumns {
		columns = append(columns, c.(string))
	}

	p, err := scanInventoryPackage(DB.QueryRow(ctx,
		`UPDATE inventory_packages p
		SET skipped = $2, skipped_reason = $3, skipped_by = $4, skipped_at = $5, updated_at = $6
		WHERE p.id = $1
		RETURNING `+strings.Join(columns, ", "),
		packageID, skipped, reason, by, skippedAt, at,
	))
	if err != nil {
		return nil, err
	}

	return &p, nil
}

// DeleteInventoryPackage deletes a package version along with its usages. It returns
// pgx.ErrNoRows when no package version has that id.
func DeleteInventoryPackage(ctx context.Context, id string) error {
	packageID, err := parseUUIDParameter("package id", id)
	if err != nil {
		return err
	}

	tag, err := DB.Exec(ctx, "DELETE FROM inventory_packages WHERE id = $1", packageID)
	if err != nil {
		return fmt.Errorf("deleting package %s: %w", packageID, err)
	}

	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}

	return nil
}

// applyInventoryFilter restricts a reports query to the reports of the pipelines handling
// a package, or a version of it, in their scms, according to the inventory. table is the
// alias of the reports in the query, which must expose their pipeline_id and
// target_db_scm_ids columns.
//
// The inventory tells what pipelines handle now, so it only filters their latest report.
func applyInventoryFilter(query *bob.BaseQuery[*dialect.SelectQuery], table, purl, version string) error {
	if purl == "" && version == "" {
		return nil
	}

	// A pipeline ID can be shared by the same manifest running against several
	// repositories, so a report only matches the usages of its own scms. A usage without
	// scm, such as the one of a source feeding no target, matches every report of its
	// pipeline, as does a report without scm, such as one failing before its targets.
	condition, args, err := inventoryUsageCondition(table+".pipeline_id", fmt.Sprintf(`(
		u.scm_id IS NULL
		OR u.scm_id = ANY(%[1]s.target_db_scm_ids)
		OR cardinality(COALESCE(%[1]s.target_db_scm_ids, ARRAY[]::uuid[])) = 0
	)`, table), purl, version)
	if err != nil {
		return err
	}

	query.Apply(sm.Where(psql.Raw(condition, args...)))

	return nil
}

// inventoryUsageCondition returns the condition that the pipeline pipelineID uses the
// package purl, or that version of it, through a usage "u" matching scmMatch.
func inventoryUsageCondition(pipelineID, scmMatch, purl, version string) (string, []any, error) {
	if purl == "" {
		return "", nil, fmt.Errorf("%w: filtering on a version requires a purl", ErrInvalidParameter)
	}

	purl, versions, err := parseInventoryFilter(purl, version)
	if err != nil {
		return "", nil, err
	}

	condition := fmt.Sprintf(`EXISTS (
	SELECT 1 FROM inventory_usages u
	INNER JOIN inventory_packages ip ON ip.id = u.package_id
	WHERE u.pipeline_id = %s
	AND %s
	AND ip.purl = ?`, pipelineID, scmMatch)
	args := []any{purl}

	if len(versions) > 0 {
		condition += " AND ip.version = ANY(?)"
		args = append(args, versions)
	}

	return condition + ")", args, nil
}

// applyReportPurlFilter restricts a reports query, on the pipelineReports table, to the
// reports which hold a source following a package, according to each report itself.
//
// Updatecli reports purls in the canonical form canonicalPurl gives, so they compare as
// strings.
//
// Unlike applyInventoryFilter, it reads every report as it was, so it fits a search
// through the history of the reports. It cannot filter on a version: the version a
// report found has to be normalised, which only the inventory holds.
func applyReportPurlFilter(query *bob.BaseQuery[*dialect.SelectQuery], purl, version string) error {
	if purl == "" && version == "" {
		return nil
	}

	if version != "" {
		return fmt.Errorf("%w: filtering on a version requires the latest reports", ErrInvalidParameter)
	}

	purl, _, err := parseInventoryFilter(purl, "")
	if err != nil {
		return err
	}

	// No jsonpath here: its "?" filters would be taken for placeholders. jsonb_each is
	// only given an object, it fails on anything else.
	query.Apply(sm.Where(psql.Raw(
		`EXISTS (
	SELECT 1 FROM jsonb_each(
		CASE WHEN jsonb_typeof(pipelineReports.data -> 'Sources') = 'object'
			THEN pipelineReports.data -> 'Sources'
			ELSE '{}'::jsonb
		END
	) AS s(id, source)
	WHERE s.source ->> 'Purl' = ?
)`,
		purl,
	)))

	return nil
}

// SearchInventorySCMPackagesParams contains the filters used to search the packages by scm.
//
// Purl, ScmID (with ScmIDs, any of them), PipelineID and the time range scope the
// usages read: a version only shows when a matching usage found it. Version, Role,
// Skipped and Outdated then keep the packages of an scm with at least one usage
// matching all of them, while every version in scope is still returned, so a row
// shows what is in use next to what is available.
type SearchInventorySCMPackagesParams struct {
	Purl   string
	Types  []string
	Name   string
	ScmID  string
	ScmIDs []string
	// Repositories keeps the usages of any branch of these repository urls, alongside
	// ScmID and ScmIDs.
	Repositories []string
	PipelineID   string
	StartTime    string
	EndTime      string

	Version string
	Role    string
	// Skipped keeps the rows where a matching version is skipped, or where none is.
	Skipped *bool
	// Outdated keeps the rows where a pipeline uses another version than the one its
	// source found, or the rows where none does.
	Outdated *bool

	// Limit lower than one returns every row. Page is one based.
	Limit int
	Page  int
}

// outdatedUsageCondition is true for an in use usage whose pipeline found, in the same
// scm, another version of the package available.
const outdatedUsageCondition = `(u.role = 'in_use' AND EXISTS (
	SELECT 1 FROM inventory_usages a
	JOIN inventory_packages ap ON ap.id = a.package_id
	WHERE a.role = 'available'
		AND a.pipeline_id = u.pipeline_id
		AND a.scm_id IS NOT DISTINCT FROM u.scm_id
		AND ap.purl = p.purl
		AND a.package_id <> u.package_id))`

// inventorySCMPackagesQuery builds the query returning one row per package and scm
// matching params: purl, scm_id, last_pipeline_report_at, pipeline_count, outdated, url
// and branch, in no order. scope and scopeArgs are the conditions on the usages read,
// which reading the versions of the rows applies again. extraScope narrows the usages
// further, such as to the packages of a page.
func inventorySCMPackagesQuery(params SearchInventorySCMPackagesParams, extraScope []string, extraArgs []any) (bob.BaseQuery[*dialect.SelectQuery], []string, []any, error) {
	query := psql.Select()

	purl, versions, err := parseInventoryFilter(params.Purl, params.Version)
	if err != nil {
		return query, nil, nil, err
	}

	if err := validateInventoryRole(params.Role); err != nil {
		return query, nil, nil, err
	}

	// scope holds the conditions on the usages read, shared by both queries.
	scope := []string{}
	scopeArgs := []any{}

	if purl != "" {
		scope = append(scope, "p.purl = ?")
		scopeArgs = append(scopeArgs, purl)
	}

	typePatterns, err := inventoryTypePatterns(params.Types)
	if err != nil {
		return query, nil, nil, err
	}
	if len(typePatterns) > 0 {
		scope = append(scope, "p.purl LIKE ANY(?)")
		scopeArgs = append(scopeArgs, typePatterns)
	}

	namePattern, err := inventoryNamePattern(params.Name)
	if err != nil {
		return query, nil, nil, err
	}
	if namePattern != "" {
		scope = append(scope, inventoryNameMatch)
		scopeArgs = append(scopeArgs, namePattern)
	}

	scmCondition, scmArgs, err := inventoryScmCondition(params.ScmID, params.ScmIDs, params.Repositories)
	if err != nil {
		return query, nil, nil, err
	}
	if scmCondition != "" {
		scope = append(scope, scmCondition)
		scopeArgs = append(scopeArgs, scmArgs...)
	}

	if params.PipelineID != "" {
		scope = append(scope, "u.pipeline_id = ?")
		scopeArgs = append(scopeArgs, params.PipelineID)
	}

	start, end, err := resolveTimeRange(0, params.StartTime, params.EndTime)
	if err != nil {
		return query, nil, nil, err
	}
	if !start.IsZero() {
		scope = append(scope, "u.last_pipeline_report_at >= ? AND u.last_pipeline_report_at < ?")
		scopeArgs = append(scopeArgs, start, end)
	}

	scope = append(scope, extraScope...)
	scopeArgs = append(scopeArgs, extraArgs...)

	query.Apply(
		sm.Columns(
			"p.purl", "u.scm_id",
			"max(u.last_pipeline_report_at) AS last_pipeline_report_at",
			"count(DISTINCT u.pipeline_id) AS pipeline_count",
			"bool_or"+outdatedUsageCondition+" AS outdated",
			"s.url", "s.branch",
		),
		sm.From("inventory_usages").As("u"),
		sm.InnerJoin("inventory_packages").As("p").On(psql.Raw("p.id = u.package_id")),
		sm.LeftJoin("scms").As("s").On(psql.Raw("s.id = u.scm_id")),
		sm.GroupBy("p.purl"),
		sm.GroupBy("u.scm_id"),
		sm.GroupBy("s.url"),
		sm.GroupBy("s.branch"),
	)

	if len(scope) > 0 {
		query.Apply(sm.Where(psql.Raw(strings.Join(scope, " AND "), scopeArgs...)))
	}

	// match holds the conditions a single usage of a row must meet.
	match := []string{}
	matchArgs := []any{}

	if len(versions) > 0 {
		match = append(match, "p.version = ANY(?)")
		matchArgs = append(matchArgs, versions)
	}

	if params.Role != "" {
		match = append(match, "u.role = ?")
		matchArgs = append(matchArgs, params.Role)
	}

	matching := "true"
	if len(match) > 0 {
		matching = strings.Join(match, " AND ")
		query.Apply(sm.Having(psql.Raw("bool_or("+matching+")", matchArgs...)))
	}

	if params.Skipped != nil {
		condition := "bool_or(" + matching + " AND p.skipped)"
		if !*params.Skipped {
			condition = "NOT " + condition
		}
		query.Apply(sm.Having(psql.Raw(condition, matchArgs...)))
	}

	if params.Outdated != nil {
		condition := "bool_or(" + outdatedUsageCondition + ")"
		if !*params.Outdated {
			condition = "NOT " + condition
		}
		query.Apply(sm.Having(psql.Raw(condition)))
	}

	return query, scope, scopeArgs, nil
}

// scanInventorySCMPackageRows reads the rows of inventorySCMPackagesQuery, along with
// the purl and scm id of each, the empty string for none, to read their versions.
func scanInventorySCMPackageRows(rows pgx.Rows) ([]model.InventorySCMPackage, []string, []string, error) {
	defer rows.Close()

	entries := []model.InventorySCMPackage{}
	purls := []string{}
	scmIDs := []string{}
	for rows.Next() {
		e := model.InventorySCMPackage{InUse: []model.InventoryPackage{}, Available: []model.InventoryPackage{}}
		var scmID *uuid.UUID
		var scmURL, scmBranch *string

		if err := rows.Scan(&e.Purl, &scmID, &e.LastPipelineReportAt, &e.PipelineCount, &e.Outdated, &scmURL, &scmBranch); err != nil {
			return nil, nil, nil, fmt.Errorf("parsing result: %w", err)
		}

		pageSCM := ""
		if scmID != nil {
			pageSCM = scmID.String()
		}
		e.SCM = scmFromColumns(scmID, scmURL, scmBranch)

		entries = append(entries, e)
		purls = append(purls, e.Purl)
		scmIDs = append(scmIDs, pageSCM)
	}

	if err := rows.Err(); err != nil {
		return nil, nil, nil, fmt.Errorf("reading results: %w", err)
	}

	return entries, purls, scmIDs, nil
}

// SearchInventorySCMPackages returns one row per package and scm, ordered by package then
// repository, along with how many rows match in total.
func SearchInventorySCMPackages(ctx context.Context, params SearchInventorySCMPackagesParams) ([]model.InventorySCMPackage, int, error) {
	query, scope, scopeArgs, err := inventorySCMPackagesQuery(params, nil, nil)
	if err != nil {
		return nil, 0, err
	}

	totalCount, err := countRows(ctx, query)
	if err != nil {
		return nil, 0, err
	}

	query.Apply(
		sm.OrderBy(purlNameSQL("p.purl")),
		sm.OrderBy(purlTypeSQL("p.purl")),
		sm.OrderBy("p.purl"),
		sm.OrderBy("s.url").NullsFirst(),
		sm.OrderBy("s.branch"),
		sm.OrderBy("u.scm_id"),
	)
	applyPagination(&query, params.Limit, params.Page)

	rows, err := queryRows(ctx, query)
	if err != nil {
		return nil, 0, err
	}

	entries, pagePurls, pageSCMs, err := scanInventorySCMPackageRows(rows)
	if err != nil {
		return nil, 0, err
	}

	if len(entries) == 0 {
		return entries, totalCount, nil
	}

	if err := readInventorySCMPackageVersions(ctx, entries, pagePurls, pageSCMs, scope, scopeArgs); err != nil {
		return nil, 0, err
	}

	if err := attachVulnerabilityStatus(ctx, scmPackageVersions(entries)); err != nil {
		return nil, 0, err
	}

	return entries, totalCount, nil
}

// readInventorySCMPackageVersions fills the versions of the rows of a page, reading the
// usages in scope of each package and scm.
func readInventorySCMPackageVersions(ctx context.Context, entries []model.InventorySCMPackage, purls, scmIDs, scope []string, scopeArgs []any) error {
	query := psql.Select(
		sm.Columns(append([]any{"page.idx", "u.role"}, inventoryPackageColumns...)...),
		sm.From(psql.Raw("unnest(?::text[], ?::text[])", purls, scmIDs)).WithOrdinality().As("page", "purl", "scm", "idx"),
		sm.InnerJoin("inventory_packages").As("p").On(psql.Raw("p.purl = page.purl")),
		sm.InnerJoin("inventory_usages").As("u").On(psql.Raw(
			"u.package_id = p.id AND u.scm_id IS NOT DISTINCT FROM NULLIF(page.scm, '')::uuid",
		)),
		sm.GroupBy("page.idx"),
		sm.GroupBy("u.role"),
		sm.GroupBy("p.id"),
		sm.OrderBy("page.idx"),
		sm.OrderBy("p.last_pipeline_report_at").Desc(),
		sm.OrderBy("p.version"),
	)

	if len(scope) > 0 {
		query.Apply(sm.Where(psql.Raw(strings.Join(scope, " AND "), scopeArgs...)))
	}

	rows, err := queryRows(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var idx int
		var role string
		p := model.InventoryPackage{}
		if err := rows.Scan(
			append([]any{&idx, &role}, inventoryPackageFields(&p)...)...,
		); err != nil {
			return fmt.Errorf("parsing result: %w", err)
		}

		e := &entries[idx-1]
		if role == InventoryRoleInUse {
			e.InUse = append(e.InUse, p)
		} else {
			e.Available = append(e.Available, p)
		}
	}

	return rows.Err()
}

// inventoryTypePatterns validates purl types, such as "docker", and returns the LIKE
// patterns matching the packages of each. A stored purl is canonical, so its type is
// lower case and the prefix "pkg:<type>/" matches it exactly. A type holds no LIKE
// wildcard: the purl specification only allows letters, digits, ".", "+" and "-".
func inventoryTypePatterns(types []string) ([]string, error) {
	patterns := []string{}
	for _, t := range types {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" {
			continue
		}
		if !isPurlType(t) {
			return nil, fmt.Errorf("%w: %q is not a package type", ErrInvalidParameter, t)
		}
		patterns = appendUnique(patterns, "pkg:"+t+"/%")
	}
	return patterns, nil
}

// maxInventoryNameLength bounds the name searched, which no package name comes close to.
const maxInventoryNameLength = 200

// inventoryNameMatch is true when the name of p.purl, without its type or qualifiers,
// contains the pattern inventoryNamePattern returns. An npm scope is stored as "%40",
// which reads back as "@" so that "@vue" finds pkg:npm/%40vue/core.
// The qualifiers start at "?", written chr(63) as "?" is the query placeholder.
var inventoryNameMatch = "replace(split_part(" + purlNameSQL("p.purl") + ", chr(63), 1), '%40', '@') LIKE ? ESCAPE '\\'"

// inventoryNamePattern returns the LIKE pattern matching the package names that contain
// name, case ignored, or "" for an empty name. Wildcards in name match themselves.
func inventoryNamePattern(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "", nil
	}
	if len(name) > maxInventoryNameLength {
		return "", fmt.Errorf("%w: a package name holds at most %d characters", ErrInvalidParameter, maxInventoryNameLength)
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(name)
	return "%" + escaped + "%", nil
}

func isPurlType(t string) bool {
	if t == "" || t[0] < 'a' || t[0] > 'z' {
		return false
	}
	for _, r := range t {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '+' && r != '-' {
			return false
		}
	}
	return true
}

// ListInventoryTypes returns the purl types of the inventory, such as "docker", each
// with how many packages, without version, it holds.
func ListInventoryTypes(ctx context.Context) ([]model.InventoryType, error) {
	query := "SELECT " + purlTypeSQL("p.purl") + " AS type, count(DISTINCT p.purl) " +
		"FROM inventory_packages p GROUP BY 1 ORDER BY 1"

	rows, err := DB.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("query failed: %q\n\t%w", query, err)
	}
	defer rows.Close()

	types := []model.InventoryType{}
	for rows.Next() {
		t := model.InventoryType{}
		if err := rows.Scan(&t.Type, &t.PackageCount); err != nil {
			return nil, fmt.Errorf("parsing result: %w", err)
		}
		types = append(types, t)
	}

	return types, rows.Err()
}

// SearchInventoryPurlsParams contains the filters used to search packages, each with the
// scms handling it. The filters are those of SearchInventorySCMPackagesParams: a package
// shows when one of its scms matches, and its counts cover the matching scms.
type SearchInventoryPurlsParams struct {
	SearchInventorySCMPackagesParams
	// SCMLimit is the maximum number of scms returned per package, a value lower than
	// one returns them all.
	SCMLimit int
}

// SearchInventoryPurls returns the packages matching params, ordered by purl, each with
// its first scms and a summary of all of them, along with how many packages match.
func SearchInventoryPurls(ctx context.Context, params SearchInventoryPurlsParams) ([]model.InventoryPurl, int, error) {
	rowsQuery, _, _, err := inventorySCMPackagesQuery(params.SearchInventorySCMPackagesParams, nil, nil)
	if err != nil {
		return nil, 0, err
	}

	purlQuery := psql.Select(
		sm.Columns(
			"r.purl",
			"count(*) AS scm_count",
			"count(*) FILTER (WHERE r.outdated) AS outdated_count",
			"max(r.last_pipeline_report_at) AS last_pipeline_report_at",
		),
		sm.From(rowsQuery).As("r"),
		sm.GroupBy("r.purl"),
	)

	totalCount, err := countRows(ctx, purlQuery)
	if err != nil {
		return nil, 0, err
	}

	purlQuery.Apply(
		sm.OrderBy(purlNameSQL("r.purl")),
		sm.OrderBy(purlTypeSQL("r.purl")),
		sm.OrderBy("r.purl"),
	)
	applyPagination(&purlQuery, params.Limit, params.Page)

	rows, err := queryRows(ctx, purlQuery)
	if err != nil {
		return nil, 0, err
	}

	purls := []model.InventoryPurl{}
	index := map[string]int{}
	pagePurls := []string{}
	for rows.Next() {
		p := model.InventoryPurl{
			InUse:       []model.InventoryVersionSummary{},
			Available:   []model.InventoryVersionSummary{},
			SCMPackages: []model.InventorySCMPackage{},
		}
		if err := rows.Scan(&p.Purl, &p.SCMCount, &p.OutdatedCount, &p.LastPipelineReportAt); err != nil {
			rows.Close()
			return nil, 0, fmt.Errorf("parsing result: %w", err)
		}
		index[p.Purl] = len(purls)
		purls = append(purls, p)
		pagePurls = append(pagePurls, p.Purl)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("reading results: %w", err)
	}

	if len(purls) == 0 {
		return purls, totalCount, nil
	}

	// The scms of the page only: the same rows, narrowed to its packages.
	pageRows, scope, scopeArgs, err := inventorySCMPackagesQuery(
		params.SearchInventorySCMPackagesParams, []string{"p.purl = ANY(?)"}, []any{pagePurls},
	)
	if err != nil {
		return nil, 0, err
	}

	if err := readInventoryPurlSCMs(ctx, purls, index, pageRows, scope, scopeArgs, params.SCMLimit); err != nil {
		return nil, 0, err
	}

	if err := readInventoryPurlVersions(ctx, purls, index, pageRows, scope, scopeArgs); err != nil {
		return nil, 0, err
	}

	versions := []*model.InventoryPackage{}
	for i := range purls {
		for j := range purls[i].InUse {
			versions = append(versions, &purls[i].InUse[j].InventoryPackage)
		}
		for j := range purls[i].Available {
			versions = append(versions, &purls[i].Available[j].InventoryPackage)
		}
		versions = append(versions, scmPackageVersions(purls[i].SCMPackages)...)
	}
	if err := attachVulnerabilityStatus(ctx, versions); err != nil {
		return nil, 0, err
	}

	return purls, totalCount, nil
}

// scmPackageVersions returns the versions of the scm packages, to fill in place.
func scmPackageVersions(entries []model.InventorySCMPackage) []*model.InventoryPackage {
	versions := []*model.InventoryPackage{}
	for i := range entries {
		for j := range entries[i].InUse {
			versions = append(versions, &entries[i].InUse[j])
		}
		for j := range entries[i].Available {
			versions = append(versions, &entries[i].Available[j])
		}
	}
	return versions
}

// readInventoryPurlSCMs fills the first scms of each package of a page, by repository.
func readInventoryPurlSCMs(ctx context.Context, purls []model.InventoryPurl, index map[string]int, pageRows bob.BaseQuery[*dialect.SelectQuery], scope []string, scopeArgs []any, limit int) error {
	ranked := psql.Select(
		sm.Columns("q.*", "row_number() OVER (PARTITION BY q.purl ORDER BY q.url NULLS FIRST, q.branch, q.scm_id) AS scm_rank"),
		sm.From(pageRows).As("q"),
	)

	query := psql.Select(
		sm.Columns("r.purl", "r.scm_id", "r.last_pipeline_report_at", "r.pipeline_count", "r.outdated", "r.url", "r.branch"),
		sm.From(ranked).As("r"),
		sm.OrderBy("r.purl"),
		sm.OrderBy("r.scm_rank"),
	)
	if limit > 0 {
		query.Apply(sm.Where(psql.Raw("r.scm_rank <= ?", limit)))
	}

	rows, err := queryRows(ctx, query)
	if err != nil {
		return err
	}

	entries, entryPurls, entrySCMs, err := scanInventorySCMPackageRows(rows)
	if err != nil {
		return err
	}

	if len(entries) == 0 {
		return nil
	}

	if err := readInventorySCMPackageVersions(ctx, entries, entryPurls, entrySCMs, scope, scopeArgs); err != nil {
		return err
	}

	for _, e := range entries {
		p := &purls[index[e.Purl]]
		p.SCMPackages = append(p.SCMPackages, e)
	}

	return nil
}

// readInventoryPurlVersions fills the versions of each package of a page, counting the
// matching scms where each is found.
func readInventoryPurlVersions(ctx context.Context, purls []model.InventoryPurl, index map[string]int, pageRows bob.BaseQuery[*dialect.SelectQuery], scope []string, scopeArgs []any) error {
	query := psql.Select(
		sm.Columns(append(
			[]any{"r.purl", "u.role"},
			append(inventoryPackageColumns, "count(DISTINCT COALESCE(r.scm_id::text, '')) AS repository_count")...,
		)...),
		sm.From(pageRows).As("r"),
		sm.InnerJoin("inventory_packages").As("p").On(psql.Raw("p.purl = r.purl")),
		sm.InnerJoin("inventory_usages").As("u").On(psql.Raw("u.package_id = p.id AND u.scm_id IS NOT DISTINCT FROM r.scm_id")),
		sm.GroupBy("r.purl"),
		sm.GroupBy("u.role"),
		sm.GroupBy("p.id"),
		sm.OrderBy("r.purl"),
		sm.OrderBy("repository_count").Desc(),
		sm.OrderBy("p.version"),
	)

	if len(scope) > 0 {
		query.Apply(sm.Where(psql.Raw(strings.Join(scope, " AND "), scopeArgs...)))
	}

	rows, err := queryRows(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var purl, role string
		v := model.InventoryVersionSummary{}
		if err := rows.Scan(
			append(append([]any{&purl, &role}, inventoryPackageFields(&v.InventoryPackage)...), &v.RepositoryCount)...,
		); err != nil {
			return fmt.Errorf("parsing result: %w", err)
		}

		p := &purls[index[purl]]
		if role == InventoryRoleInUse {
			p.InUse = append(p.InUse, v)
		} else {
			p.Available = append(p.Available, v)
		}
	}

	return rows.Err()
}

// purlNameSQL is the name of the purls in column, such as "library/nginx", lower cased.
// A purl has no slash before its type ends, so its name starts after the first one.
func purlNameSQL(column string) string {
	return "lower(substring(" + column + " from position('/' in " + column + ") + 1))"
}

// purlTypeSQL is the type of the purls in column, such as "docker".
func purlTypeSQL(column string) string {
	return "split_part(substr(" + column + ", 5), '/', 1)"
}
