package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// notificationLockKey identifies the postgres advisory lock held while notifying, so
	// that several udash replicas sharing a database do not send the same message twice.
	// It spells "udashntf".
	notificationLockKey int64 = 0x75646173686e7466

	// notificationRefresh is how old updated_at gets before a delivery whose key still
	// matches is refreshed. It must stay well below the shortest retention, one day.
	notificationRefresh = time.Hour
)

// ErrNotificationLocked is returned when another udash instance is already notifying.
var ErrNotificationLocked = errors.New("another udash instance is already sending notifications")

// maxNotificationKeyLength is the longest url used as a key. The key is indexed, and
// postgres refuses an index entry above about 2700 bytes.
const maxNotificationKeyLength = 1024

// NotificationURLKey returns the key of a url: itself, or its hash when it is too long.
func NotificationURLKey(url string) string {
	if len(url) <= maxNotificationKeyLength {
		return url
	}
	hash := sha256.Sum256([]byte(url))
	return "sha256:" + hex.EncodeToString(hash[:])
}

// notificationURLKeySQL is NotificationURLKey in SQL, for a url given by an expression.
func notificationURLKeySQL(url string) string {
	return fmt.Sprintf("CASE WHEN octet_length(%[1]s) <= %[2]d THEN %[1]s ELSE 'sha256:' || encode(sha256(convert_to(%[1]s, 'UTF8')), 'hex') END",
		url, maxNotificationKeyLength)
}

// NotificationDelivery is what is known about telling a channel about a key.
type NotificationDelivery struct {
	Channel string
	Key     string
	// Attempts counts the failed attempts.
	Attempts      int
	NextAttemptAt time.Time
	// Sent tells the channel needs no message about the key anymore.
	Sent bool
	// UpdatedAt is about when the rule last matched the key.
	UpdatedAt time.Time
}

// LockNotifications takes the notification lock, and returns the function releasing it.
// It returns ErrNotificationLocked when another udash instance holds it.
func LockNotifications(ctx context.Context) (func(), error) {
	return holdAdvisoryLock(ctx, notificationLockKey, "notification", ErrNotificationLocked)
}

// GetNotificationRuleState returns the definition hash recorded for a rule and when it was last
// evaluated, both empty when it was not evaluated since the given time.
func GetNotificationRuleState(ctx context.Context, rule string, since time.Time) (hash string, evaluatedAt time.Time, err error) {
	err = DB.QueryRow(ctx, "SELECT definition_hash, updated_at FROM notification_rules WHERE name = $1 AND updated_at >= $2", rule, since.UTC()).Scan(&hash, &evaluatedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, fmt.Errorf("reading notification rule %q: %w", rule, err)
	}
	return hash, evaluatedAt, nil
}

