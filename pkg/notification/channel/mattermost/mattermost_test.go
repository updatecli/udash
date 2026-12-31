package mattermost

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/channel/channeltest"
)

func TestChannel(t *testing.T) {
	status := http.StatusCreated
	var path, authorization string
	var body map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, authorization = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, strings.Repeat("x", 5000))
	}))
	defer srv.Close()

	c, err := New(map[string]any{"server": srv.URL + "/", "channelID": "abc", "token": "s3cret"})
	require.NoError(t, err)
	require.NoError(t, c.Send(context.Background(), channel.Message{Subject: "Subject", Text: "@channel hello @backend/ui"}))
	assert.Equal(t, "/api/v4/posts", path)
	assert.Equal(t, "Bearer s3cret", authorization)
	assert.Equal(t, map[string]string{"channel_id": "abc", "message": "Subject\n@\u200bchannel hello @\u200bbackend/ui"}, body)

	status = http.StatusUnauthorized
	err = c.Send(context.Background(), channeltest.Message)
	require.ErrorContains(t, err, "401")
	assert.NotContains(t, err.Error(), "s3cret")
}
