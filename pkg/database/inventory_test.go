package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/model"
	"github.com/updatecli/udash/test"
	"github.com/updatecli/updatecli/pkg/core/reports"
	"github.com/updatecli/updatecli/pkg/core/result"
)

func TestNormalizeVersion(t *testing.T) {
	for _, tt := range []struct {
		purlType string
		in       string
		want     string
		ok       bool
	}{
		{"docker", "1.2.3", "1.2.3", true},
		// v1.2.3 and 1.2.3 can be two different docker tags.
		{"docker", "v1.2.3", "v1.2.3", true},
		{"golang", "v1.2.3", "1.2.3", true},
		{"github", "V1.2.3", "1.2.3", true},
		{"npm", " v1.2.3\n", "1.2.3", true},
		{"docker", "1.27-alpine", "1.27-alpine", true},
		{"docker", "sha256:0123abcd", "sha256:0123abcd", true},
		// Only a "v" in front of a digit is a version prefix.
		{"golang", "vendor-1", "vendor-1", true},
		{"golang", "v", "", false},
		{"docker", "", "", false},
		{"docker", "unknown", "", false},
		{"docker", "latest", "", false},
		{"docker", "image: nginx:1.2.3", "", false},
		{"docker", "1.2.3\n1.2.4", "", false},
		// Text naming what the version belongs to is dropped.
		{"docker", "nginx:v1.2.3", "v1.2.3", true},
		{"docker", "library/nginx:1.2.3", "1.2.3", true},
		{"golang", "example.com/module@v1.2.3", "1.2.3", true},
		{"pypi", "package=1.2.3", "1.2.3", true},
		{"npm", "=1.2.3", "1.2.3", true},
		// A comparison operator is kept, a range is no exact version.
		{"pypi", ">=1.2.3", ">=1.2.3", true},
		{"pypi", "requests>=2.31", ">=2.31", true},
		{"pypi", "requests==2.31", "==2.31", true},
		{"pypi", "requests~=2.31", "~=2.31", true},
		{"npm", "<=1.2.3", "<=1.2.3", true},
		{"pypi", "requests: >=2.31", "", false},
		{"docker", string(make([]byte, maxInventoryVersionLength+1)), "", false},
	} {
		got, ok := normalizeVersion(tt.purlType, tt.in)
		assert.Equal(t, tt.ok, ok, "%s %q", tt.purlType, tt.in)
		assert.Equal(t, tt.want, got, "%s %q", tt.purlType, tt.in)
	}
}

func TestCanonicalPurl(t *testing.T) {
	got, purlType, err := canonicalPurl("pkg:docker/library/nginx")
	require.NoError(t, err)
	assert.Equal(t, "pkg:docker/library/nginx", got)
	assert.Equal(t, "docker", purlType)

	_, _, err = canonicalPurl("pkg:docker/library/nginx@1.27.3")
	assert.Error(t, err, "a purl identifying a package carries no version")

	// The canonical form of Updatecli, which a report holds.
	a, _, err := canonicalPurl("pkg:helm/chart?repository_url=HTTPS://Charts.Example.com/")
	require.NoError(t, err)
	b, _, err := canonicalPurl("pkg:helm/chart?repository_url=https://charts.example.com")
	require.NoError(t, err)
	assert.Equal(t, a, b, "url qualifiers must be spelled in a single way")

	_, _, err = canonicalPurl("nginx")
	assert.Error(t, err)
}

func TestSourceAndTargetVersion(t *testing.T) {
	for _, tt := range []struct {
		name                   string
		raw, transformed       string
		target                 string
		wantSource, wantTarget string
	}{
		{"no transformer", "1.25.0", "1.25.0", "1.24.0", "1.25.0", "1.24.0"},
		{"addprefix", "1.25.0", "nginx:1.25.0", "nginx:1.24.0", "1.25.0", "1.24.0"},
		{"addprefix and addsuffix", "1.25.0", "nginx:1.25.0-alpine", "nginx:1.24.0-alpine", "1.25.0", "1.24.0"},
		{"target without the added text", "1.25.0", "nginx:1.25.0", "1.24.0", "1.25.0", "1.24.0"},
		// The transformers rewrote the value, the transformed value is the version.
		{"trimprefix", "release-1.25.0", "1.25.0", "1.24.0", "1.25.0", "1.24.0"},
		// Text added without separator continues the version.
		{"addsuffix .0", "1.2", "1.2.0", "1.1.0", "1.2.0", "1.1.0"},
		{"addprefix v", "1.2.0", "v1.2.0", "v1.1.0", "v1.2.0", "v1.1.0"},
		{"failed source", "", "", "1.24.0", "", "1.24.0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			version, prefix, suffix := sourceVersion(&result.Source{Information: tt.raw, TransformedInformation: tt.transformed})
			assert.Equal(t, tt.wantSource, version)
			assert.Equal(t, tt.wantTarget, targetVersion(tt.target, prefix, suffix))
		})
	}
}

func TestCollectInventoryTrustsReportedPurls(t *testing.T) {
	// Updatecli refuses a registry hosted on the machine it runs on. The report was
	// produced elsewhere, so its purl is kept as reported.
	got := collectInventory(reports.Report{
		ID: "pipeline",
		Sources: map[string]*result.Source{
			"app":       {Result: result.SUCCESS, Information: "1.0.0", TransformedInformation: "1.0.0", Purl: "pkg:docker/team/app?repository_url=localhost:5000"},
			"versioned": {Result: result.SUCCESS, Information: "1.0.0", TransformedInformation: "1.0.0", Purl: "pkg:docker/team/other@1.0.0"},
		},
	}, nil)

	require.Len(t, got.entries, 1)
	assert.Equal(t, "pkg:docker/team/app?repository_url=localhost:5000", got.entries[0].purl)
}

func TestSameVersionShape(t *testing.T) {
	assert.True(t, sameVersionShape("1.2.3", "v1.2.2"))
	assert.False(t, sameVersionShape("1.2.3", "release-1.2.2"), "target text")
	assert.True(t, sameVersionShape("1a2b3c4d5e6f70819a2b3c4d5e6f70819a2b3c4d", "fe3d3c4d5e6f70819a2b3c4d5e6f70819a2b3c4d"),
		"two commit ids, whatever their first character")
	assert.False(t, sameVersionShape("1a2b3c4d5e6f70819a2b3c4d5e6f70819a2b3c4d", "fe3d3c4"), "commit ids of different lengths")
	assert.False(t, sameVersionShape("1a2b3c4d", "release-1"), "target text next to a commit id")
}

func TestCollectInventoryAvailableWithoutSCM(t *testing.T) {
	scm := uuid.New()
	got := collectInventory(reports.Report{
		ID: "pipeline",
		Sources: map[string]*result.Source{
			"nginx": {Result: result.SUCCESS, Information: "1.27.3", TransformedInformation: "1.27.3", Purl: "pkg:docker/library/nginx"},
		},
		Targets: map[string]*result.Target{
			"compose": {SourceID: "nginx", Result: result.SUCCESS, Information: "1.27.2"},
			"local":   {SourceID: "nginx", Result: result.SUCCESS, Information: "1.27.1"},
		},
	}, map[string][]uuid.UUID{"compose": {scm}})

	available := []uuid.UUID{}
	for _, e := range got.entries {
		if e.role == InventoryRoleAvailable {
			available = append(available, e.scmID)
		}
	}
	assert.ElementsMatch(t, []uuid.UUID{scm, uuid.Nil}, available,
		"the target without scm gets the available version to compare to, next to the one with an scm")
}

func TestCollectInventoryAvailableFeedingNoTarget(t *testing.T) {
	first, second := uuid.New(), uuid.New()
	source := &result.Source{Result: result.SUCCESS, Information: "3.0.1", TransformedInformation: "3.0.1", Purl: "pkg:npm/%40actions/core"}

	got := collectInventory(reports.Report{
		ID:      "pipeline",
		Sources: map[string]*result.Source{"core": source},
		Targets: map[string]*result.Target{
			"dist": {SourceID: "other", Result: result.SUCCESS},
			"docs": {Result: result.SUCCESS},
		},
	}, map[string][]uuid.UUID{"dist": {first}, "docs": {second}})

	assert.ElementsMatch(t, []inventoryEntry{
		{inventoryScope: inventoryScope{purl: "pkg:npm/%40actions/core", role: InventoryRoleAvailable, scmID: first}, version: "3.0.1"},
		{inventoryScope: inventoryScope{purl: "pkg:npm/%40actions/core", role: InventoryRoleAvailable, scmID: second}, version: "3.0.1"},
	}, got.entries, "a source no target reads is about every repository the pipeline changes, with no version in use")

	got = collectInventory(reports.Report{
		ID:      "pipeline",
		Sources: map[string]*result.Source{"core": source},
		Targets: map[string]*result.Target{"local": {Result: result.SUCCESS}},
	}, map[string][]uuid.UUID{})

	assert.Equal(t, []inventoryEntry{
		{inventoryScope: inventoryScope{purl: "pkg:npm/%40actions/core", role: InventoryRoleAvailable, scmID: uuid.Nil}, version: "3.0.1"},
	}, got.entries, "without any target scm, it stays without scm")
}

