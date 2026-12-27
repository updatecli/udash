package server

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckJWTRequiresSubject checks that a correctly signed token is still refused
// when it names nobody: an empty subject would otherwise act as "every subject" in
// the token management endpoints.
func TestCheckJWTRequiresSubject(t *testing.T) {
	gin.SetMode(gin.TestMode)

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
		(&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "test"),
	)
	require.NoError(t, err)

	sign := func(claims map[string]any) string {
		payload, err := json.Marshal(claims)
		require.NoError(t, err)
		signed, err := signer.Sign(payload)
		require.NoError(t, err)
		compact, err := signed.CompactSerialize()
		require.NoError(t, err)
		return compact
	}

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

	withSubject := map[string]any{"sub": "user-1"}
	for k, v := range base {
		withSubject[k] = v
	}

	assert.Equal(t, http.StatusNoContent, call(sign(withSubject)), "a token with a subject is accepted")
	assert.Equal(t, http.StatusUnauthorized, call(sign(base)), "a token without a subject is refused")
}
