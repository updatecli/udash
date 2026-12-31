package teams

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/channel/channeltest"
)

func TestChannel(t *testing.T) {
	const target = "https://prod-1.westeurope.logic.azure.com:443/workflows/s3cret/triggers/manual/paths/invoke"
	c, err := New(map[string]any{"url": target})
	require.NoError(t, err)

	body, status := "", http.StatusAccepted
	var failure error
	c.(*Channel).client.Transport = channeltest.RoundTripper(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, target, r.URL.String())
		content, _ := io.ReadAll(r.Body)
		body = string(content)
		return channeltest.Answer(status, "answer"), failure
	})

	require.NoError(t, c.Send(context.Background(), channel.Message{Subject: "Subject", Text: "- one\n  two\n"}))
	assert.Contains(t, body, `"Subject"`)
	assert.Contains(t, body, `- one\n\n  two`)
	assert.Contains(t, body, `"wrap":true`)

	status = http.StatusOK
	require.NoError(t, c.Send(context.Background(), channeltest.Message), "a workflow can answer anything")
	c.(*Channel).connector = true
	require.Error(t, c.Send(context.Background(), channeltest.Message), "a connector answers why it failed")
	c.(*Channel).connector = false

	status = http.StatusForbidden
	err = c.Send(context.Background(), channeltest.Message)
	require.ErrorContains(t, err, "Forbidden")
	assert.NotContains(t, err.Error(), "s3cret")

	for _, host := range []string{"example.webhook.office.com", "outlook.office.com", "outlook.office365.com", "Example.webhook.office365.com"} {
		connector, err := New(map[string]any{"url": "https://" + host + "/webhook/x"})
		require.NoError(t, err)
		assert.True(t, connector.(*Channel).connector, host)
	}

	failure = errors.New("connection reset")
	err = c.Send(context.Background(), channeltest.Message)
	require.ErrorContains(t, err, "connection reset")
	assert.NotContains(t, err.Error(), "s3cret")
}
