package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/updatecli/udash/pkg/model"
)

// MaxNotificationRules is the most notification rules the API can hold. Each one costs
// several queries every time the rules are evaluated.
const MaxNotificationRules = 100

// NotificationAPIRulePrefix starts the key of every rule managed from the API in
// notification_rules and notification_deliveries. Rules of the configuration file are recorded
// under their name instead.
const NotificationAPIRulePrefix = "api:"

var (
	// ErrNotificationRuleNotFound is returned when no notification rule matches the request.
	ErrNotificationRuleNotFound = errors.New("notification rule not found")
	// ErrNotificationRuleExists is returned when another notification rule has the same name.
	ErrNotificationRuleExists = errors.New("a notification rule with this name already exists")
	// ErrTooManyNotificationRules is returned when MaxNotificationRules is reached.
	ErrTooManyNotificationRules = fmt.Errorf("at most %d notification rules can be created", MaxNotificationRules)
)

// NotificationAPIRuleKey is what a rule managed from the API is recorded as. Its name can change.
func NotificationAPIRuleKey(id uuid.UUID) string {
	return NotificationAPIRulePrefix + id.String()
}

const notificationRuleColumns = "id, name, kind, channels, recipients, spec, created_by, created_at, updated_at"

func scanNotificationRule(row pgx.Row) (*model.NotificationRule, error) {
	r := model.NotificationRule{Source: model.NotificationSourceAPI}
	if err := row.Scan(&r.ID, &r.Name, &r.Kind, &r.Channels, &r.Recipients, &r.Spec, &r.CreatedBy, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return nil, err
	}
	return &r, nil
}

// notificationRuleArgs returns the settings of r, without any nil the columns refuse.
func notificationRuleArgs(r model.NotificationRule) []any {
	recipients, spec := r.Recipients, r.Spec
	if recipients == nil {
		recipients = []string{}
	}
	if spec == nil {
		spec = map[string]any{}
	}
	return []any{r.Name, r.Kind, r.Channels, recipients, spec}
}

func notificationRuleError(action string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrNotificationRuleExists
	}
	return fmt.Errorf("%s notification rule: %w", action, err)
}

// InsertNotificationRule stores a new rule managed from the API, and returns it.
func InsertNotificationRule(ctx context.Context, r model.NotificationRule) (*model.NotificationRule, error) {
	created, err := scanNotificationRule(DB.QueryRow(ctx, `
INSERT INTO notification_api_rules (name, kind, channels, recipients, spec, created_by)
SELECT $1::text, $2::text, $3::text[], $4::text[], $5::jsonb, $6::text
WHERE (SELECT count(*) FROM notification_api_rules) < $7
RETURNING `+notificationRuleColumns, append(notificationRuleArgs(r), r.CreatedBy, MaxNotificationRules)...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTooManyNotificationRules
	}
	if err != nil {
		return nil, notificationRuleError("storing", err)
	}
	return created, nil
}

// UpdateNotificationRule replaces the settings of a rule managed from the API, and returns it.
func UpdateNotificationRule(ctx context.Context, id uuid.UUID, r model.NotificationRule) (*model.NotificationRule, error) {
	updated, err := scanNotificationRule(DB.QueryRow(ctx, `
UPDATE notification_api_rules
SET name = $1, kind = $2, channels = $3, recipients = $4, spec = $5, updated_at = now()
WHERE id = $6
RETURNING `+notificationRuleColumns, append(notificationRuleArgs(r), id)...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotificationRuleNotFound
	}
	if err != nil {
		return nil, notificationRuleError("updating", err)
	}
	return updated, nil
}

// ListNotificationRules returns the rules managed from the API, sorted by name.
func ListNotificationRules(ctx context.Context) ([]model.NotificationRule, error) {
	rows, err := DB.Query(ctx, "SELECT "+notificationRuleColumns+" FROM notification_api_rules ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("listing notification rules: %w", err)
	}
	rules, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.NotificationRule, error) {
		r, err := scanNotificationRule(row)
		if err != nil {
			return model.NotificationRule{}, err
		}
		return *r, nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading notification rules: %w", err)
	}
	return rules, nil
}

// IsNotificationRuleCurrent tells whether a rule managed from the API still exists as it was at
// updatedAt.
func IsNotificationRuleCurrent(ctx context.Context, id uuid.UUID, updatedAt time.Time) (bool, error) {
	current := false
	if err := DB.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM notification_api_rules WHERE id = $1 AND updated_at = $2)",
		id, updatedAt).Scan(&current); err != nil {
		return false, fmt.Errorf("checking notification rule: %w", err)
	}
	return current, nil
}

// DeleteNotificationRule deletes a rule managed from the API, along with its deliveries. An
// evaluation still using it can record others, which CleanNotificationRules deletes.
func DeleteNotificationRule(ctx context.Context, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, DB, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "DELETE FROM notification_api_rules WHERE id = $1", id)
		if err != nil {
			return fmt.Errorf("deleting notification rule: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotificationRuleNotFound
		}
		if _, err := tx.Exec(ctx, "DELETE FROM notification_deliveries WHERE rule = $1", NotificationAPIRuleKey(id)); err != nil {
			return fmt.Errorf("deleting the deliveries of a notification rule: %w", err)
		}
		return nil
	})
}

// CleanNotificationRules deletes what is recorded about the rules deleted from the API. It
// must run with the notification lock held, so that no evaluation still uses them.
func CleanNotificationRules(ctx context.Context) error {
	if _, err := DB.Exec(ctx, `
WITH deleted AS (
	DELETE FROM notification_rules r
	WHERE starts_with(r.name, $1)
	AND NOT EXISTS (SELECT 1 FROM notification_api_rules a WHERE $1 || a.id::text = r.name)
	RETURNING r.name
)
DELETE FROM notification_deliveries d USING deleted WHERE d.rule = deleted.name`, NotificationAPIRulePrefix); err != nil {
		return fmt.Errorf("cleaning up after the deleted notification rules: %w", err)
	}
	return nil
}
