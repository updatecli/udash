package cmd

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/notification"
)

func TestWithoutRule(t *testing.T) {
	require.NoError(t, withoutRule(nil))
	require.NoError(t, withoutRule(fmt.Errorf("evaluating: %w", notification.ErrNoRule)))
	require.Error(t, withoutRule(notification.ErrNoChannel))
	require.Error(t, withoutRule(errors.New("down")))
}
