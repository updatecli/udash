package trigger

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRepositories(t *testing.T) {
	urls, err := ParseRepositories([]string{"https://example.com/a", "https://example.com/b.git", "https://example.com/c/"})
	require.NoError(t, err)
	assert.Equal(t, []string{"https://example.com/a", "https://example.com/a.git", "https://example.com/b", "https://example.com/b.git",
		"https://example.com/c", "https://example.com/c.git"}, urls)
}
