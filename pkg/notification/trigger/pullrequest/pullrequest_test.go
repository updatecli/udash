package pullrequest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/notification/trigger"
)

func TestMessage(t *testing.T) {
	opened := &Trigger{Context: trigger.Context{BaseURL: "https://udash.example.com"}}
	item := func(n int) trigger.Item {
		url := fmt.Sprintf("https://example.com/pull/%d", n)
		return trigger.Item{Key: url, Data: database.OpenActionData{
			URL: url, Title: fmt.Sprintf("Bump\r\nBcc: %d", n), Repository: "https://s3cret@example.com/repo.git", Branch: "main",
			Pipelines: []database.OpenActionPipeline{{ID: "id-1"}},
		}}
	}

	m, err := opened.Message(context.Background(), []trigger.Item{item(1)}, time.Now())
	require.NoError(t, err)
	assert.Equal(t, "Udash: open pull request: Bump Bcc: 1", m.Subject, "a title cannot add a header")
	assert.Equal(t, "- Bump Bcc: 1\n  https://example.com/pull/1\n  Repository: https://example.com/repo.git (main)\n"+
		"  Report: https://udash.example.com/pipeline/reports/id-1\n", m.Text)

	items := []trigger.Item{}
	for i := range trigger.MaxListed + 3 {
		items = append(items, item(i))
	}
	m, err = opened.Message(context.Background(), items, time.Now())
	require.NoError(t, err)
	assert.Equal(t, "Udash: 23 open pull requests", m.Subject)
	assert.Contains(t, m.Text, "- and 3 more\n")
	assert.NotContains(t, m.Text, "pull/20\n")
	assert.Len(t, m.Data.(Data).PullRequests, 23, "programs get every pull request")
	assert.Equal(t, "https://example.com/repo.git", m.Data.(Data).PullRequests[0].Repository, "nor the token")
}

func TestMessageWithResults(t *testing.T) {
	failing := &Trigger{results: []string{"✗", "⚠"}}
	item := trigger.Item{Data: database.OpenActionData{URL: "https://example.com/1", Title: "Bump"}}

	m, err := failing.Message(context.Background(), []trigger.Item{item}, time.Now())
	require.NoError(t, err)
	assert.Equal(t, "Udash: open pull request with result ✗ or ⚠: Bump", m.Subject)

	m, err = failing.Message(context.Background(), []trigger.Item{item, item}, time.Now())
	require.NoError(t, err)
	assert.Equal(t, "Udash: 2 open pull requests with result ✗ or ⚠", m.Subject)
}

func TestNew(t *testing.T) {
	got, err := New(map[string]any{"labels": []any{"Priority=Critical", "Team"}, "results": []any{"✔"}}, trigger.Context{})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"Priority": "Critical", "Team": ""}, got.(*Trigger).labels, "labels are case sensitive")
	assert.Equal(t, []string{"✔"}, got.(*Trigger).results)
}
