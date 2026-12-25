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
