package webhook

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/notification/channel/channeltest"
)

func TestChannel(t *testing.T) {
	ctx := context.Background()

	t.Run("posts json", func(t *testing.T) {
		var header http.Header
		var body []byte
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			header = r.Header
			body, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusAccepted)
		}))
		defer srv.Close()

		c, err := New(map[string]any{"url": srv.URL, "authorization": "Bearer abc"})
		require.NoError(t, err)
		require.NoError(t, c.Send(ctx, channeltest.Message))

		assert.Equal(t, "Bearer abc", header.Get("Authorization"))
		assert.True(t, strings.HasPrefix(header.Get("User-Agent"), "udash"))
		assert.True(t, strings.HasPrefix(header.Get("Content-Type"), "application/json"))
		assert.JSONEq(t, `{"version":1,"rule":"r","kind":"digest","subject":"Subject","text":"Some <!channel> & text\n","data":{"n":1}}`, string(body))
	})

	t.Run("errors never hold the url", func(t *testing.T) {
		followed := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/s3cret/redirect":
				http.Redirect(w, r, "/followed", http.StatusTemporaryRedirect)
			case "/followed":
				followed = true
			default:
				w.WriteHeader(http.StatusForbidden)
			}
		}))
		defer srv.Close()

		closed := httptest.NewServer(http.NotFoundHandler())
		closed.Close()

		for target, want := range map[string]string{
			srv.URL + "/s3cret":          "403",
			srv.URL + "/s3cret/redirect": "307",
			closed.URL + "/s3cret":       "refused",
		} {
			c, err := New(map[string]any{"url": target})
			require.NoError(t, err)
			err = c.Send(ctx, channeltest.Message)
			require.ErrorContains(t, err, want)
			assert.NotContains(t, err.Error(), "s3cret")
		}
		assert.False(t, followed, "a redirection is not followed")
	})
}
