package discord

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/channel/channeltest"
	"github.com/updatecli/udash/pkg/notification/text"
)

func TestChannel(t *testing.T) {
	c, err := New(map[string]any{"channelID": "123", "token": "s3cret"})
	require.NoError(t, err)

	calls, status := 0, http.StatusOK
	content := ""
	c.(*Channel).session.Client.Transport = channeltest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		assert.Equal(t, "Bot s3cret", r.Header.Get("Authorization"))
		assert.True(t, strings.HasSuffix(r.URL.Path, "/channels/123/messages"))
		body := struct{ Content string }{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		content = body.Content
		return channeltest.Answer(status, `{"id":"1","retry_after":60}`), nil
	})

	require.NoError(t, c.Send(context.Background(), channel.Message{Subject: "Subject", Text: "@everyone <@&42> hi"}))
	assert.Equal(t, "Subject\n@\u200beveryone <@\u200b&42> hi", content)

	require.NoError(t, c.Send(context.Background(), channel.Message{Subject: strings.Repeat("s", 3000), Text: strings.Repeat("a line 🎉\n", 500)}))
	assert.LessOrEqual(t, text.Length(content), maxLength)
	assert.Contains(t, content, "a line 🎉\n…")

	for _, status = range []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusForbidden} {
		calls = 0
		err = c.Send(context.Background(), channeltest.Message)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "s3cret")
		assert.Equal(t, 1, calls, "trying again is up to the rules")
	}
}
