package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/test"
	"github.com/updatecli/updatecli/pkg/core/reports"
	"github.com/updatecli/updatecli/pkg/core/result"
)

func TestInventoryEndpoints(t *testing.T) {
	ctx := context.Background()

	postgresContainer, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)

	dbURL, err := postgresContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	require.NoError(t, database.Connect(ctx, database.Options{URI: dbURL}))
	require.NoError(t, database.RunMigrationUp(ctx))

	// Three repositories run nginx 1.27.3, one of them is still at 1.27.2 in another
	// pipeline.
	publish := func(pipelineID, repository, inUse string) {
		_, err := database.InsertReport(ctx, reports.Report{
			Name:   "Bump nginx in " + repository,
			ID:     pipelineID,
			Result: result.SUCCESS,
			Sources: map[string]*result.Source{
				"nginx": {
					Result:                 result.SUCCESS,
					TransformedInformation: "1.27.3",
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
		}, database.Publisher{})
		require.NoError(t, err)
	}

	publish("app1", "app1", "1.27.3")
	publish("app2", "app2", "1.27.3")
	publish("infra", "infra", "1.27.3")
	publish("legacy", "infra", "1.27.2")

	viewer := actionAckTestServer(t, Principal{Subject: "user-viewer", Name: "Pat", Permission: PermissionViewer})
	admin := actionAckTestServer(t, Principal{Subject: "user-admin", Permission: PermissionAdmin})
	api := viewer.URL + APIPrefix + "/inventory"

	var nginxID string

	t.Run("lists the package versions", func(t *testing.T) {
		status, body := doJSON(t, http.MethodGet, api+"/packages?purl=pkg:docker/library/nginx&version=1.27.3", "", nil)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, float64(1), body["total_count"])

		packages := body["packages"].([]any)
		require.Len(t, packages, 1)
		pkg := packages[0].(map[string]any)
		assert.Equal(t, "1.27.3", pkg["version"])
		assert.Equal(t, float64(3), pkg["scm_count"])
		nginxID = pkg["id"].(string)

		status, body = doJSON(t, http.MethodGet, api+"/packages", "", nil)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, float64(2), body["total_count"])

		status, _ = doJSON(t, http.MethodGet, api+"/packages?skipped=maybe", "", nil)
		assert.Equal(t, http.StatusBadRequest, status)

		status, _ = doJSON(t, http.MethodGet, api+"/packages?purl=nginx", "", nil)
		assert.Equal(t, http.StatusBadRequest, status)
	})

	t.Run("searches the package versions", func(t *testing.T) {
		status, body := doJSON(t, http.MethodPost, api+"/packages/search", "", map[string]any{
			"purl":        "pkg:docker/library/nginx",
			"pipeline_id": "legacy",
			"role":        "in_use",
		})
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, float64(1), body["total_count"])
		assert.Equal(t, "1.27.2", body["packages"].([]any)[0].(map[string]any)["version"])

		status, _ = doJSON(t, http.MethodPost, api+"/packages/search", "", map[string]any{"role": "bogus"})
		assert.Equal(t, http.StatusBadRequest, status)

		status, _ = doJSON(t, http.MethodPost, api+"/packages/search", "", map[string]any{"limit": 100000})
		assert.Equal(t, http.StatusBadRequest, status)
	})

	t.Run("lists the packages by scm", func(t *testing.T) {
		status, body := doJSON(t, http.MethodPost, api+"/scms/search", "", map[string]any{
			"purl":     "pkg:docker/library/nginx",
			"outdated": true,
		})
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, float64(1), body["total_count"], "infra runs 1.27.2 next to 1.27.3")
		row := body["scm_packages"].([]any)[0].(map[string]any)
		assert.Equal(t, "https://example.com/infra.git", row["scm"].(map[string]any)["URL"])
		assert.Len(t, row["in_use"], 2)
		assert.Len(t, row["available"], 1)

		status, _ = doJSON(t, http.MethodPost, api+"/scms/search", "", map[string]any{"start_time": "yesterday"})
		assert.Equal(t, http.StatusBadRequest, status)

		status, body = doJSON(t, http.MethodPost, api+"/scms/search", "", map[string]any{"types": []string{"golang"}})
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, float64(0), body["total_count"])

		status, body = doJSON(t, http.MethodPost, api+"/purls/search", "", map[string]any{"purl": "pkg:docker/library/nginx"})
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, float64(1), body["total_count"])
		pkg := body["purls"].([]any)[0].(map[string]any)
		assert.Equal(t, float64(3), pkg["scm_count"])
		assert.Equal(t, float64(1), pkg["outdated_count"])
		assert.Len(t, pkg["scm_packages"], 3)

		status, _ = doJSON(t, http.MethodPost, api+"/purls/search", "", map[string]any{"scm_limit": -1})
		assert.Equal(t, http.StatusBadRequest, status)

		status, body = doJSON(t, http.MethodGet, api+"/types", "", nil)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, []any{map[string]any{"type": "docker", "package_count": float64(1)}}, body["types"])
	})

	t.Run("tells which scms use a package version", func(t *testing.T) {
		status, body := doJSON(t, http.MethodPost, api+"/usages/search", "", map[string]any{
			"purl":    "pkg:docker/library/nginx",
			"version": "1.27.3",
			"role":    "in_use",
		})
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, float64(3), body["total_count"])

		urls := []string{}
		for _, u := range body["usages"].([]any) {
			usage := u.(map[string]any)
			urls = append(urls, usage["scm"].(map[string]any)["URL"].(string))
			assert.NotEmpty(t, usage["last_pipeline_report_at"])
		}
		assert.ElementsMatch(t, []string{
			"https://example.com/app1.git",
			"https://example.com/app2.git",
			"https://example.com/infra.git",
		}, urls)

		status, _ = doJSON(t, http.MethodPost, api+"/usages/search", "", map[string]any{})
		assert.Equal(t, http.StatusBadRequest, status, "purl is required")
	})

	t.Run("returns a package version grouped by scm", func(t *testing.T) {
		require.NotEmpty(t, nginxID)

		status, body := doJSON(t, http.MethodGet, api+"/packages/"+nginxID, "", nil)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, nginxID, body["package"].(map[string]any)["id"])
		// app1 and app2 each have an available and an in use usage. infra has both for its
		// infra pipeline, and its legacy pipeline found 1.27.3 available too.
		scms := body["scms"].([]any)
		require.Len(t, scms, 3)
		usagesPerSCM := map[string]int{}
		for _, s := range scms {
			group := s.(map[string]any)
			usagesPerSCM[group["scm"].(map[string]any)["URL"].(string)] = len(group["usages"].([]any))
		}
		assert.Equal(t, map[string]int{
			"https://example.com/app1.git":  2,
			"https://example.com/app2.git":  2,
			"https://example.com/infra.git": 3,
		}, usagesPerSCM)

		status, _ = doJSON(t, http.MethodGet, api+"/packages/00000000-0000-0000-0000-000000000000", "", nil)
		assert.Equal(t, http.StatusNotFound, status)

		status, _ = doJSON(t, http.MethodGet, api+"/packages/not-a-uuid", "", nil)
		assert.Equal(t, http.StatusBadRequest, status)
	})

	t.Run("filters the pipelines on a package version", func(t *testing.T) {
		status, body := doJSON(t, http.MethodPost, viewer.URL+APIPrefix+"/pipeline/reports/search", "", map[string]any{
			"latest":  true,
			"purl":    "pkg:docker/library/nginx",
			"version": "1.27.2",
		})
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, float64(1), body["total_count"])
	})

	t.Run("a viewer skips a package version under their name", func(t *testing.T) {
		status, _ := doJSON(t, http.MethodPatch, api+"/packages/"+nginxID, "", map[string]any{"skipped": true})
		assert.Equal(t, http.StatusUnauthorized, status)

		status, body := doJSON(t, http.MethodPatch, api+"/packages/"+nginxID, "session", map[string]any{
			"skipped": true,
			"reason":  "CVE-2026-0001",
		})
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, true, body["skipped"])
		assert.Equal(t, "Pat", body["skipped_by"])
		assert.Equal(t, "CVE-2026-0001", body["skipped_reason"])

		status, body = doJSON(t, http.MethodPost, api+"/packages/search", "", map[string]any{"skipped": true})
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, float64(1), body["total_count"])

		status, body = doJSON(t, http.MethodPatch, api+"/packages/"+nginxID, "session", map[string]any{"skipped": false})
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, false, body["skipped"])
		assert.Nil(t, body["skipped_by"])

		status, _ = doJSON(t, http.MethodPatch, api+"/packages/"+nginxID, "session", map[string]any{})
		assert.Equal(t, http.StatusBadRequest, status, "skipped is required")

		status, _ = doJSON(t, http.MethodPatch, api+"/packages/00000000-0000-0000-0000-000000000000", "session", map[string]any{"skipped": true})
		assert.Equal(t, http.StatusNotFound, status)
	})

	t.Run("only an administrator deletes a package version", func(t *testing.T) {
		status, _ := doJSON(t, http.MethodDelete, api+"/packages/"+nginxID, "session", nil)
		assert.Equal(t, http.StatusForbidden, status)

		status, _ = doJSON(t, http.MethodDelete, admin.URL+APIPrefix+"/inventory/packages/"+nginxID, "session", nil)
		require.Equal(t, http.StatusNoContent, status)

		status, _ = doJSON(t, http.MethodGet, api+"/packages/"+nginxID, "", nil)
		assert.Equal(t, http.StatusNotFound, status)

		status, _ = doJSON(t, http.MethodDelete, admin.URL+APIPrefix+"/inventory/packages/"+nginxID, "session", nil)
		assert.Equal(t, http.StatusNotFound, status)
	})
}