func TestCollectInventoryRejectsTargetText(t *testing.T) {
	scm := uuid.New()
	got := collectInventory(reports.Report{
		ID: "pipeline",
		Sources: map[string]*result.Source{
			"nginx": {Result: result.SUCCESS, Information: "1.27.3", TransformedInformation: "1.27.3", Purl: "pkg:docker/library/nginx"},
		},
		Targets: map[string]*result.Target{
			// A target transformer added "release-" in front of the version, which does not
			// read as the label of a version, unlike "nginx:".
			"compose": {SourceID: "nginx", Result: result.SUCCESS, Information: "release-1.27.2"},
		},
	}, map[string][]uuid.UUID{"compose": {scm}})

	for _, e := range got.entries {
		assert.NotEqual(t, InventoryRoleInUse, e.role, "%+v", e)
	}
	for _, s := range got.complete {
		assert.NotEqual(t, InventoryRoleInUse, s.role, "what is in use is unknown: %+v", s)
	}
}

// TestCollectInventoryLearnsTargetAffixes covers a target written from a template, such as
// a GitHub workflow pinning "owner/repo@digest": the source holds the digest alone, and
// what the target wrote tells the text around it, so the old value reads alike. A digit
// in the repository name, as in k8s-deploy, defeats reading the label on its own.
func TestCollectInventoryLearnsTargetAffixes(t *testing.T) {
	scm := uuid.New()
	collect := func(target *result.Target) []inventoryEntry {
		target.SourceID = "release"
		return collectInventory(reports.Report{
			ID: "pipeline",
			Sources: map[string]*result.Source{
				"release": {Result: result.SUCCESS, Information: "e1f2a3b4", TransformedInformation: "e1f2a3b4", Purl: "pkg:github/org/k8s-deploy"},
			},
			Targets: map[string]*result.Target{"workflow": target},
		}, map[string][]uuid.UUID{"workflow": {scm}}).entries
	}
	inUse := func(entries []inventoryEntry) []string {
		versions := []string{}
		for _, e := range entries {
			if e.role == InventoryRoleInUse {
				versions = append(versions, e.version)
			}
		}
		return versions
	}

	assert.Equal(t, []string{"d8cb9c0d"}, inUse(collect(&result.Target{
		Result: result.ATTENTION, Changed: true,
		Information: "org/k8s-deploy@d8cb9c0d", NewInformation: "org/k8s-deploy@e1f2a3b4",
	})), "changed")

	assert.Equal(t, []string{"e1f2a3b4"}, inUse(collect(&result.Target{
		Result:      result.SUCCESS,
		Information: "org/k8s-deploy@e1f2a3b4", NewInformation: "org/k8s-deploy@e1f2a3b4",
	})), "up to date")
}

func TestVersionAffixes(t *testing.T) {
	for _, tt := range []struct{ value, version, prefix, suffix string }{
		{"actions/setup-go@v7.1.0", "v7.1.0", "actions/setup-go@", ""},
		{"nginx:1.27.3-alpine", "1.27.3", "nginx:", "-alpine"},
		{"1.27.3", "1.27.3", "", ""},
		{"release1.27.3", "1.27.3", "", ""},
		{"1.27.30", "1.27.3", "", ""},
		{"", "1.27.3", "", ""},
	} {
		prefix, suffix := versionAffixes(tt.value, tt.version)
		assert.Equal(t, tt.prefix, prefix, tt.value)
		assert.Equal(t, tt.suffix, suffix, tt.value)
	}
}

func TestCollectInventory(t *testing.T) {
	scmA, scmB := uuid.New(), uuid.New()

	report := reports.Report{
		ID: "pipeline",
		Sources: map[string]*result.Source{
			"nginx": {
				Result:                 result.SUCCESS,
				Information:            "1.27.3",
				TransformedInformation: "nginx:1.27.3",
				Purl:                   "pkg:docker/library/nginx",
			},
			"nopurl": {
				Result:                 result.SUCCESS,
				TransformedInformation: "1.0.0",
			},
			"failed": {
				Result: result.FAILURE,
				Purl:   "pkg:docker/library/redis",
			},
			"orphan": {
				Result:                 result.SUCCESS,
				Information:            "v3.4.5",
				TransformedInformation: "v3.4.5",
				Purl:                   "pkg:golang/example.com/orphan",
			},
			"toolong": {
				Result:                 result.SUCCESS,
				TransformedInformation: "1.0.0",
				Purl:                   "pkg:generic/toolong?checksum=" + strings.Repeat("a", maxInventoryPurlLength),
			},
		},
		Targets: map[string]*result.Target{
			"app": {
				SourceID:    "nginx",
				Result:      result.ATTENTION,
				Information: "nginx:1.27.2",
			},
			"infra": {
				SourceID:    "nginx",
				Result:      result.SUCCESS,
				Information: "1.27.3",
			},
			"broken": {
				SourceID:    "nginx",
				Result:      result.FAILURE,
				Information: "1.0.0",
			},
			"wholeline": {
				SourceID:    "nginx",
				Result:      result.SUCCESS,
				Information: "image: nginx:1.27.3",
			},
			"redis": {
				SourceID:    "failed",
				Result:      result.SUCCESS,
				Information: "7.0.0",
			},
		},
	}

	targetSCMs := map[string][]uuid.UUID{
		"app":       {scmA},
		"infra":     {scmB},
		"broken":    {scmB},
		"wholeline": {scmB},
		"redis":     {scmA},
	}

	got := collectInventory(report, targetSCMs)

	want := []inventoryEntry{
		{inventoryScope: inventoryScope{purl: "pkg:docker/library/nginx", role: InventoryRoleInUse, scmID: scmA}, version: "1.27.2"},
		{inventoryScope: inventoryScope{purl: "pkg:docker/library/nginx", role: InventoryRoleAvailable, scmID: scmA}, version: "1.27.3"},
		{inventoryScope: inventoryScope{purl: "pkg:docker/library/nginx", role: InventoryRoleAvailable, scmID: scmB}, version: "1.27.3"},
		{inventoryScope: inventoryScope{purl: "pkg:docker/library/nginx", role: InventoryRoleInUse, scmID: scmB}, version: "1.27.3"},
		// A failed source gives no available version, its targets still tell what is in use.
		{inventoryScope: inventoryScope{purl: "pkg:docker/library/redis", role: InventoryRoleInUse, scmID: scmA}, version: "7.0.0"},
		// A source feeding no target is recorded in every scm the pipeline changes.
		{inventoryScope: inventoryScope{purl: "pkg:golang/example.com/orphan", role: InventoryRoleAvailable, scmID: scmA}, version: "3.4.5"},
		{inventoryScope: inventoryScope{purl: "pkg:golang/example.com/orphan", role: InventoryRoleAvailable, scmID: scmB}, version: "3.4.5"},
	}

	// Entries are sorted on the scm id, which is random, so they are compared as a set.
	assert.ElementsMatch(t, want, got.entries)

	complete := map[inventoryScope]bool{}
	for _, s := range got.complete {
		complete[s] = true
	}
	scope := func(purl, role string, scmID uuid.UUID) inventoryScope {
		return inventoryScope{purl: purl, role: role, scmID: scmID}
	}

	// scmA: the app target reported a version.
	assert.True(t, complete[scope("pkg:docker/library/nginx", InventoryRoleInUse, scmA)])
	// scmB: the broken target failed and the wholeline one reported no version, what
	// was in use there before is not known to be superseded.
	assert.False(t, complete[scope("pkg:docker/library/nginx", InventoryRoleInUse, scmB)])
	assert.True(t, complete[scope("pkg:docker/library/nginx", InventoryRoleAvailable, scmB)])
	// The redis source failed.
	assert.False(t, complete[scope("pkg:docker/library/redis", InventoryRoleAvailable, scmA)])
	assert.True(t, complete[scope("pkg:docker/library/redis", InventoryRoleInUse, scmA)])
}

