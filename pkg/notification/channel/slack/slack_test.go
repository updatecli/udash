package slack

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/channel/channeltest"
)

type fakeNotifier struct {
	subject, message string
	err              error
}

func (f *fakeNotifier) Send(_ context.Context, subject, message string) error {
	f.subject, f.message = subject, message
	return f.err
}

func TestChannel(t *testing.T) {
	fake := &fakeNotifier{}
	c := &Channel{service: fake}
	require.NoError(t, c.Send(context.Background(), channel.Message{Subject: "<@U1>", Text: "<!channel> a & b"}))
	assert.Equal(t, "&lt;@U1&gt;", fake.subject)
	assert.Equal(t, "&lt;!channel&gt; a &amp; b", fake.message)

	fake.err = errors.New("channel_not_found")
	assert.ErrorIs(t, c.Send(context.Background(), channeltest.Message), fake.err)
}
