package httpclient

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/version"
)

func TestUserAgent(t *testing.T) {
	saved := version.Version
	t.Cleanup(func() { version.Version = saved })

	version.Version = ""
	assert.Equal(t, "udash", UserAgent())

	version.Version = "v1.2.3"
	assert.Equal(t, "udash/v1.2.3", UserAgent())
}

func TestNewSetsUserAgent(t *testing.T) {
	received := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Get("User-Agent")
	}))
	t.Cleanup(srv.Close)

	client := New(time.Second)

	t.Run("sets it when the request does not", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		require.NoError(t, err)

		resp, err := client.Do(req)
		require.NoError(t, err)
		resp.Body.Close()

		assert.Equal(t, UserAgent(), <-received)
		assert.Empty(t, req.Header.Get("User-Agent"), "the caller's request must be left untouched")
	})

	t.Run("keeps the one the request sets", func(t *testing.T) {
		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		require.NoError(t, err)
		req.Header.Set("User-Agent", "something-else")

		resp, err := client.Do(req)
		require.NoError(t, err)
		resp.Body.Close()

		assert.Equal(t, "something-else", <-received)
	})
}

func TestNewTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	_, err := New(50 * time.Millisecond).Get(srv.URL)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Client.Timeout")
}

func TestNewRequiresTimeout(t *testing.T) {
	assert.Panics(t, func() { New(0) })
}