func TestInventory(t *testing.T) {
	ctx := context.Background()

	postgresContainer, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)

	dbURL, err := postgresContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	require.NoError(t, Connect(ctx, Options{URI: dbURL}))
	require.NoError(t, RunMigrationUp(ctx))

	reset := func(t *testing.T) {
		t.Helper()
		_, err := DB.Exec(ctx, "TRUNCATE pipelineReports, scms, inventory_usages, inventory_packages, inventory_package_vulnerabilities, inventory_package_scans")
		require.NoError(t, err)
	}

	// nginxReport is the report of a pipeline updating nginx in the main branch of a
	// repository, which found inUse there and available upstream.
	nginxReport := func(pipelineID, repository, inUse, available string) reports.Report {
		return reports.Report{
			Name:   "Bump nginx in " + repository,
			ID:     pipelineID,
			Result: result.SUCCESS,
			Sources: map[string]*result.Source{
				"nginx": {
					Result:                 result.SUCCESS,
					Information:            available,
					TransformedInformation: available,
					Purl:                   "pkg:docker/library/nginx",
				},
			},
			Targets: map[string]*result.Target{
				"dockerfile": {
					SourceID:    "nginx",
					Result:      result.SUCCESS,
					Information: inUse,
					Scm: result.SCM{
						URL:    "https://example.com/" + repository + ".git",
						Branch: result.GitBranch{Source: "main", Working: "main", Target: "main"},
					},
				},
			},
		}
	}

	t.Run("packages are ordered by name, then by type", func(t *testing.T) {
		reset(t)

		for i, purl := range []string{"pkg:golang/zeta", "pkg:npm/Alpha", "pkg:docker/alpha", "pkg:docker/library/nginx"} {
			report := nginxReport(fmt.Sprintf("p%d", i), fmt.Sprintf("repo%d", i), "1.2.3", "1.2.4")
			report.Sources["nginx"].Purl = purl
			_, err := InsertReport(ctx, report, Publisher{})
			require.NoError(t, err)
		}

		purls, _, err := SearchInventoryPurls(ctx, SearchInventoryPurlsParams{})
		require.NoError(t, err)
		got := []string{}
		for _, p := range purls {
			got = append(got, p.Purl)
		}
		assert.Equal(t, []string{"pkg:docker/alpha", "pkg:npm/Alpha", "pkg:docker/library/nginx", "pkg:golang/zeta"}, got)
	})

	t.Run("packages are found by part of their name", func(t *testing.T) {
		reset(t)

		for i, purl := range []string{
			"pkg:docker/library/nginx",
			"pkg:docker/bitnami/nginx-ingress?repository_url=ghcr.io",
			"pkg:golang/github.com/spf13/cobra",
			"pkg:npm/%40vue/core",
			"pkg:docker/my_app",
		} {
			report := nginxReport(fmt.Sprintf("p%d", i), fmt.Sprintf("repo%d", i), "1.2.3", "1.2.4")
			report.Sources["nginx"].Purl = purl
			_, err := InsertReport(ctx, report, Publisher{})
			require.NoError(t, err)
		}

		find := func(t *testing.T, params SearchInventorySCMPackagesParams) []string {
			t.Helper()
			purls, total, err := SearchInventoryPurls(ctx, SearchInventoryPurlsParams{SearchInventorySCMPackagesParams: params})
			require.NoError(t, err)
			got := []string{}
			for _, p := range purls {
				got = append(got, p.Purl)
			}
			assert.Equal(t, len(got), total)
			return got
		}

		assert.Equal(t, []string{"pkg:docker/bitnami/nginx-ingress?repository_url=ghcr.io", "pkg:docker/library/nginx"},
			slices.Sorted(slices.Values(find(t, SearchInventorySCMPackagesParams{Name: " NGINX "}))), "case and spaces are ignored")
		assert.Empty(t, find(t, SearchInventorySCMPackagesParams{Name: "ghcr"}), "qualifiers are not part of the name")
		assert.Empty(t, find(t, SearchInventorySCMPackagesParams{Name: "docker"}), "the type is not part of the name")
		assert.Equal(t, []string{"pkg:npm/%40vue/core"}, find(t, SearchInventorySCMPackagesParams{Name: "@vue/"}), "an npm scope reads as @")
		assert.Equal(t, []string{"pkg:docker/my_app"}, find(t, SearchInventorySCMPackagesParams{Name: "_"}), "a wildcard matches itself")
		assert.Empty(t, find(t, SearchInventorySCMPackagesParams{Name: "%"}))
		assert.Equal(t, []string{"pkg:golang/github.com/spf13/cobra"}, find(t, SearchInventorySCMPackagesParams{Name: "cobra", Types: []string{"golang"}}))
		assert.Empty(t, find(t, SearchInventorySCMPackagesParams{Name: "cobra", Types: []string{"docker"}}), "name and ecosystem combine")

		rows, _, err := SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{Name: "cobra"})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.NotEmpty(t, rows[0].InUse, "the versions read again under the same scope")

		packages, total, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Name: "nginx"})
		require.NoError(t, err)
		assert.Equal(t, 4, total, "two versions of each nginx package")
		assert.Len(t, packages, 4)

		_, _, err = SearchInventoryPurls(ctx, SearchInventoryPurlsParams{SearchInventorySCMPackagesParams: SearchInventorySCMPackagesParams{Name: strings.Repeat("a", 201)}})
		assert.ErrorIs(t, err, ErrInvalidParameter)
	})

	t.Run("one row per package and scm, what is in use next to what is available", func(t *testing.T) {
		reset(t)

		// app1 is up to date, app2 and infra are behind, infra twice over.
		for _, r := range []struct{ pipeline, repository, inUse string }{
			{"bump-app1", "app1", "1.27.3"},
			{"bump-app2", "app2", "1.25.0"},
			{"bump-infra", "infra", "1.25.0"},
			{"bump-infra-edge", "infra", "1.26.0"},
		} {
			_, err := InsertReport(ctx, nginxReport(r.pipeline, r.repository, r.inUse, "1.27.3"), Publisher{})
			require.NoError(t, err)
		}

		versions := func(packages []model.InventoryPackage) []string {
			out := []string{}
			for _, p := range packages {
				out = append(out, p.Version)
			}
			slices.Sort(out)
			return out
		}

		rows, total, err := SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{})
		require.NoError(t, err)
		require.Equal(t, 3, total)
		require.Len(t, rows, 3)

		assert.Equal(t, "https://example.com/app1.git", rows[0].SCM.URL, "ordered by package then repository")
		assert.Equal(t, []string{"1.27.3"}, versions(rows[0].InUse))
		assert.Equal(t, []string{"1.27.3"}, versions(rows[0].Available))
		assert.False(t, rows[0].Outdated)

		assert.Equal(t, "https://example.com/infra.git", rows[2].SCM.URL)
		assert.Equal(t, []string{"1.25.0", "1.26.0"}, versions(rows[2].InUse))
		assert.Equal(t, []string{"1.27.3"}, versions(rows[2].Available))
		assert.True(t, rows[2].Outdated)
		assert.Equal(t, 2, rows[2].PipelineCount)
		assert.Equal(t, 3, rows[2].Available[0].SCMCount, "a version carries its counts, as a search does")

		outdated := true
		_, total, err = SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{Outdated: &outdated})
		require.NoError(t, err)
		assert.Equal(t, 2, total)

		// A version filter picks the rows, each still shows every version.
		rows, total, err = SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{
			Purl: "pkg:docker/library/nginx", Version: "1.26.0",
		})
		require.NoError(t, err)
		require.Equal(t, 1, total)
		assert.Equal(t, []string{"1.25.0", "1.26.0"}, versions(rows[0].InUse))

		// Ignoring a version in use only flags the rows using it.
		var ignored model.InventoryPackage
		for _, p := range rows[0].InUse {
			if p.Version == "1.25.0" {
				ignored = p
			}
		}
		_, err = SetInventoryPackageSkipped(ctx, ignored.ID.String(), true, "CVE", "alice", time.Now().UTC())
		require.NoError(t, err)

		skipped := true
		rows, total, err = SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{
			Role: InventoryRoleInUse, Skipped: &skipped,
		})
		require.NoError(t, err)
		require.Equal(t, 2, total)
		assert.Equal(t, "https://example.com/app2.git", rows[0].SCM.URL)

		rows, _, err = SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{Limit: 1, Page: 3})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, "https://example.com/infra.git", rows[0].SCM.URL, "pages follow the order")

		_, _, err = SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{Role: "used"})
		assert.ErrorIs(t, err, ErrInvalidParameter)

		// An ecosystem is a purl type, matched whatever its case.
		_, total, err = SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{Types: []string{"DOCKER", "golang"}})
		require.NoError(t, err)
		assert.Equal(t, 3, total)
		_, total, err = SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{Types: []string{"golang"}})
		require.NoError(t, err)
		assert.Equal(t, 0, total)
		_, total, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Types: []string{"docker"}})
		require.NoError(t, err)
		assert.Equal(t, 3, total, "every version of nginx")
		_, _, err = SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{Types: []string{"dock%"}})
		assert.ErrorIs(t, err, ErrInvalidParameter, "a type holds no wildcard")

		// By package: one package, three repositories, two behind, each version counted
		// once per repository finding it.
		purls, total, err := SearchInventoryPurls(ctx, SearchInventoryPurlsParams{SCMLimit: 2})
		require.NoError(t, err)
		require.Equal(t, 1, total)
		nginx := purls[0]
		assert.Equal(t, 3, nginx.SCMCount)
		assert.Equal(t, 2, nginx.OutdatedCount)
		require.Len(t, nginx.SCMPackages, 2, "the first repositories only")
		assert.Equal(t, "https://example.com/app1.git", nginx.SCMPackages[0].SCM.URL)
		assert.Equal(t, []string{"1.27.3"}, versions(nginx.SCMPackages[0].Available), "a repository row carries its versions")
		counts := map[string]int{}
		for _, v := range nginx.InUse {
			counts[v.Version] = v.RepositoryCount
		}
		assert.Equal(t, map[string]int{"1.25.0": 2, "1.26.0": 1, "1.27.3": 1}, counts)
		require.Len(t, nginx.Available, 1)
		assert.Equal(t, 3, nginx.Available[0].RepositoryCount)

		// The counts follow the filters: the repositories up to date are left out.
		purls, _, err = SearchInventoryPurls(ctx, SearchInventoryPurlsParams{
			SearchInventorySCMPackagesParams: SearchInventorySCMPackagesParams{Outdated: &outdated},
		})
		require.NoError(t, err)
		assert.Equal(t, 2, purls[0].SCMCount)
		assert.Equal(t, 2, purls[0].OutdatedCount)
		assert.Len(t, purls[0].SCMPackages, 2)

		types, err := ListInventoryTypes(ctx)
		require.NoError(t, err)
		assert.Equal(t, []model.InventoryType{{Type: "docker", PackageCount: 1}}, types)
	})

	t.Run("one package version used by several scms", func(t *testing.T) {
		reset(t)

		for _, repository := range []string{"app1", "app2", "infra"} {
			_, err := InsertReport(ctx, nginxReport("bump-"+repository, repository, "1.27.3", "1.27.3"), Publisher{})
			require.NoError(t, err)
		}

		packages, total, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		require.Equal(t, 1, total)
		assert.Equal(t, "1.27.3", packages[0].Version)
		assert.Equal(t, 6, packages[0].UsageCount, "an available and an in use usage per pipeline")
		assert.Equal(t, 3, packages[0].SCMCount)

		usages, total, err := SearchInventoryUsages(ctx, SearchInventoryUsagesParams{
			Purl:    "pkg:docker/library/nginx",
			Version: "1.27.3",
			Role:    InventoryRoleInUse,
		})
		require.NoError(t, err)
		require.Equal(t, 3, total)

		urls := []string{}
		for _, u := range usages {
			require.NotNil(t, u.SCM)
			urls = append(urls, u.SCM.URL)
			assert.Equal(t, "main", u.SCM.Branch)
			assert.NotEmpty(t, u.PipelineName)
		}
		assert.ElementsMatch(t, []string{
			"https://example.com/app1.git",
			"https://example.com/app2.git",
			"https://example.com/infra.git",
		}, urls)

		groups := GroupInventoryUsagesBySCM(usages)
		assert.Len(t, groups, 3)
	})

	t.Run("the scm summary and the open actions follow a package", func(t *testing.T) {
		reset(t)

		for _, r := range []struct{ repository, inUse string }{{"app1", "1.27.2"}, {"app2", "1.27.3"}} {
			_, err := InsertReport(ctx, nginxReport("bump-"+r.repository, r.repository, r.inUse, "1.27.3"), Publisher{})
			require.NoError(t, err)
		}
		redis := nginxReport("bump-app3", "app3", "7.0.0", "7.2.0")
		redis.Sources["nginx"].Purl = "pkg:docker/library/redis"
		_, err := InsertReport(ctx, redis, Publisher{})
		require.NoError(t, err)

		rows, _, err := GetSCM(ctx, GetSCMParams{})
		require.NoError(t, err)

		totals := func(purl, version string) map[string]int {
			t.Helper()
			dataset, err := GetSCMSummary(GetSCMSummaryParams{Ctx: ctx, ScmRows: rows, MonitoringDurationDays: 1, Purl: purl, Version: version})
			require.NoError(t, err)
			out := map[string]int{}
			for url, branches := range dataset.Data {
				for _, data := range branches {
					out[url] += data.TotalResult
				}
			}
			return out
		}

		all := totals("", "")
		assert.Equal(t, 1, all["https://example.com/app3.git"])

		nginx := totals("pkg:docker/library/nginx", "")
		assert.Equal(t, 1, nginx["https://example.com/app1.git"])
		assert.Equal(t, 1, nginx["https://example.com/app2.git"])
		assert.Equal(t, 0, nginx["https://example.com/app3.git"], "a pipeline not handling the package is left out")

		inUse := totals("pkg:docker/library/nginx", "1.27.2")
		assert.Equal(t, 1, inUse["https://example.com/app1.git"])
		assert.Equal(t, 0, inUse["https://example.com/app2.git"], "a pipeline using another version is left out")

		_, err = GetSCMSummary(GetSCMSummaryParams{Ctx: ctx, ScmRows: rows, MonitoringDurationDays: 1, Version: "1.27.2"})
		assert.ErrorIs(t, err, ErrInvalidParameter, "a version requires a purl")

		count := func(purl string) int {
			t.Helper()
			entries, _, err := SearchReportsSummary(ReportSummaryParams{Ctx: ctx, Days: 1, Purl: purl})
			require.NoError(t, err)
			n := 0
			for _, entry := range entries {
				for _, c := range entry.Results {
					n += c
				}
			}
			return n
		}
		assert.Equal(t, 3, count(""))
		assert.Equal(t, 2, count("pkg:docker/library/nginx"), "the activity summary follows the package too")

		_, total, _, err := SearchOpenActions(SearchOpenActionsParams{Ctx: ctx, Options: ReportSearchOptions{Days: 1}, Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		assert.Zero(t, total, "none of these reports opened an action")
		_, _, _, err = SearchOpenActions(SearchOpenActionsParams{Ctx: ctx, Options: ReportSearchOptions{Days: 1}, Purl: "nginx"})
		assert.ErrorIs(t, err, ErrInvalidParameter)
	})

	t.Run("the package filters only credit the scms using it", func(t *testing.T) {
		reset(t)

		// One pipeline bumps nginx in app and redis in lib, with one pull request each.
		targetID := func(key string) string {
			sum := sha256.Sum256([]byte(key))
			return hex.EncodeToString(sum[:])
		}
		report := nginxReport("bump", "app", "1.27.2", "1.27.3")
		report.Sources["redis"] = &result.Source{
			Result: result.SUCCESS, Information: "7.2.0", TransformedInformation: "7.2.0", Purl: "pkg:docker/library/redis",
		}
		report.Targets["lib"] = &result.Target{
			SourceID: "redis", Result: result.SUCCESS, Information: "7.0.0",
			Scm: result.SCM{URL: "https://example.com/lib.git", Branch: result.GitBranch{Source: "main", Working: "main", Target: "main"}},
		}
		report.Actions = map[string]*reports.Action{
			"app": {ID: "app", Link: "https://example.com/app/pull/1", Targets: []reports.ActionTarget{{ID: targetID("dockerfile")}}},
			"lib": {ID: "lib", Link: "https://example.com/lib/pull/1", Targets: []reports.ActionTarget{{ID: targetID("lib")}}},
		}
		_, err := InsertReport(ctx, report, Publisher{})
		require.NoError(t, err)

		rows, _, err := GetSCM(ctx, GetSCMParams{})
		require.NoError(t, err)
		require.Len(t, rows, 2)
		dataset, err := GetSCMSummary(GetSCMSummaryParams{Ctx: ctx, ScmRows: rows, MonitoringDurationDays: 1, Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		totals := map[string]int{}
		for url, branches := range dataset.Data {
			for _, data := range branches {
				totals[url] += data.TotalResult
			}
		}
		assert.Equal(t, 1, totals["https://example.com/app.git"])
		assert.Zero(t, totals["https://example.com/lib.git"], "lib does not use nginx")

		actions, _, _, err := SearchOpenActions(SearchOpenActionsParams{Ctx: ctx, Options: ReportSearchOptions{Days: 1}, Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		urls := []string{}
		for _, a := range actions {
			urls = append(urls, a.URL)
		}
		assert.Equal(t, []string{"https://example.com/app/pull/1"}, urls, "the lib pull request does not touch nginx")

		actions, _, _, err = SearchOpenActions(SearchOpenActionsParams{Ctx: ctx, Options: ReportSearchOptions{Days: 1}})
		require.NoError(t, err)
		assert.Len(t, actions, 2)
	})

	t.Run("several scms filter together", func(t *testing.T) {
		reset(t)

		for _, repository := range []string{"app1", "app2", "infra"} {
			_, err := InsertReport(ctx, nginxReport("bump-"+repository, repository, "1.27.3", "1.27.3"), Publisher{})
			require.NoError(t, err)
		}

		scmID := func(repository string) string {
			t.Helper()
			scms, _, err := GetSCM(ctx, GetSCMParams{URL: "https://example.com/" + repository + ".git", Branch: "main"})
			require.NoError(t, err)
			require.Len(t, scms, 1)
			return scms[0].ID.String()
		}
		app1, app2 := scmID("app1"), scmID("app2")

		usages, total, err := SearchInventoryUsages(ctx, SearchInventoryUsagesParams{
			Purl:   "pkg:docker/library/nginx",
			Role:   InventoryRoleInUse,
			ScmID:  app1,
			ScmIDs: []string{app2, app1},
		})
		require.NoError(t, err)
		require.Equal(t, 2, total, "scmid and scmids add up, without counting one twice")
		urls := []string{}
		for _, u := range usages {
			urls = append(urls, u.SCM.URL)
		}
		assert.ElementsMatch(t, []string{"https://example.com/app1.git", "https://example.com/app2.git"}, urls)

		packages, _, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{ScmIDs: []string{app1, app2}})
		require.NoError(t, err)
		require.Len(t, packages, 1)

		rows, total, err := SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{ScmIDs: []string{app1, app2}})
		require.NoError(t, err)
		assert.Equal(t, 2, total, "one row per scm asked for")
		assert.Len(t, rows, 2)

		reportsFound, total, err := SearchLatestReports(SearchLatestReportsParams{
			Ctx:     ctx,
			Latest:  true,
			ScmIDs:  []string{app1, app2},
			Options: ReportSearchOptions{Days: 1},
		})
		require.NoError(t, err)
		require.Equal(t, 2, total)
		ids := []string{}
		for _, r := range reportsFound {
			ids = append(ids, r.Report.ID)
		}
		assert.ElementsMatch(t, []string{"bump-app1", "bump-app2"}, ids)

		// A repository keeps every branch of it: a second branch of app1 joins.
		onV2 := nginxReport("bump-app1-v2", "app1", "1.27.3", "1.27.3")
		onV2.Targets["dockerfile"].Scm.Branch = result.GitBranch{Source: "v2", Working: "v2", Target: "v2"}
		_, err = InsertReport(ctx, onV2, Publisher{})
		require.NoError(t, err)
		app1URL := "https://example.com/app1.git"

		usages, total, err = SearchInventoryUsages(ctx, SearchInventoryUsagesParams{
			Purl:         "pkg:docker/library/nginx",
			Role:         InventoryRoleInUse,
			Repositories: []string{app1URL, " " + app1URL, "https://example.com/unknown.git"},
		})
		require.NoError(t, err)
		require.Equal(t, 2, total, "both branches of the repository")
		branches := []string{}
		for _, u := range usages {
			assert.Equal(t, app1URL, u.SCM.URL)
			branches = append(branches, u.SCM.Branch)
		}
		assert.ElementsMatch(t, []string{"main", "v2"}, branches)

		_, total, err = SearchInventoryUsages(ctx, SearchInventoryUsagesParams{
			Purl:         "pkg:docker/library/nginx",
			Role:         InventoryRoleInUse,
			ScmIDs:       []string{app2},
			Repositories: []string{app1URL},
		})
		require.NoError(t, err)
		assert.Equal(t, 3, total, "scm ids and repositories add up")

		rows, total, err = SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{Repositories: []string{app1URL}})
		require.NoError(t, err)
		assert.Equal(t, 2, total, "one row per branch of the repository")
		assert.Len(t, rows, 2)

		packages, _, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Repositories: []string{"https://example.com/unknown.git"}})
		require.NoError(t, err)
		assert.Empty(t, packages)

		_, total, err = SearchLatestReports(SearchLatestReportsParams{
			Ctx:          ctx,
			Latest:       true,
			Repositories: []string{app1URL},
			Options:      ReportSearchOptions{Days: 1},
		})
		require.NoError(t, err)
		assert.Equal(t, 2, total)

		_, total, err = SearchLatestReports(SearchLatestReportsParams{
			Ctx:          ctx,
			Latest:       true,
			ScmIDs:       []string{app2},
			Repositories: []string{app1URL},
			Options:      ReportSearchOptions{Days: 1},
		})
		require.NoError(t, err)
		assert.Equal(t, 3, total)

		_, total, err = SearchLatestReports(SearchLatestReportsParams{
			Ctx: ctx, Latest: true, ScmID: "none", Repositories: []string{app1URL}, Options: ReportSearchOptions{Days: 1},
		})
		require.NoError(t, err)
		assert.Equal(t, 2, total, "none adds the reports without any scm, here none, to the repository")

		manyRepositories := make([]string, MaxRepositories+1)
		for i := range manyRepositories {
			manyRepositories[i] = fmt.Sprintf("https://example.com/r%d.git", i)
		}
		_, _, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Repositories: manyRepositories})
		assert.ErrorIs(t, err, ErrInvalidParameter)

		scms, total, err := GetSCM(ctx, GetSCMParams{URLs: []string{app1URL}})
		require.NoError(t, err)
		assert.Equal(t, 2, total)
		assert.Len(t, scms, 2)

		// The scm search, under the reports summary, keeps what matches either list too.
		scms, total, err = GetSCM(ctx, GetSCMParams{IDs: []string{app2}, URLs: []string{app1URL}})
		require.NoError(t, err)
		assert.Equal(t, 3, total, "both branches of app1, and app2")
		assert.Len(t, scms, 3)

		scms, total, err = GetSCM(ctx, GetSCMParams{IDs: []string{app1, app2}})
		require.NoError(t, err)
		assert.Equal(t, 2, total)
		assert.Len(t, scms, 2)

		_, total, err = GetSCM(ctx, GetSCMParams{ID: app1, IDs: []string{app2}})
		require.NoError(t, err)
		assert.Equal(t, 2, total, "id and ids add up")

		tooMany := make([]string, MaxScmIDs+1)
		for i := range tooMany {
			tooMany[i] = uuid.NewString()
		}
		_, _, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{ScmIDs: tooMany})
		assert.ErrorIs(t, err, ErrInvalidParameter)
		_, _, err = SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/nginx", ScmIDs: []string{"not-a-uuid"}})
		assert.ErrorIs(t, err, ErrInvalidParameter)
		_, total, err = SearchLatestReports(SearchLatestReportsParams{
			Ctx: ctx, Latest: true, ScmIDs: []string{"none", app1}, Options: ReportSearchOptions{Days: 1},
		})
		require.NoError(t, err)
		assert.Equal(t, 1, total, "none combines with scm ids")
		_, _, err = GetSCM(ctx, GetSCMParams{IDs: tooMany})
		assert.ErrorIs(t, err, ErrInvalidParameter)

		// A usage whose scm got garbage collected meanwhile still tells its id.
		_, err = DB.Exec(ctx, "DELETE FROM scms WHERE id = $1", app2)
		require.NoError(t, err)
		usages, total, err = SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/nginx", Role: InventoryRoleInUse, ScmID: app2})
		require.NoError(t, err)
		require.Equal(t, 1, total)
		require.NotNil(t, usages[0].SCM, "a usage of a deleted scm is not one without scm")
		assert.Equal(t, app2, usages[0].SCM.ID.String())
		assert.Empty(t, usages[0].SCM.URL)
	})

	t.Run("none keeps the usages of pipelines running without scm", func(t *testing.T) {
		reset(t)

		for _, repository := range []string{"app1", "app2"} {
			_, err := InsertReport(ctx, nginxReport("bump-"+repository, repository, "1.27.3", "1.27.3"), Publisher{})
			require.NoError(t, err)
		}
		local := nginxReport("bump-local", "local", "1.25.0", "1.27.3")
		local.Targets["dockerfile"].Scm = result.SCM{}
		_, err := InsertReport(ctx, local, Publisher{})
		require.NoError(t, err)

		scms, _, err := GetSCM(ctx, GetSCMParams{URL: "https://example.com/app2.git", Branch: "main"})
		require.NoError(t, err)
		require.Len(t, scms, 1)
		app2 := scms[0].ID.String()
		app1URL := "https://example.com/app1.git"

		inUse := func(t *testing.T, params SearchInventoryUsagesParams) []string {
			t.Helper()
			params.Purl = "pkg:docker/library/nginx"
			params.Role = InventoryRoleInUse
			usages, total, err := SearchInventoryUsages(ctx, params)
			require.NoError(t, err)
			require.Equal(t, len(usages), total)
			urls := []string{}
			for _, u := range usages {
				if u.SCM == nil {
					urls = append(urls, "")
					continue
				}
				urls = append(urls, u.SCM.URL)
			}
			return urls
		}

		assert.Equal(t, []string{""}, inUse(t, SearchInventoryUsagesParams{ScmID: "none"}), "only the usage without scm")
		for _, alias := range []string{"null", "nil"} {
			assert.Equal(t, []string{""}, inUse(t, SearchInventoryUsagesParams{ScmIDs: []string{alias}}), alias)
		}
		assert.ElementsMatch(t, []string{"", app1URL},
			inUse(t, SearchInventoryUsagesParams{ScmIDs: []string{"none"}, Repositories: []string{app1URL}}),
			"none adds up with a repository")
		assert.ElementsMatch(t, []string{"", "https://example.com/app2.git"},
			inUse(t, SearchInventoryUsagesParams{ScmIDs: []string{"none", app2}}),
			"none adds up with an scm id")
		assert.ElementsMatch(t, []string{"", app1URL, "https://example.com/app2.git"},
			inUse(t, SearchInventoryUsagesParams{ScmIDs: []string{"none", app2}, Repositories: []string{app1URL}}),
			"none adds up with both, without counting one twice")

		packages, _, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{ScmIDs: []string{"none"}})
		require.NoError(t, err)
		versions := []string{}
		for _, p := range packages {
			versions = append(versions, p.Version)
		}
		assert.ElementsMatch(t, []string{"1.25.0", "1.27.3"}, versions, "what the pipeline without scm uses and found")

		_, total, err := SearchInventorySCMPackages(ctx, SearchInventorySCMPackagesParams{ScmIDs: []string{"none"}, Repositories: []string{app1URL}})
		require.NoError(t, err)
		assert.Equal(t, 2, total, "one row without scm, one for app1")

		_, _, err = SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/nginx", ScmIDs: []string{"none", "not-a-uuid"}})
		assert.ErrorIs(t, err, ErrInvalidParameter, "the other ids are still checked")
	})

	t.Run("publishing again only moves the dates forward", func(t *testing.T) {
		reset(t)

		firstID, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)

		before, _, err := SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		require.Len(t, before, 2)

		// Postgres timestamps have a microsecond resolution.
		time.Sleep(time.Millisecond)

		secondID, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)

		after, _, err := SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		require.Len(t, after, 2, "no duplicate usage")

		for _, u := range after {
			assert.Equal(t, secondID, u.LastReportID.String())
			assert.NotEqual(t, firstID, u.LastReportID.String())
		}
		for i := range before {
			assert.True(t, after[i].LastPipelineReportAt.After(before[i].LastPipelineReportAt))
			assert.Equal(t, before[i].CreatedAt, after[i].CreatedAt)
		}

		_, total, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		assert.Equal(t, 2, total, "1.27.2 in use and 1.27.3 available")
	})

	t.Run("filters", func(t *testing.T) {
		reset(t)

		_, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)

		packages, _, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Role: InventoryRoleInUse})
		require.NoError(t, err)
		require.Len(t, packages, 1)
		assert.Equal(t, "1.27.2", packages[0].Version)

		packages, _, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{PipelineID: "unknown"})
		require.NoError(t, err)
		assert.Empty(t, packages)

		for _, params := range []SearchInventoryPackagesParams{
			{Purl: "nginx"},
			{Version: "unknown"},
			{Role: "bogus"},
			{ScmID: "not-a-uuid"},
		} {
			_, _, err := SearchInventoryPackages(ctx, params)
			assert.ErrorIs(t, err, ErrInvalidParameter, "%+v", params)
		}

		reportsFound, total, err := SearchLatestReports(SearchLatestReportsParams{
			Ctx:     ctx,
			Latest:  true,
			Purl:    "pkg:docker/library/nginx",
			Version: "1.27.2",
		})
		require.NoError(t, err)
		require.Equal(t, 1, total)
		assert.Equal(t, "bump", reportsFound[0].Report.ID)

		_, total, err = SearchLatestReports(SearchLatestReportsParams{
			Ctx:     ctx,
			Latest:  true,
			Purl:    "pkg:docker/library/nginx",
			Version: "1.0.0",
		})
		require.NoError(t, err)
		assert.Zero(t, total)

		_, _, err = SearchLatestReports(SearchLatestReportsParams{Ctx: ctx, Version: "1.0.0"})
		assert.ErrorIs(t, err, ErrInvalidParameter, "a version filter requires a purl")

		// Through the history, the purl filter reads every report itself.
		_, total, err = SearchLatestReports(SearchLatestReportsParams{Ctx: ctx, Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		assert.Equal(t, 1, total)
		_, total, err = SearchLatestReports(SearchLatestReportsParams{Ctx: ctx, Purl: "pkg:docker/library/redis"})
		require.NoError(t, err)
		assert.Zero(t, total)
		_, _, err = SearchLatestReports(SearchLatestReportsParams{Ctx: ctx, Purl: "pkg:docker/library/nginx", Version: "1.27.2"})
		assert.ErrorIs(t, err, ErrInvalidParameter, "a version filter requires the latest reports")
	})

	t.Run("skip and delete", func(t *testing.T) {
		reset(t)

		_, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.3", "1.27.3"), Publisher{})
		require.NoError(t, err)

		packages, _, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{})
		require.NoError(t, err)
		require.Len(t, packages, 1)
		id := packages[0].ID.String()

		at := time.Now().UTC().Truncate(time.Microsecond)
		skipped, err := SetInventoryPackageSkipped(ctx, id, true, "CVE-2026-0001", "alice", at)
		require.NoError(t, err)
		assert.True(t, skipped.Skipped)
		assert.Equal(t, "CVE-2026-0001", skipped.SkippedReason)
		assert.Equal(t, "alice", skipped.SkippedBy)
		require.NotNil(t, skipped.SkippedAt)
		assert.True(t, at.Equal(*skipped.SkippedAt))

		yes := true
		packages, _, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Skipped: &yes})
		require.NoError(t, err)
		assert.Len(t, packages, 1)

		// A new report keeps the mark.
		_, err = InsertReport(ctx, nginxReport("bump", "app", "1.27.3", "1.27.3"), Publisher{})
		require.NoError(t, err)
		kept, err := GetInventoryPackage(ctx, id)
		require.NoError(t, err)
		assert.True(t, kept.Skipped)

		cleared, err := SetInventoryPackageSkipped(ctx, id, false, "ignored", "bob", at)
		require.NoError(t, err)
		assert.False(t, cleared.Skipped)
		assert.Empty(t, cleared.SkippedReason)
		assert.Empty(t, cleared.SkippedBy)
		assert.Nil(t, cleared.SkippedAt)

		_, err = SetInventoryPackageSkipped(ctx, uuid.NewString(), true, "", "", at)
		assert.ErrorIs(t, err, pgx.ErrNoRows)

		require.NoError(t, DeleteInventoryPackage(ctx, id))
		_, err = GetInventoryPackage(ctx, id)
		assert.ErrorIs(t, err, pgx.ErrNoRows)
		assert.ErrorIs(t, DeleteInventoryPackage(ctx, id), pgx.ErrNoRows)

		usages, _, err := SearchInventoryUsages(ctx, SearchInventoryUsagesParams{PackageID: id})
		require.NoError(t, err)
		assert.Empty(t, usages, "usages go along with their package")
	})

	inUseSCMs := func(t *testing.T, version string) []string {
		t.Helper()
		usages, _, err := SearchInventoryUsages(ctx, SearchInventoryUsagesParams{
			Purl:    "pkg:docker/library/nginx",
			Version: version,
			Role:    InventoryRoleInUse,
		})
		require.NoError(t, err)
		urls := []string{}
		for _, u := range usages {
			urls = append(urls, u.SCM.URL)
		}
		return urls
	}

	t.Run("a newer report supersedes what its pipeline found in the same scm", func(t *testing.T) {
		reset(t)

		// The same pipeline ID runs against two repositories, as a shared manifest does.
		publish := func(repository, inUse string) {
			_, err := InsertReport(ctx, nginxReport("bump", repository, inUse, "1.27.3"), Publisher{})
			require.NoError(t, err)
		}

		publish("other", "1.27.2")
		publish("app", "1.27.2")
		assert.ElementsMatch(t, []string{"https://example.com/other.git", "https://example.com/app.git"}, inUseSCMs(t, "1.27.2"))

		// The pull request of app got merged.
		publish("app", "1.27.3")
		assert.Equal(t, []string{"https://example.com/other.git"}, inUseSCMs(t, "1.27.2"))
		assert.Equal(t, []string{"https://example.com/app.git"}, inUseSCMs(t, "1.27.3"))

		// A failed target tells nothing about what is in use, so it keeps what was known.
		failed := nginxReport("bump", "app", "1.27.4", "1.27.4")
		failed.Targets["dockerfile"].Result = result.FAILURE
		_, err := InsertReport(ctx, failed, Publisher{})
		require.NoError(t, err)
		assert.Equal(t, []string{"https://example.com/app.git"}, inUseSCMs(t, "1.27.3"))
	})

	t.Run("a report is stored even when its inventory cannot be", func(t *testing.T) {
		reset(t)

		_, err := DB.Exec(ctx, "ALTER TABLE inventory_usages RENAME TO inventory_usages_unavailable")
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := DB.Exec(ctx, "ALTER TABLE inventory_usages_unavailable RENAME TO inventory_usages")
			require.NoError(t, err)
		})

		id, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)

		stored, err := SearchReport(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, "bump", stored.Pipeline.ID)

		count := 0
		require.NoError(t, DB.QueryRow(ctx, "SELECT count(*) FROM inventory_packages").Scan(&count))
		assert.Zero(t, count, "the inventory must be rolled back as a whole")
	})

	t.Run("deleting a report deletes the usages it was the last to find", func(t *testing.T) {
		reset(t)

		_, err := InsertReport(ctx, nginxReport("bump", "other", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)
		id, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)

		require.NoError(t, DeleteReport(ctx, id))

		assert.Equal(t, []string{"https://example.com/other.git"}, inUseSCMs(t, "1.27.2"))
	})

	t.Run("a leading v only means the same version for some purl types", func(t *testing.T) {
		reset(t)

		for _, purl := range []string{"pkg:golang/example.com/module", "pkg:docker/example/image"} {
			_, err := InsertReport(ctx, reports.Report{
				Name:   "Bump " + purl,
				ID:     purl,
				Result: result.SUCCESS,
				Sources: map[string]*result.Source{
					"source": {
						Result:                 result.SUCCESS,
						Information:            "v1.2.3",
						TransformedInformation: "v1.2.3",
						Purl:                   purl,
					},
				},
			}, Publisher{})
			require.NoError(t, err)
		}

		versionOf := func(t *testing.T, purl string) string {
			t.Helper()
			packages, _, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Purl: purl})
			require.NoError(t, err)
			require.Len(t, packages, 1)
			return packages[0].Version
		}
		assert.Equal(t, "1.2.3", versionOf(t, "pkg:golang/example.com/module"))
		assert.Equal(t, "v1.2.3", versionOf(t, "pkg:docker/example/image"))

		_, total, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Purl: "pkg:golang/example.com/module", Version: "v1.2.3"})
		require.NoError(t, err)
		assert.Equal(t, 1, total)

		_, total, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Purl: "pkg:docker/example/image", Version: "1.2.3"})
		require.NoError(t, err)
		assert.Zero(t, total, "1.2.3 is another docker tag")

		_, total, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Version: "v1.2.3"})
		require.NoError(t, err)
		assert.Equal(t, 2, total, "without purl, both spellings match")

		_, total, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Version: "1.2.3"})
		require.NoError(t, err)
		assert.Equal(t, 2, total, "without purl, both spellings match")
	})

	t.Run("a report arriving after a newer one does not bring back what it superseded", func(t *testing.T) {
		reset(t)

		older := nginxReport("bump", "app", "1.27.2", "1.27.3")
		_, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.3", "1.27.3"), Publisher{})
		require.NoError(t, err)

		// Insert the older report, then date it before the newer one, as a delayed
		// publication would.
		id, err := InsertReport(ctx, older, Publisher{})
		require.NoError(t, err)
		_, err = DB.Exec(ctx, "TRUNCATE inventory_usages, inventory_packages, inventory_package_vulnerabilities, inventory_package_scans")
		require.NoError(t, err)

		newer, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.3", "1.27.3"), Publisher{})
		require.NoError(t, err)
		var newerAt time.Time
		require.NoError(t, DB.QueryRow(ctx, "SELECT created_at FROM pipelineReports WHERE id = $1", newer).Scan(&newerAt))

		tx, err := DB.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		scms, _, err := GetSCM(ctx, GetSCMParams{URL: "https://example.com/app.git", Branch: "main"})
		require.NoError(t, err)
		require.Len(t, scms, 1)
		require.NoError(t, recordInventory(ctx, tx, uuid.MustParse(id), "bump", newerAt.Add(-time.Hour),
			collectInventory(older, map[string][]uuid.UUID{"dockerfile": {scms[0].ID}})))
		require.NoError(t, tx.Commit(ctx))

		assert.Empty(t, inUseSCMs(t, "1.27.2"), "the older report must not record what the newer one superseded")
		assert.Equal(t, []string{"https://example.com/app.git"}, inUseSCMs(t, "1.27.3"))
	})

	t.Run("a report arriving after a newer one which found nothing keeps what it found", func(t *testing.T) {
		reset(t)

		older := nginxReport("bump", "app", "1.27.2", "1.27.3")
		id, err := InsertReport(ctx, older, Publisher{})
		require.NoError(t, err)
		_, err = DB.Exec(ctx, "TRUNCATE inventory_usages, inventory_packages, inventory_package_vulnerabilities, inventory_package_scans")
		require.NoError(t, err)

		// The newer report failed to read what is in use: it tells nothing about it.
		failed := nginxReport("bump", "app", "", "1.27.3")
		failed.Targets["dockerfile"].Result = result.FAILURE
		newer, err := InsertReport(ctx, failed, Publisher{})
		require.NoError(t, err)
		var newerAt time.Time
		require.NoError(t, DB.QueryRow(ctx, "SELECT created_at FROM pipelineReports WHERE id = $1", newer).Scan(&newerAt))

		tx, err := DB.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		scms, _, err := GetSCM(ctx, GetSCMParams{URL: "https://example.com/app.git", Branch: "main"})
		require.NoError(t, err)
		require.Len(t, scms, 1)
		require.NoError(t, recordInventory(ctx, tx, uuid.MustParse(id), "bump", newerAt.Add(-time.Hour),
			collectInventory(older, map[string][]uuid.UUID{"dockerfile": {scms[0].ID}})))
		require.NoError(t, tx.Commit(ctx))

		assert.Equal(t, []string{"https://example.com/app.git"}, inUseSCMs(t, "1.27.2"),
			"the version in use the older report found is the last one known")
	})

	t.Run("a target failing in an scm keeps what was in use there", func(t *testing.T) {
		reset(t)

		// A Dockerfile and a compose file of the same repository use nginx.
		twoTargets := func(dockerfile, compose string) reports.Report {
			r := nginxReport("bump", "app", dockerfile, "1.27.3")
			c := *r.Targets["dockerfile"]
			c.Information = compose
			r.Targets["compose"] = &c
			return r
		}

		_, err := InsertReport(ctx, twoTargets("1.27.2", "1.27.2"), Publisher{})
		require.NoError(t, err)

		next := twoTargets("1.27.3", "1.27.2")
		next.Targets["compose"].Result = result.FAILURE
		_, err = InsertReport(ctx, next, Publisher{})
		require.NoError(t, err)

		assert.Equal(t, []string{"https://example.com/app.git"}, inUseSCMs(t, "1.27.2"))
		assert.Equal(t, []string{"https://example.com/app.git"}, inUseSCMs(t, "1.27.3"))
	})

	t.Run("filtering reports on a package keeps the scms which use it", func(t *testing.T) {
		reset(t)

		// The same pipeline ID runs against a repository using nginx, and one which does not.
		_, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)
		without := nginxReport("bump", "other", "", "")
		without.Sources["nginx"].Purl = ""
		otherID, err := InsertReport(ctx, without, Publisher{})
		require.NoError(t, err)

		found, total, err := SearchLatestReports(SearchLatestReportsParams{Ctx: ctx, Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		require.Equal(t, 1, total)
		assert.NotEqual(t, otherID, found[0].ID)
	})

	t.Run("deleting the last report finding a package deletes the package", func(t *testing.T) {
		reset(t)

		_, err := InsertReport(ctx, nginxReport("other", "other", "1.27.3", "1.27.3"), Publisher{})
		require.NoError(t, err)
		usages, _, err := SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/nginx", PipelineID: "other"})
		require.NoError(t, err)
		require.NotEmpty(t, usages)
		otherAt := usages[0].LastPipelineReportAt

		time.Sleep(time.Millisecond)
		id, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)

		packages, _, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Version: "1.27.3"})
		require.NoError(t, err)
		require.Len(t, packages, 1)
		require.True(t, packages[0].LastPipelineReportAt.After(otherAt))

		require.NoError(t, DeleteReport(ctx, id))

		packages, _, err = SearchInventoryPackages(ctx, SearchInventoryPackagesParams{})
		require.NoError(t, err)
		require.Len(t, packages, 1, "1.27.2 was only found by the deleted report")
		assert.Equal(t, "1.27.3", packages[0].Version)
		assert.Equal(t, otherAt, packages[0].LastPipelineReportAt, "1.27.3 is dated from the report left")
	})

	t.Run("the inventory of a report deleted before it is recorded is left out", func(t *testing.T) {
		reset(t)

		report := nginxReport("bump", "app", "1.27.2", "1.27.3")
		id, err := InsertReport(ctx, report, Publisher{})
		require.NoError(t, err)
		scms, _, err := GetSCM(ctx, GetSCMParams{URL: "https://example.com/app.git", Branch: "main"})
		require.NoError(t, err)
		require.Len(t, scms, 1)
		require.NoError(t, DeleteReport(ctx, id))
		require.Empty(t, inUseSCMs(t, "1.27.2"))

		// The inventory of the report gets recorded after its deletion.
		require.NoError(t, recordReportInventory(ctx, uuid.MustParse(id), "bump", time.Now().UTC(),
			collectInventory(report, map[string][]uuid.UUID{"dockerfile": {scms[0].ID}})))

		assert.Empty(t, inUseSCMs(t, "1.27.2"))
		packages, _, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{})
		require.NoError(t, err)
		assert.Empty(t, packages)
	})

	t.Run("a pipeline no longer following a package stops using it", func(t *testing.T) {
		reset(t)

		_, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)
		require.NotEmpty(t, inUseSCMs(t, "1.27.2"))

		// The nginx source got removed from the manifest, the pipeline now follows redis.
		next := nginxReport("bump", "app", "7.0.0", "7.0.1")
		next.Sources["nginx"].Purl = "pkg:docker/library/redis"
		_, err = InsertReport(ctx, next, Publisher{})
		require.NoError(t, err)

		usages, _, err := SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		assert.Empty(t, usages)

		_, total, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		assert.Zero(t, total, "packages left without usage go along with them")

		// A report published by an Updatecli version which does not report purls changes
		// nothing.
		noPurl := nginxReport("bump", "app", "7.0.0", "7.0.1")
		noPurl.Sources["nginx"].Purl = ""
		_, err = InsertReport(ctx, noPurl, Publisher{})
		require.NoError(t, err)
		usages, _, err = SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/redis"})
		require.NoError(t, err)
		assert.Len(t, usages, 2)

		// A report without any source, such as a pipeline failing early, changes nothing.
		_, err = InsertReport(ctx, reports.Report{Name: "bump", ID: "bump", Result: result.FAILURE}, Publisher{})
		require.NoError(t, err)
		usages, _, err = SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/redis"})
		require.NoError(t, err)
		assert.Len(t, usages, 2)

		// A source failing before Updatecli inferred its purl may still follow redis, so
		// another source following a new package keeps redis.
		failing := nginxReport("bump", "app", "16.0", "16.1")
		failing.Sources["nginx"].Purl = "pkg:docker/library/postgres"
		failing.Sources["redis"] = &result.Source{Result: result.FAILURE}
		_, err = InsertReport(ctx, failing, Publisher{})
		require.NoError(t, err)
		usages, _, err = SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/redis"})
		require.NoError(t, err)
		assert.Len(t, usages, 2, "a failed source without purl prunes nothing")

		// Once that source succeeds without a purl, it follows no package.
		failing.Sources["redis"].Result = result.SUCCESS
		_, err = InsertReport(ctx, failing, Publisher{})
		require.NoError(t, err)
		usages, _, err = SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/redis"})
		require.NoError(t, err)
		assert.Empty(t, usages)
	})

	t.Run("deleting a report leaves a package found since alone", func(t *testing.T) {
		reset(t)

		id, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)

		// As if a report published while the deletion runs found 1.27.2 again: the
		// deletion reads the usages from before it.
		_, err = DB.Exec(ctx, "UPDATE inventory_packages SET last_pipeline_report_at = now() + interval '1 hour' WHERE version = '1.27.2'")
		require.NoError(t, err)

		require.NoError(t, DeleteReport(ctx, id))

		_, total, err := SearchInventoryPackages(ctx, SearchInventoryPackagesParams{Version: "1.27.2"})
		require.NoError(t, err)
		assert.Equal(t, 1, total)
	})

	t.Run("filtering reports on a package", func(t *testing.T) {
		reset(t)

		// The nginx source only feeds a condition, the target follows another source.
		report := nginxReport("bump", "app", "7.0.0", "7.0.1")
		report.Sources["redis"] = report.Sources["nginx"]
		report.Sources["nginx"] = &result.Source{
			Result:                 result.SUCCESS,
			Information:            "1.27.3",
			TransformedInformation: "1.27.3",
			Purl:                   "pkg:docker/library/nginx",
		}
		report.Sources["redis"].Purl = "pkg:docker/library/redis"
		report.Targets["dockerfile"].SourceID = "redis"
		_, err := InsertReport(ctx, report, Publisher{})
		require.NoError(t, err)

		_, total, err := SearchLatestReports(SearchLatestReportsParams{Ctx: ctx, Latest: true, Purl: "pkg:docker/library/nginx"})
		require.NoError(t, err)
		assert.Equal(t, 1, total, "a source feeding no target matches the reports of its pipeline")

		// The pipeline now fails before running its targets: the package filter applies to
		// that latest report, like the result filter.
		_, err = InsertReport(ctx, reports.Report{Name: "bump", ID: "bump", Result: result.FAILURE}, Publisher{})
		require.NoError(t, err)

		found, total, err := SearchLatestReports(SearchLatestReportsParams{
			Ctx: ctx, Latest: true, Purl: "pkg:docker/library/redis", Results: []string{result.SUCCESS},
		})
		require.NoError(t, err)
		assert.Zero(t, total, "the pipeline is failing now: %+v", found)

		_, total, err = SearchLatestReports(SearchLatestReportsParams{Ctx: ctx, Latest: true, Purl: "pkg:docker/library/redis"})
		require.NoError(t, err)
		assert.Equal(t, 1, total)
	})

	t.Run("the time range applies to the usages matching the other filters", func(t *testing.T) {
		reset(t)

		_, err := InsertReport(ctx, nginxReport("old", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)
		_, err = DB.Exec(ctx, "UPDATE inventory_usages SET last_pipeline_report_at = last_pipeline_report_at - interval '30 days'")
		require.NoError(t, err)
		_, err = InsertReport(ctx, nginxReport("new", "app", "1.27.2", "1.27.3"), Publisher{})
		require.NoError(t, err)

		layout := "2006-01-02 15:04:05Z07:00"
		now := time.Now().UTC()
		lastDay := SearchInventoryPackagesParams{
			StartTime: now.Add(-24 * time.Hour).Format(layout),
			EndTime:   now.Add(time.Hour).Format(layout),
		}

		params := lastDay
		params.PipelineID = "old"
		_, total, err := SearchInventoryPackages(ctx, params)
		require.NoError(t, err)
		assert.Zero(t, total, "the old pipeline did not find anything within the last day")

		params.PipelineID = "new"
		_, total, err = SearchInventoryPackages(ctx, params)
		require.NoError(t, err)
		assert.Equal(t, 2, total)
	})

	t.Run("a report arriving late does not bring back what a newer one stopped following", func(t *testing.T) {
		reset(t)

		older := nginxReport("bump", "app", "1.27.2", "1.27.3")
		olderID, err := InsertReport(ctx, older, Publisher{})
		require.NoError(t, err)
		var olderAt time.Time
		require.NoError(t, DB.QueryRow(ctx, "SELECT created_at FROM pipelineReports WHERE id = $1", olderID).Scan(&olderAt))

		// The newer report no longer follows nginx, its usages are gone.
		newer := nginxReport("bump", "app", "7.0.0", "7.0.1")
		newer.Sources["nginx"].Purl = "pkg:docker/library/redis"
		_, err = InsertReport(ctx, newer, Publisher{})
		require.NoError(t, err)
		require.Empty(t, inUseSCMs(t, "1.27.2"))

		// The older report gets recorded again, as a delayed publication would.
		scms, _, err := GetSCM(ctx, GetSCMParams{URL: "https://example.com/app.git", Branch: "main"})
		require.NoError(t, err)
		require.Len(t, scms, 1)
		tx, err := DB.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		require.NoError(t, recordInventory(ctx, tx, uuid.MustParse(olderID), "bump", olderAt,
			collectInventory(older, map[string][]uuid.UUID{"dockerfile": {scms[0].ID}})))
		require.NoError(t, tx.Commit(ctx))

		assert.Empty(t, inUseSCMs(t, "1.27.2"))
	})

	t.Run("a target resolving to an scm supersedes what was found without scm", func(t *testing.T) {
		// usageSCMs lists, per role, the scm url of every usage of nginx by the pipeline
		// "bump", "" for one without scm.
		usageSCMs := func(t *testing.T, role string) []string {
			t.Helper()
			usages, _, err := SearchInventoryUsages(ctx, SearchInventoryUsagesParams{Purl: "pkg:docker/library/nginx", Role: role, PipelineID: "bump"})
			require.NoError(t, err)
			urls := []string{}
			for _, u := range usages {
				if u.SCM == nil {
					urls = append(urls, "")
					continue
				}
				urls = append(urls, u.SCM.URL)
			}
			return urls
		}
		withoutSCM := func(inUse string) reports.Report {
			r := nginxReport("bump", "app", inUse, "1.27.3")
			r.Targets["dockerfile"].Scm = result.SCM{}
			return r
		}
		publish := func(t *testing.T, r reports.Report) {
			t.Helper()
			_, err := InsertReport(ctx, r, Publisher{})
			require.NoError(t, err)
		}
		app := "https://example.com/app.git"

		t.Run("stale usage without scm is pruned", func(t *testing.T) {
			reset(t)

			publish(t, withoutSCM("1.27.2"))
			require.Equal(t, []string{""}, usageSCMs(t, InventoryRoleInUse))

			publish(t, nginxReport("bump", "app", "1.27.2", "1.27.3"))
			assert.Equal(t, []string{app}, usageSCMs(t, InventoryRoleInUse))
			assert.Equal(t, []string{app}, usageSCMs(t, InventoryRoleAvailable))
		})

		t.Run("a target still without scm keeps its usage", func(t *testing.T) {
			reset(t)

			both := nginxReport("bump", "app", "1.27.2", "1.27.3")
			local := *both.Targets["dockerfile"]
			local.Scm = result.SCM{}
			local.Information = "1.25.0"
			both.Targets["local"] = &local

			publish(t, both)
			publish(t, both)
			assert.ElementsMatch(t, []string{"", app}, usageSCMs(t, InventoryRoleInUse))
		})

		t.Run("a failed target keeps the usage without scm", func(t *testing.T) {
			reset(t)

			publish(t, withoutSCM("1.27.2"))
			failed := nginxReport("bump", "app", "1.27.2", "1.27.3")
			failed.Targets["dockerfile"].Result = result.FAILURE
			publish(t, failed)
			assert.Equal(t, []string{""}, usageSCMs(t, InventoryRoleInUse), "the failed report told nothing about what is in use")
		})

		t.Run("an older report without scm arriving late does not come back", func(t *testing.T) {
			reset(t)

			newerID, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.2", "1.27.3"), Publisher{})
			require.NoError(t, err)
			var newerAt time.Time
			require.NoError(t, DB.QueryRow(ctx, "SELECT created_at FROM pipelineReports WHERE id = $1", newerID).Scan(&newerAt))

			// Only a stored report gets its inventory recorded.
			olderID, err := InsertReport(ctx, nginxReport("unrelated", "unrelated", "9.9.0", "9.9.1"), Publisher{})
			require.NoError(t, err)
			tx, err := DB.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			require.NoError(t, recordInventory(ctx, tx, uuid.MustParse(olderID), "bump", newerAt.Add(-time.Hour),
				collectInventory(withoutSCM("1.25.0"), map[string][]uuid.UUID{})))
			require.NoError(t, tx.Commit(ctx))

			assert.Equal(t, []string{app}, usageSCMs(t, InventoryRoleInUse))
		})
	})

	t.Run("a newer report only supersedes the scms it covers", func(t *testing.T) {
		reset(t)

		// The newer report covers app only.
		newerID, err := InsertReport(ctx, nginxReport("bump", "app", "1.27.3", "1.27.3"), Publisher{})
		require.NoError(t, err)
		var newerAt time.Time
		require.NoError(t, DB.QueryRow(ctx, "SELECT created_at FROM pipelineReports WHERE id = $1", newerID).Scan(&newerAt))

		appSCMs, _, err := GetSCM(ctx, GetSCMParams{URL: "https://example.com/app.git", Branch: "main"})
		require.NoError(t, err)
		require.Len(t, appSCMs, 1)
		infraID, err := InsertSCM(ctx, "https://example.com/infra.git", "main")
		require.NoError(t, err)

		// An older report, covering app and infra, gets recorded afterwards.
		older := nginxReport("bump", "app", "1.27.2", "1.27.3")
		infra := *older.Targets["dockerfile"]
		older.Targets["infra"] = &infra
		// Only a stored report gets its inventory recorded.
		olderID, err := InsertReport(ctx, nginxReport("unrelated", "unrelated", "9.9.0", "9.9.1"), Publisher{})
		require.NoError(t, err)
		tx, err := DB.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		require.NoError(t, recordInventory(ctx, tx, uuid.MustParse(olderID), "bump", newerAt.Add(-time.Hour),
			collectInventory(older, map[string][]uuid.UUID{
				"dockerfile": {appSCMs[0].ID},
				"infra":      {uuid.MustParse(infraID)},
			})))
		require.NoError(t, tx.Commit(ctx))

		assert.Equal(t, []string{"https://example.com/infra.git"}, inUseSCMs(t, "1.27.2"), "nothing newer covers infra")
		assert.Equal(t, []string{"https://example.com/app.git"}, inUseSCMs(t, "1.27.3"))
	})
}
