package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/model"
	"github.com/updatecli/udash/pkg/notification"
	"github.com/updatecli/udash/test"
)

func TestNotificationRules(t *testing.T) {
	ctx := context.Background()
	container, err := test.SetupDatabase(t, ctx)
	require.NoError(t, err)
	dbURL, err := container.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)
	require.NoError(t, database.Connect(ctx, database.Options{URI: dbURL}))
	require.NoError(t, database.RunMigrationUp(ctx))

	options := notification.Options{
		Channels: []notification.ChannelOptions{
			{Name: "mail", Kind: "email", Spec: map[string]any{
				"host": "smtp.example.com:587", "from": "udash@example.com", "username": "udash", "password": "hunter2"}},
			{Name: "hook", Kind: "webhook", Spec: map[string]any{"url": "https://example.com/hunter2"}},
		},
		Rules: []notification.RuleOptions{{Name: "from-config", Kind: "pullrequest", Channels: []string{"hook"}}},
	}
	require.NoError(t, options.Init())

	gin.SetMode(gin.TestMode)
	serve := func(t *testing.T, permission Permission) string {
		t.Helper()
		r := gin.New()
		auth := udashTokenAuth(snapshotResolver{}, fakeIdentityAuth(Principal{Subject: "user", Permission: permission}))
		registerAPIRoutes(r.Group(APIPrefix), auth, VisibilityPrivate, options)
		srv := httptest.NewServer(r)
		t.Cleanup(srv.Close)
		return srv.URL + APIPrefix
	}
	// get returns the raw body, and decodes it into out.
	get := func(t *testing.T, url string, out any) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, url, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer session")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		require.Equal(t, http.StatusOK, resp.StatusCode)
		raw, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(raw, out))
		return string(raw)
	}
	body := func(name string) map[string]any {
		return map[string]any{"name": name, "kind": "pullrequest", "channels": []string{"mail"},
			"recipients": []string{"team@example.com"}, "spec": map[string]any{"labels": []string{"team=payments"}}}
	}

	base := serve(t, PermissionAdmin)
	rules := base + "/notifications/rules"

	t.Run("lifecycle", func(t *testing.T) {
		status, created := doJSON(t, http.MethodPost, rules, "session", body("payments"))
		require.Equal(t, http.StatusCreated, status)
		assert.Equal(t, "api", created["source"])
		assert.Equal(t, "user", created["created_by"])
		id := fmt.Sprint(created["id"])

		status, answer := doJSON(t, http.MethodPost, rules, "session", body("payments"))
		assert.Equal(t, http.StatusConflict, status, answer)

		status, updated := doJSON(t, http.MethodPut, rules+"/"+id, "session", body("billing"))
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, "billing", updated["name"])

		listed := []model.NotificationRule{}
		get(t, rules, &listed)
		require.Len(t, listed, 2)
		assert.Equal(t, "from-config", listed[0].Name)
		assert.Equal(t, model.NotificationSourceConfig, listed[0].Source)
		assert.Nil(t, listed[0].ID)
		assert.Equal(t, "billing", listed[1].Name)
		assert.Equal(t, []string{"team@example.com"}, listed[1].Recipients)

		status, _ = doJSON(t, http.MethodDelete, rules+"/"+id, "session", nil)
		assert.Equal(t, http.StatusOK, status)
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			status, _ = doJSON(t, method, rules+"/"+id, "session", body("billing"))
			assert.Equal(t, http.StatusNotFound, status)
		}
	})

	t.Run("a rule of the configuration file cannot be changed", func(t *testing.T) {
		before := get(t, rules, &[]model.NotificationRule{})

		status, _ := doJSON(t, http.MethodPost, rules, "session", body("from-config"))
		assert.Equal(t, http.StatusConflict, status)
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			status, _ = doJSON(t, method, rules+"/from-config", "session", body("x"))
			assert.Equal(t, http.StatusNotFound, status)
		}
		assert.Equal(t, before, get(t, rules, &[]model.NotificationRule{}))

		_, created := doJSON(t, http.MethodPost, rules, "session", body("mine"))
		mine := rules + "/" + fmt.Sprint(created["id"])
		status, _ = doJSON(t, http.MethodPut, mine, "session", body("from-config"))
		assert.Equal(t, http.StatusConflict, status, "nor hidden by renaming another one")
		status, _ = doJSON(t, http.MethodDelete, mine, "session", nil)
		assert.Equal(t, http.StatusOK, status)
	})

	t.Run("the channels are listed without their secrets", func(t *testing.T) {
		channels := []model.NotificationChannel{}
		raw := get(t, base+"/notifications/channels", &channels)
		assert.NotContains(t, raw, "hunter2")
		assert.NotContains(t, raw, "example.com")
		assert.Equal(t, []model.NotificationChannel{
			{Name: "mail", Kind: "email", TakesRecipients: true},
			{Name: "hook", Kind: "webhook"},
		}, channels)
	})

	t.Run("a filter out of its spec is refused", func(t *testing.T) {
		wrong := body("wrong")
		wrong["labels"] = []string{"team=payments"}
		status, answer := doJSON(t, http.MethodPost, rules, "session", wrong)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Contains(t, answer["error"], "labels")

		wrong = body("wrong")
		wrong["recipients"] = []string{"nobody"}
		status, answer = doJSON(t, http.MethodPost, rules, "session", wrong)
		assert.Equal(t, http.StatusBadRequest, status)
		assert.Contains(t, answer["error"], "not an email address")
	})

	t.Run("only a signed-in administrator", func(t *testing.T) {
		for _, permission := range []Permission{PermissionViewer, PermissionPublisher} {
			other := serve(t, permission)
			for _, path := range []string{"/notifications/rules", "/notifications/channels"} {
				status, _ := doJSON(t, http.MethodGet, other+path, "session", nil)
				assert.Equal(t, http.StatusForbidden, status)
			}
			status, _ := doJSON(t, http.MethodPost, other+"/notifications/rules", "session", body("x"))
			assert.Equal(t, http.StatusForbidden, status)
		}

		_, created := doJSON(t, http.MethodPost, base+"/tokens", "session", map[string]any{"name": "ci"})
		token := fmt.Sprint(created["token"])
		require.True(t, strings.HasPrefix(token, APITokenPrefix))
		status, _ := doJSON(t, http.MethodGet, rules, token, nil)
		assert.Equal(t, http.StatusForbidden, status)
		status, _ = doJSON(t, http.MethodPost, rules, token, body("x"))
		assert.Equal(t, http.StatusForbidden, status)
	})

	t.Run("the number of rules is limited", func(t *testing.T) {
		_, err := database.DB.Exec(ctx, `INSERT INTO notification_api_rules (name, kind, channels)
SELECT 'r' || i, 'pullrequest', '{hook}' FROM generate_series(1, $1::int) AS i`, database.MaxNotificationRules)
		require.NoError(t, err)
		status, _ := doJSON(t, http.MethodPost, rules, "session", body("more"))
		assert.Equal(t, http.StatusConflict, status)
	})
}
