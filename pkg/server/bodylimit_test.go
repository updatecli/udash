package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRequestBodyLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)

	opts := Options{}
	require.NoError(t, opts.Init())
	opts.MaxReportSize = 4 << 20

	engine, err := newGinEngine(context.Background(), opts)
	require.NoError(t, err)

	post := func(path string, size int64) int {
		body := bytes.Repeat([]byte(" "), int(size))
		req := httptest.NewRequest(http.MethodPost, APIPrefix+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec.Code
	}

	assert.Equal(t, http.StatusRequestEntityTooLarge, post("/pipeline/reports/search", maxRequestBodySize+1),
		"a search body above the general cap is refused")
	assert.NotEqual(t, http.StatusRequestEntityTooLarge, post("/pipeline/reports", 2<<20),
		"a report may exceed the general cap")
	assert.Equal(t, http.StatusRequestEntityTooLarge, post("/pipeline/reports", opts.MaxReportSize+1),
		"a report above its own cap is refused")

	t.Run("a chunked body cannot slip past the cap", func(t *testing.T) {
		body := strings.NewReader(`{"name":"` + strings.Repeat("a", int(maxRequestBodySize)) + `"}`)
		req := httptest.NewRequest(http.MethodPost, APIPrefix+"/pipeline/reports/search", body)
		req.ContentLength = -1
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

func TestServerOptionsInit(t *testing.T) {
	opts := Options{}
	require.NoError(t, opts.Init())
	assert.Equal(t, DefaultMaxReportSize, opts.MaxReportSize)

	require.Error(t, (&Options{MaxReportSize: -1}).Init())
}
