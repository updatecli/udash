BEGIN;

-- notification_api_rules holds the notification rules managed from the API. Rules of the
-- configuration file are never copied here.
CREATE TABLE IF NOT EXISTS notification_api_rules (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name       text NOT NULL UNIQUE,
  kind       text NOT NULL,
  channels   text[] NOT NULL,
  -- recipients replaces the addresses of the email channels, for this rule only.
  recipients text[] NOT NULL DEFAULT '{}',
  spec       jsonb NOT NULL DEFAULT '{}',
  -- created_by is the identity provider subject of whoever created the rule.
  created_by text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);

COMMIT;
