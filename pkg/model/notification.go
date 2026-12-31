package model

import (
	"time"

	"github.com/google/uuid"
)

const (
	// NotificationSourceAPI marks a notification rule managed from the API.
	NotificationSourceAPI = "api"
	// NotificationSourceConfig marks a notification rule of the configuration file, which
	// the API cannot change.
	NotificationSourceConfig = "config"
)

// NotificationRule says what to send, and to which channels.
type NotificationRule struct {
	// ID identifies a rule managed from the API. Rules of the configuration file have none.
	ID *uuid.UUID `json:"id,omitempty"`
	// Source is where the rule is managed, "api" or "config". A "config" rule is read-only.
	Source string `json:"source"`
	Name   string `json:"name"`
	// Kind is what the rule tells about, such as "pullrequest".
	Kind string `json:"kind"`
	// Channels lists the names of the channels to tell.
	Channels []string `json:"channels"`
	// Recipients lists the email addresses that replace those of the email channels.
	Recipients []string `json:"recipients"`
	// Spec holds the settings of the kind.
	Spec map[string]any `json:"spec"`
	// Error says why the rule cannot be evaluated. It is left out when the rule is valid.
	Error string `json:"error,omitempty"`
	// CreatedBy is the identity provider subject of whoever created the rule.
	CreatedBy string     `json:"created_by,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// NotificationChannel is a channel the notification rules can use.
type NotificationChannel struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// TakesRecipients tells whether a rule can choose who gets its messages.
	TakesRecipients bool `json:"takes_recipients"`
	// HasRecipients tells whether the channel has recipients of its own, used by the
	// rules that set none.
	HasRecipients bool `json:"has_recipients"`
}
