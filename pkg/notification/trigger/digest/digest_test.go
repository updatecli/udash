package digest

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/notification/trigger"
)

func TestLastScheduled(t *testing.T) {
	brussels, err := time.LoadLocation("Europe/Brussels")
	require.NoError(t, err)

	for _, tt := range []struct{ name, schedule, now, want string }{
		{"earlier today", "0 9 * * *", "2026-12-28T10:00:00Z", "2026-12-28T08:00:00Z"},
		{"right now", "0 9 * * *", "2026-12-28T08:00:00Z", "2026-12-28T08:00:00Z"},
		{"not yet today", "0 9 * * *", "2026-12-28T07:59:59Z", "2026-12-27T08:00:00Z"},
		{"last monday", "0 9 * * 1", "2026-12-27T12:00:00Z", "2026-12-21T08:00:00Z"},
		{"summer time", "0 9 * * *", "2026-03-29T12:00:00Z", "2026-03-29T07:00:00Z"},
		{"back to winter time", "0 9 * * *", "2026-10-25T12:00:00Z", "2026-10-25T08:00:00Z"},
		{"every minute", "* * * * *", "2026-12-28T10:00:30Z", "2026-12-28T10:00:00Z"},
		{"every leap year", "0 9 29 2 *", "2026-12-28T10:00:00Z", "2024-02-29T08:00:00Z"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			schedule, err := parseSchedule(tt.schedule)
			require.NoError(t, err)
			now, err := time.Parse(time.RFC3339, tt.now)
			require.NoError(t, err)
			assert.Equal(t, tt.want, lastScheduled(schedule, now.In(brussels)).UTC().Format(time.RFC3339))
		})
	}
}

func TestDaylightSaving(t *testing.T) {
	for _, tt := range []struct{ name, schedule, timezone, now, want string }{
		{"a repeated time", "30 2 * * *", "Europe/Brussels", "2026-10-25T00:40:00Z", "2026-10-25T02:30"},
		{"the hour repeated, before that time", "30 2 * * *", "Europe/Brussels", "2026-10-25T01:10:00Z", "2026-10-25T02:30"},
		{"the hour repeated, after that time", "30 2 * * *", "Europe/Brussels", "2026-10-25T01:40:00Z", "2026-10-25T02:30"},
		{"before a skipped time", "30 2 * * 0", "Europe/Brussels", "2027-03-28T00:59:00Z", "2027-03-21T02:30"},
		{"right after a skipped time", "30 2 * * 0", "Europe/Brussels", "2027-03-28T01:35:00Z", "2027-03-28T02:30"},
		{"days after a skipped time", "30 2 * * 0", "Europe/Brussels", "2027-04-03T12:00:00Z", "2027-03-28T02:30"},
		{"a skipped midnight", "0 0 * * 0", "America/Santiago", "2026-09-06T05:00:00Z", "2026-09-06T00:00"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			digest, err := New(map[string]any{"schedule": tt.schedule, "timezone": tt.timezone}, trigger.Context{})
			require.NoError(t, err)
			now, err := time.Parse(time.RFC3339, tt.now)
			require.NoError(t, err)
			items, err := digest.Items(context.Background(), now)
			require.NoError(t, err)
			require.Len(t, items, 1)
			assert.Equal(t, tt.want+" "+tt.timezone, items[0].Key)
			assert.False(t, items[0].Due.After(now))
		})
	}
}

func TestDue(t *testing.T) {
	for _, tt := range []struct{ name, timezone, now, want string }{
		{"an ordinary day", "Europe/Brussels", "2026-12-28T10:00:00Z", "2026-12-28T01:30:00Z"},
		{"a repeated time", "Europe/Brussels", "2026-10-25T03:00:00Z", "2026-10-25T00:30:00Z"},
		{"a skipped time", "Europe/Brussels", "2027-03-28T03:00:00Z", "2027-03-28T01:00:00Z"},
		{"a repeated time overseas", "America/New_York", "2026-11-01T12:00:00Z", "2026-11-01T07:30:00Z"},
		{"a skipped time overseas", "America/New_York", "2026-03-08T07:32:00Z", "2026-03-08T07:00:00Z"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			digest, err := New(map[string]any{"schedule": "30 2 * * *", "timezone": tt.timezone}, trigger.Context{})
			require.NoError(t, err)
			now, err := time.Parse(time.RFC3339, tt.now)
			require.NoError(t, err)
			items, err := digest.Items(context.Background(), now)
			require.NoError(t, err)
			require.Len(t, items, 1)
			assert.Equal(t, tt.want, items[0].Due.UTC().Format(time.RFC3339))
		})
	}
}

func TestNew(t *testing.T) {
	// The keys are in lower case once read from a configuration file.
	got, err := New(map[string]any{"schedule": "0 9 * * 1", "timezone": "Europe/Brussels", "sendempty": true}, trigger.Context{})
	require.NoError(t, err)
	assert.True(t, got.(*Trigger).sendEmpty)
	assert.Equal(t, "Europe/Brussels", got.(*Trigger).location.String())
}
