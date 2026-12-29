package server

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestIssuer starts an OpenID Connect issuer publishing one RS256 key. It returns
// its URL and a function signing claims with that key, into a token with the given
// "typ" header.
func newTestIssuer(t *testing.T, typ jose.ContentType) (string, func(claims map[string]any) string) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	jwk := jose.JSONWebKey{Key: &key.PublicKey, KeyID: "test", Algorithm: string(jose.RS256), Use: "sig"}

	var issuer string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "jwks_uri": issuer + "/jwks"})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{jwk}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(idp.Close)
	issuer = idp.URL

	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithType(typ).WithHeader("kid", "test"),
	)
	require.NoError(t, err)

	return issuer, func(claims map[string]any) string {
		payload, err := json.Marshal(claims)
		require.NoError(t, err)
		signed, err := signer.Sign(payload)
		require.NoError(t, err)
		compact, err := signed.CompactSerialize()
		require.NoError(t, err)
		return compact
	}
}

// mergeClaims returns the claims of base, overridden by those of extra.
func mergeClaims(base, extra map[string]any) map[string]any {
	merged := maps.Clone(base)
	maps.Copy(merged, extra)
	return merged
}

// TestCheckJWTRequiresSubject checks that a correctly signed token is still refused
// when it names nobody: an empty subject would otherwise act as "every subject" in
// the token management endpoints.
func TestCheckJWTRequiresSubject(t *testing.T) {
	gin.SetMode(gin.TestMode)

	issuer, sign := newTestIssuer(t, "JWT")

	opts := AuthOptions{Mode: ModeOIDC, OIDC: OIDCOptions{Issuer: issuer, Audience: []string{"udash"}}}
	require.NoError(t, opts.Roles.init(ModeOIDC))

	auth, err := checkJWT(opts)
	require.NoError(t, err)

	r := gin.New()
	r.GET("/", auth, func(c *gin.Context) { c.Status(http.StatusNoContent) })

	now := time.Now()
	base := map[string]any{"iss": issuer, "aud": "udash", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}

	call := func(token string) int {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}

	withSubject := mergeClaims(base, map[string]any{"sub": "user-1"})

	assert.Equal(t, http.StatusNoContent, call(sign(withSubject)), "a token with a subject is accepted")
	assert.Equal(t, http.StatusUnauthorized, call(sign(base)), "a token without a subject is refused")
}

// TestCheckJWTPocketID checks the tokens Pocket ID issues: the audience of an access
// token is the client ID next to the issuer, and the groups come as an array.
func TestCheckJWTPocketID(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const clientID = "udash"

	issuer, sign := newTestIssuer(t, "at+jwt")

	opts := AuthOptions{
		Mode:  ModeOIDC,
		OIDC:  OIDCOptions{Issuer: issuer, Audience: []string{clientID}},
		Roles: RolesOptions{Claim: "groups"},
	}
	require.NoError(t, opts.Roles.init(ModeOIDC))

	auth, err := checkJWT(opts)
	require.NoError(t, err)

	r := gin.New()
	r.GET("/", auth, func(c *gin.Context) {
		principal, _ := principalFromContext(c)
		c.String(http.StatusOK, string(principal.Permission))
	})

	now := time.Now()
	base := map[string]any{
		"iss":       issuer,
		"sub":       "8b0f2f5c-3c1a-4a0e-9f0a-1f4b7a0f7f11",
		"aud":       []string{clientID, issuer},
		"client_id": clientID,
		"iat":       now.Unix(),
		"exp":       now.Add(time.Hour).Unix(),
	}

	tests := []struct {
		name       string
		claims     map[string]any
		status     int
		permission Permission
	}{
		{
			name:       "admin group",
			claims:     map[string]any{"groups": []string{"family", "udash.admin"}},
			status:     http.StatusOK,
			permission: PermissionAdmin,
		},
		{
			name:       "publisher group",
			claims:     map[string]any{"groups": []string{"udash.publisher"}},
			status:     http.StatusOK,
			permission: PermissionPublisher,
		},
		{
			name:       "no matching group",
			claims:     map[string]any{"groups": []string{"family"}},
			status:     http.StatusOK,
			permission: PermissionViewer,
		},
		{
			name:       "groups not mapped to the access token",
			status:     http.StatusOK,
			permission: PermissionViewer,
		},
		{
			name:       "a type claim which is not a string",
			claims:     map[string]any{"type": map[string]any{"id": 1}},
			status:     http.StatusOK,
			permission: PermissionViewer,
		},
		{
			name:   "ID token",
			claims: map[string]any{"aud": []string{clientID}, "type": "id-token", "groups": []string{"udash.admin"}},
			status: http.StatusUnauthorized,
		},
		{
			name:   "token for another client",
			claims: map[string]any{"aud": []string{"another-client", issuer}, "groups": []string{"udash.admin"}},
			status: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Authorization", "Bearer "+sign(mergeClaims(base, tt.claims)))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			require.Equal(t, tt.status, rec.Code)
			if tt.status == http.StatusOK {
				assert.Equal(t, string(tt.permission), rec.Body.String())
			}
		})
	}
}
