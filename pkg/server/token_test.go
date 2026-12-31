package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification"
	"github.com/updatecli/udash/test"
	"github.com/updatecli/updatecli/pkg/core/reports"
	"github.com/updatecli/updatecli/pkg/core/result"
)

// fakeIdentityAuth stands in for the identity provider middleware, so the token
// endpoints can be tested without a live Zitadel.
func fakeIdentityAuth(principal Principal) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader("Authorization") == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{errMessageType: ErrUnauthenticated})
			return
		}
		setPrincipal(c, principal)
		c.Next()
	}
}

// tokenTestServer serves the API of a private instance behind a stubbed identity.
func tokenTestServer(t *testing.T, identity Principal) *httptest.Server {
	t.Helper()
	return tokenTestServerWithResolver(t, identity, snapshotResolver{})
}

// fixedResolver reports the same permission for everybody, standing in for an
// identity provider which changed someone's roles after their token was created.
type fixedResolver Permission

func (f fixedResolver) Resolve(context.Context, string, Permission) (Permission, error) {
	return Permission(f), nil
}

// tokenTestServerWithResolver is tokenTestServer with a chosen role resolver.
func tokenTestServerWithResolver(t *testing.T, identity Principal, resolver RoleResolver) *httptest.Server {
	t.Helper()

	gin.SetMode(gin.TestMode)
	r := gin.New()

	auth := udashTokenAuth(resolver, fakeIdentityAuth(identity))
	registerAPIRoutes(r.Group(APIPrefix), auth, VisibilityPrivate, notification.Options{})

	server := httptest.NewServer(r)
	t.Cleanup(server.Close)

	return server
}

func doJSON(t *testing.T, method, url, bearer string, body any) (int, map[string]any) {
	t.Helper()

	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(encoded)
	}

	req, err := http.NewRequest(method, url, reader)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	decoded := map[string]any{}
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	if len(raw) > 0 && raw[0] == '{' {
		require.NoError(t, json.Unmarshal(raw, &decoded))
	}

	return resp.StatusCode, decoded
}