// StartNotificationRule records the definition of a rule, and marks the keys it already
// matches as needing no message. The deliveries which failed are tried again from scratch,
// since the change can be what fixes them, unless they were left aside since before the given
// time, along with their rule or channel.
func StartNotificationRule(ctx context.Context, rule, hash string, channels, keys []string, at, since time.Time) error {
	at = at.UTC()
	return pgx.BeginFunc(ctx, DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO notification_deliveries AS d (rule, channel, key, next_attempt_at, sent_at, created_at, updated_at)
SELECT $1, c, k, $4, $4, $4, $4 FROM unnest($2::text[]) AS c CROSS JOIN unnest($3::text[]) AS k
ON CONFLICT (rule, channel, key) DO UPDATE SET sent_at = EXCLUDED.sent_at, updated_at = EXCLUDED.updated_at
WHERE d.sent_at IS NULL AND d.updated_at < $5`, rule, channels, keys, at, since.UTC()); err != nil {
			return fmt.Errorf("recording what notification rule %q already matches: %w", rule, err)
		}

		if _, err := tx.Exec(ctx, `
UPDATE notification_deliveries SET attempts = 0, next_attempt_at = $4
WHERE rule = $1 AND channel = ANY($2::text[]) AND key = ANY($3::text[]) AND sent_at IS NULL`,
			rule, channels, keys, at); err != nil {
			return fmt.Errorf("resetting the failures of notification rule %q: %w", rule, err)
		}

		if _, err := tx.Exec(ctx, `
INSERT INTO notification_rules (name, definition_hash, created_at, updated_at) VALUES ($1, $2, $3, $3)
ON CONFLICT (name) DO UPDATE SET definition_hash = EXCLUDED.definition_hash, updated_at = EXCLUDED.updated_at`,
			rule, hash, at); err != nil {
			return fmt.Errorf("recording notification rule %q: %w", rule, err)
		}
		return nil
	})
}

// KeepNotificationRule records that a rule was evaluated.
func KeepNotificationRule(ctx context.Context, rule string, at time.Time) error {
	if _, err := DB.Exec(ctx, "UPDATE notification_rules SET updated_at = $2 WHERE name = $1", rule, at.UTC()); err != nil {
		return fmt.Errorf("recording the evaluation of notification rule %q: %w", rule, err)
	}
	return nil
}

// AddNotificationDeliveries records the keys a rule matches, as to be sent to every
// channel. It keeps the deliveries already recorded away from the garbage collector.
func AddNotificationDeliveries(ctx context.Context, rule string, channels, keys []string, at time.Time) error {
	at = at.UTC()
	if _, err := DB.Exec(ctx, `
INSERT INTO notification_deliveries AS d (rule, channel, key, next_attempt_at, created_at, updated_at)
SELECT $1, c, k, $4, $4, $4 FROM unnest($2::text[]) AS c CROSS JOIN unnest($3::text[]) AS k
ON CONFLICT (rule, channel, key) DO UPDATE SET updated_at = EXCLUDED.updated_at WHERE d.updated_at < $5`,
		rule, channels, keys, at, at.Add(-notificationRefresh)); err != nil {
		return fmt.Errorf("recording what notification rule %q matches: %w", rule, err)
	}
	return nil
}

// MuteNotificationDeliveries records that no channel needs a message about keys, even one
// waiting for another attempt.
func MuteNotificationDeliveries(ctx context.Context, rule string, channels, keys []string, at time.Time) error {
	if len(keys) == 0 {
		return nil
	}

	at = at.UTC()
	if _, err := DB.Exec(ctx, `
INSERT INTO notification_deliveries AS d (rule, channel, key, next_attempt_at, sent_at, created_at, updated_at)
SELECT $1, c, k, $4, $4, $4, $4 FROM unnest($2::text[]) AS c CROSS JOIN unnest($3::text[]) AS k
ON CONFLICT (rule, channel, key) DO UPDATE SET
	sent_at = COALESCE(d.sent_at, EXCLUDED.sent_at),
	updated_at = EXCLUDED.updated_at
WHERE d.sent_at IS NULL OR d.updated_at < $5`,
		rule, channels, keys, at, at.Add(-notificationRefresh)); err != nil {
		return fmt.Errorf("muting what notification rule %q matches: %w", rule, err)
	}
	return nil
}

// ListNotificationDeliveries returns the deliveries recorded for a rule about any of keys.
func ListNotificationDeliveries(ctx context.Context, rule string, keys []string) ([]NotificationDelivery, error) {
	rows, err := DB.Query(ctx, `
SELECT channel, key, attempts, next_attempt_at, sent_at IS NOT NULL, updated_at
FROM notification_deliveries WHERE rule = $1 AND key = ANY($2::text[])`, rule, keys)
	if err != nil {
		return nil, fmt.Errorf("listing the deliveries of notification rule %q: %w", rule, err)
	}

	deliveries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[NotificationDelivery])
	if err != nil {
		return nil, fmt.Errorf("reading the deliveries of notification rule %q: %w", rule, err)
	}
	return deliveries, nil
}

// RecordNotificationSent records that channel needs no message about keys anymore.
func RecordNotificationSent(ctx context.Context, rule, channel string, keys []string, at time.Time) error {
	if _, err := DB.Exec(ctx, `
UPDATE notification_deliveries SET sent_at = $4, updated_at = $4, last_error = ''
WHERE rule = $1 AND channel = $2 AND key = ANY($3::text[])`, rule, channel, keys, at.UTC()); err != nil {
		return fmt.Errorf("recording what notification rule %q sent to %q: %w", rule, channel, err)
	}
	return nil
}

// RecordNotificationFailure records a failed attempt to tell channel about keys. The next
// one waits for minDelay, doubled for every previous failure, up to maxDelay.
func RecordNotificationFailure(ctx context.Context, rule, channel string, keys []string, reason string, at time.Time, minDelay, maxDelay time.Duration) error {
	if _, err := DB.Exec(ctx, `
UPDATE notification_deliveries SET
	attempts = attempts + 1,
	last_error = $4,
	updated_at = $5,
	next_attempt_at = $5::timestamp + make_interval(secs => LEAST($6::float8 * power(2, LEAST(attempts, 30)), $7::float8))
WHERE rule = $1 AND channel = $2 AND key = ANY($3::text[])`,
		rule, channel, keys, reason, at.UTC(), minDelay.Seconds(), maxDelay.Seconds()); err != nil {
		return fmt.Errorf("recording what notification rule %q failed to send to %q: %w", rule, channel, err)
	}
	return nil
}
