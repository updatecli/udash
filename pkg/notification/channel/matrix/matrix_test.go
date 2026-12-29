package matrix

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/notification/channel/channeltest"
)

func TestChannel(t *testing.T) {
	status := http.StatusOK
	var path, authorization string
	var body struct{ Body, Msgtype string }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, authorization = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"event_id":"$1"}`)
	}))
	defer srv.Close()

	c, err := New(map[string]any{"homeserver": srv.URL, "userID": "@udash:example.com", "roomID": "!abc:example.com", "accessToken": "s3cret"})
	require.NoError(t, err)
	require.NoError(t, c.Send(context.Background(), channeltest.Message))
	assert.Contains(t, path, "/rooms/!abc:example.com/send/m.room.message/")
	assert.Equal(t, "Bearer s3cret", authorization)
	assert.Equal(t, "m.text", body.Msgtype)
	assert.Equal(t, "Subject\n\nSome <!channel> & text\n", body.Body)

	status = http.StatusForbidden
	err = c.Send(context.Background(), channeltest.Message)
	require.ErrorContains(t, err, "!abc:example.com")
	assert.NotContains(t, err.Error(), "s3cret")
}