func TestAPITokens(t *testing.T) {
	ctx := context.Background()

	postgresContainer, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)

	dbURL, err := postgresContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	require.NoError(t, database.Connect(ctx, database.Options{URI: dbURL}))
	require.NoError(t, database.RunMigrationUp(ctx))

	publisher := Principal{Subject: "user-publisher", Name: "Pat", Permission: PermissionPublisher}

	t.Run("lifecycle", func(t *testing.T) {
		srv := tokenTestServer(t, publisher)

		status, created := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", "session", map[string]any{
			"name": "ci",
		})
		require.Equal(t, http.StatusCreated, status)

		token, _ := created["token"].(string)
		require.NotEmpty(t, token)
		assert.True(t, len(token) > len(APITokenPrefix), "the token must carry the prefix and some entropy")
		assert.Contains(t, token, APITokenPrefix)
		assert.Nil(t, created["expires_at"], "a token created without an expiry never expires")

		// The token authenticates on its own, with no identity provider involved.
		status, who := doJSON(t, http.MethodGet, srv.URL+"/api/v1beta1/whoami", token, nil)
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, "user-publisher", who["subject"])
		assert.Equal(t, "ci", who["tokenName"])

		// And it may publish.
		status, _ = doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/pipeline/reports", token, map[string]any{
			"Name": "ci: bump something", "ID": "abc", "PipelineID": "p",
		})
		assert.Equal(t, http.StatusCreated, status)

		id, _ := created["id"].(string)
		require.NotEmpty(t, id)

		status, _ = doJSON(t, http.MethodDelete, srv.URL+"/api/v1beta1/tokens/"+id, "session", nil)
		require.Equal(t, http.StatusOK, status)

		// Once revoked it stops working.
		status, _ = doJSON(t, http.MethodGet, srv.URL+"/api/v1beta1/whoami", token, nil)
		assert.Equal(t, http.StatusUnauthorized, status)
	})

	t.Run("a token cannot mint another token", func(t *testing.T) {
		srv := tokenTestServer(t, publisher)

		status, created := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", "session", map[string]any{"name": "ci"})
		require.Equal(t, http.StatusCreated, status)
		token := created["token"].(string)

		// Otherwise a leaked token could issue fresh ones and outlive its revocation.
		status, _ = doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", token, map[string]any{"name": "sneaky"})
		assert.Equal(t, http.StatusForbidden, status)
	})

	t.Run("a viewer cannot create a token", func(t *testing.T) {
		srv := tokenTestServer(t, Principal{Subject: "user-viewer", Permission: PermissionViewer})

		// This is what stops everybody who can sign in from minting a publishing token.
		status, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", "session", map[string]any{"name": "nope"})
		assert.Equal(t, http.StatusForbidden, status)
	})

	t.Run("a token cannot be granted more than its creator", func(t *testing.T) {
		srv := tokenTestServer(t, Principal{Subject: "user-viewer-2", Permission: PermissionViewer})

		status, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", "session", map[string]any{
			"name":   "escalate",
			"scopes": []string{ScopeReportsWrite},
		})
		assert.Equal(t, http.StatusForbidden, status)
	})

	t.Run("a read only token cannot publish", func(t *testing.T) {
		srv := tokenTestServer(t, publisher)

		status, created := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", "session", map[string]any{
			"name":   "read-only",
			"scopes": []string{ScopeReportsRead},
		})
		require.Equal(t, http.StatusCreated, status)
		token := created["token"].(string)

		status, _ = doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/pipeline/reports", token, map[string]any{
			"Name": "nope", "ID": "def", "PipelineID": "p",
		})
		assert.Equal(t, http.StatusForbidden, status)
	})

	t.Run("an expired token is rejected", func(t *testing.T) {
		expired := time.Now().Add(-time.Hour)
		token, hash, err := generateAPIToken()
		require.NoError(t, err)

		_, err = database.InsertAPIToken(ctx, "expired", "user-publisher",
			string(PermissionPublisher), []string{ScopeReportsWrite}, hash, &expired)
		require.NoError(t, err)

		srv := tokenTestServer(t, publisher)
		status, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1beta1/whoami", token, nil)
		assert.Equal(t, http.StatusUnauthorized, status)
	})

	t.Run("an unknown token is rejected", func(t *testing.T) {
		srv := tokenTestServer(t, publisher)

		status, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1beta1/whoami", APITokenPrefix+"nonexistent", nil)
		assert.Equal(t, http.StatusUnauthorized, status)
	})

	t.Run("one identity cannot revoke another's token", func(t *testing.T) {
		owner := tokenTestServer(t, publisher)

		status, created := doJSON(t, http.MethodPost, owner.URL+"/api/v1beta1/tokens", "session", map[string]any{"name": "mine"})
		require.Equal(t, http.StatusCreated, status)
		id := created["id"].(string)

		other := tokenTestServer(t, Principal{Subject: "somebody-else", Permission: PermissionPublisher})
		status, _ = doJSON(t, http.MethodDelete, other.URL+"/api/v1beta1/tokens/"+id, "session", nil)
		assert.Equal(t, http.StatusNotFound, status)

		// An administrator may.
		admin := tokenTestServer(t, Principal{Subject: "an-admin", Permission: PermissionAdmin})
		status, _ = doJSON(t, http.MethodDelete, admin.URL+"/api/v1beta1/tokens/"+id, "session", nil)
		assert.Equal(t, http.StatusOK, status)
	})

	t.Run("listing is scoped to the caller unless they are an administrator", func(t *testing.T) {
		srv := tokenTestServer(t, Principal{Subject: "user-lister", Permission: PermissionPublisher})

		status, _ := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", "session", map[string]any{"name": "mine"})
		require.Equal(t, http.StatusCreated, status)

		req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1beta1/tokens", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer session")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()

		listed := []map[string]any{}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&listed))
		require.NotEmpty(t, listed)
		for _, entry := range listed {
			assert.Equal(t, "user-lister", entry["subject"])
			assert.NotContains(t, entry, "token", "the secret must never be listed")
		}

		// Asking for everybody's is refused to a non administrator.
		status, _ = doJSON(t, http.MethodGet, srv.URL+"/api/v1beta1/tokens?all=true", "session", nil)
		assert.Equal(t, http.StatusForbidden, status)
	})

	t.Run("a demoted creator's token stops publishing", func(t *testing.T) {
		srv := tokenTestServer(t, publisher)

		status, created := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", "session", map[string]any{"name": "ci"})
		require.Equal(t, http.StatusCreated, status)
		token := created["token"].(string)

		// The identity provider now says the creator is only a viewer.
		demoted := tokenTestServerWithResolver(t, publisher, fixedResolver(PermissionViewer))
		status, _ = doJSON(t, http.MethodPost, demoted.URL+"/api/v1beta1/pipeline/reports", token, map[string]any{
			"Name": "ci: after demotion", "ID": "demoted", "PipelineID": "p",
		})
		assert.Equal(t, http.StatusForbidden, status)
	})

	t.Run("a publisher cannot delete a report", func(t *testing.T) {
		srv := tokenTestServer(t, publisher)

		status, published := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/pipeline/reports", "session", map[string]any{
			"Name": "ci: keep me", "ID": "keep", "PipelineID": "p",
		})
		require.Equal(t, http.StatusCreated, status)
		reportID := published["reportid"].(string)

		status, _ = doJSON(t, http.MethodDelete, srv.URL+"/api/v1beta1/pipeline/reports/"+reportID, "session", nil)
		assert.Equal(t, http.StatusForbidden, status)
	})

	t.Run("an administrator's token cannot manage other identities' tokens", func(t *testing.T) {
		victim := tokenTestServer(t, publisher)
		status, created := doJSON(t, http.MethodPost, victim.URL+"/api/v1beta1/tokens", "session", map[string]any{"name": "victim"})
		require.Equal(t, http.StatusCreated, status)
		victimID := created["id"].(string)

		admin := tokenTestServer(t, Principal{Subject: "admin-with-token", Permission: PermissionAdmin})
		status, created = doJSON(t, http.MethodPost, admin.URL+"/api/v1beta1/tokens", "session", map[string]any{"name": "admin-ci"})
		require.Equal(t, http.StatusCreated, status)
		adminToken := created["token"].(string)

		status, _ = doJSON(t, http.MethodGet, admin.URL+"/api/v1beta1/tokens?all=true", adminToken, nil)
		assert.Equal(t, http.StatusForbidden, status, "listing everybody's tokens requires signing in")

		status, body := doJSON(t, http.MethodDelete, admin.URL+"/api/v1beta1/tokens?subject=user-publisher", adminToken, nil)
		assert.Equal(t, http.StatusForbidden, status, "revoking an identity's tokens requires signing in")
		assert.Equal(t, ErrSignInRequired, body[errMessageType])

		status, _ = doJSON(t, http.MethodDelete, admin.URL+"/api/v1beta1/tokens/"+victimID, adminToken, nil)
		assert.Equal(t, http.StatusNotFound, status, "an administrator's token only reaches its own tokens")

		// Signed in, the same administrator may.
		status, _ = doJSON(t, http.MethodGet, admin.URL+"/api/v1beta1/tokens?all=true", "session", nil)
		assert.Equal(t, http.StatusOK, status)
	})

	t.Run("a read-only token cannot triage", func(t *testing.T) {
		srv := tokenTestServer(t, publisher)

		token := func(scopes ...string) string {
			status, created := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", "session", map[string]any{"name": "triage", "scopes": scopes})
			require.Equal(t, http.StatusCreated, status)
			return created["token"].(string)
		}
		readOnly, readWrite := token(ScopeReportsRead), token(ScopeReportsWrite)

		skip := map[string]any{"skipped": true}
		missing := srv.URL + "/api/v1beta1/inventory/packages/" + uuid.NewString()

		status, _ := doJSON(t, http.MethodPatch, missing, readOnly, skip)
		assert.Equal(t, http.StatusForbidden, status, "skipping a package version")
		status, _ = doJSON(t, http.MethodPut, srv.URL+"/api/v1beta1/pipeline/actions/ack", readOnly, map[string]any{})
		assert.Equal(t, http.StatusForbidden, status, "acknowledging an action")

		status, _ = doJSON(t, http.MethodPatch, missing, readWrite, skip)
		assert.Equal(t, http.StatusNotFound, status, "a token allowed to change things gets through")
		status, _ = doJSON(t, http.MethodPatch, missing, "session", skip)
		assert.Equal(t, http.StatusNotFound, status, "a signed-in identity is left to the permission check")
	})

	t.Run("unauthenticated requests are refused", func(t *testing.T) {
		srv := tokenTestServer(t, publisher)

		status, _ := doJSON(t, http.MethodGet, srv.URL+"/api/v1beta1/tokens", "", nil)
		assert.Equal(t, http.StatusUnauthorized, status)
	})
}

