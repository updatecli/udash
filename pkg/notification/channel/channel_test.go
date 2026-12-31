package channel

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/updatecli/udash/pkg/notification/text"
)

func TestCleanError(t *testing.T) {
	assert.NoError(t, CleanError(nil))

	fine := errors.New("connection refused")
	assert.Same(t, fine, CleanError(fine))

	assert.EqualError(t, CleanError(errors.New("502: caf\xe9\x00!")), "502: caf\uFFFD!")
	assert.LessOrEqual(t, text.Length(CleanError(errors.New(strings.Repeat("\xe9x", 5000))).Error()), maxErrorLength)
}
