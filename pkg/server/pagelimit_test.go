package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCapLimit(t *testing.T) {
	// The database returns every row for an unset limit; the API never asks it to.
	assert.Equal(t, maxPaginationLimit, capLimit(0))
	assert.Equal(t, 25, capLimit(25))
}

func TestPaginationQueryCapsUnsetLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/?page=2", nil)

	limit, page, err := getPaginationParamFromURLQuery(c)
	require.NoError(t, err)
	assert.Equal(t, maxPaginationLimit, limit)
	assert.Equal(t, 2, page)
}

// TestSearchBodiesRejectOutOfRangeLimit covers the JSON searches which used to pass
// any limit straight to the database. They are refused before the database is asked.
func TestSearchBodiesRejectOutOfRangeLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	opts := Options{}
	require.NoError(t, opts.Init())
	engine, err := newGinEngine(context.Background(), opts)
	require.NoError(t, err)

	paths := []string{
		"/pipeline/reports/search",
		"/pipeline/actions/search",
		"/pipeline/labels/search",
		"/pipeline/scms/search",
		"/pipeline/config/sources/search",
		"/pipeline/config/conditions/search",
		"/pipeline/config/targets/search",
	}

	for _, path := range paths {
		for _, body := range []string{`{"limit":1000000}`, `{"limit":-1}`} {
			req := httptest.NewRequest(http.MethodPost, APIPrefix+path, bytes.NewBufferString(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusBadRequest, rec.Code, "%s with %s", path, body)
		}
	}
}