func TestReportAttribution(t *testing.T) {
	ctx := context.Background()

	postgresContainer, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)

	dbURL, err := postgresContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	require.NoError(t, database.Connect(ctx, database.Options{URI: dbURL}))
	require.NoError(t, database.RunMigrationUp(ctx))

	publisher := Principal{Subject: "user-publisher", Permission: PermissionPublisher}
	srv := tokenTestServer(t, publisher)

	status, created := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/tokens", "session", map[string]any{"name": "ci"})
	require.Equal(t, http.StatusCreated, status)
	token := created["token"].(string)
	tokenID := created["id"].(string)

	status, published := doJSON(t, http.MethodPost, srv.URL+"/api/v1beta1/pipeline/reports", token, map[string]any{
		"Name": "ci: attributed", "ID": "attributed", "PipelineID": "p",
	})
	require.Equal(t, http.StatusCreated, status)

	reportID, _ := published["reportid"].(string)
	require.NotEmpty(t, reportID)

	var subject, storedTokenID *string
	require.NoError(t, database.DB.QueryRow(ctx,
		"SELECT created_by_subject, created_by_token_id::text FROM pipelineReports WHERE id = $1",
		reportID,
	).Scan(&subject, &storedTokenID))

	require.NotNil(t, subject)
	assert.Equal(t, "user-publisher", *subject)
	require.NotNil(t, storedTokenID)
	assert.Equal(t, tokenID, *storedTokenID)
}

func TestReportAttributionWithoutAuth(t *testing.T) {
	ctx := context.Background()

	postgresContainer, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)

	dbURL, err := postgresContainer.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	require.NoError(t, database.Connect(ctx, database.Options{URI: dbURL}))
	require.NoError(t, database.RunMigrationUp(ctx))

	// An instance running without authentication has nobody to attribute to, and
	// must keep publishing regardless.
	reportID, err := database.InsertReport(ctx, anonymousReport(), database.Publisher{})
	require.NoError(t, err)

	var subject, tokenID *string
	require.NoError(t, database.DB.QueryRow(ctx,
		"SELECT created_by_subject, created_by_token_id::text FROM pipelineReports WHERE id = $1",
		reportID,
	).Scan(&subject, &tokenID))

	assert.Nil(t, subject)
	assert.Nil(t, tokenID)
}

// anonymousReport is a minimal report, for the attribution tests.
func anonymousReport() reports.Report {
	return reports.Report{
		Name:       "ci: anonymous",
		Result:     result.SUCCESS,
		ID:         "anonymous",
		PipelineID: "p",
	}
}
