package trigger

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/updatecli/udash/pkg/database"
)

func TestWithoutCredentials(t *testing.T) {
	for in, want := range map[string]string{
		"https://bot:s3cret@git.example.com/a/b.git":   "https://git.example.com/a/b.git",
		"https://s3cret@git.example.com:8443/a":        "https://git.example.com:8443/a",
		"HTTP://bot:s3@cret@git.example.com":           "HTTP://git.example.com",
		"ssh://git:s3cret@git.example.com:22/a":        "ssh://git@git.example.com:22/a",
		"ssh://git@git.example.com/a":                  "ssh://git@git.example.com/a",
		"git@github.com:a/b.git":                       "git@github.com:a/b.git",
		"https://example.com:8443/@types/node?a=b@c#@": "https://example.com:8443/@types/node?a=b@c#@",
	} {
		got := WithoutCredentials(database.OpenActionData{URL: in, Title: "Bump " + in, Repository: in})
		assert.Equal(t, want, got.URL)
		assert.Equal(t, "Bump "+want, got.Title)
		assert.Equal(t, want, got.Repository)
	}
}
