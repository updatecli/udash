package database

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScmIDList(t *testing.T) {
	ids, err := scmIDList(" a ", []string{"b", "", "a", " b"})
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, ids)

	ids, err = scmIDList("", nil)
	require.NoError(t, err)
	assert.Empty(t, ids)

	many := []string{}
	for i := 0; i <= MaxScmIDs; i++ {
		many = append(many, string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	_, err = scmIDList("", many)
	assert.ErrorIs(t, err, ErrInvalidParameter)
	_, err = scmIDList("", many[:MaxScmIDs])
	assert.NoError(t, err)
}

// TestGetSCMSummaryValidatesPackageFilter covers a summary matching no scm: it needs no
// database, and must still refuse a malformed package filter.
func TestGetSCMSummaryValidatesPackageFilter(t *testing.T) {
	for name, params := range map[string]GetSCMSummaryParams{
		"malformed purl":        {Purl: "nginx"},
		"version without purl":  {Version: "1.2.3"},
		"purl carrying version": {Purl: "pkg:docker/library/nginx@1.2.3"},
	} {
		_, err := GetSCMSummary(params)
		assert.ErrorIs(t, err, ErrInvalidParameter, name)
	}

	dataset, err := GetSCMSummary(GetSCMSummaryParams{Purl: "pkg:docker/library/nginx", Version: "1.2.3"})
	require.NoError(t, err, "a valid filter matching no scm")
	assert.Empty(t, dataset.Data)
}
