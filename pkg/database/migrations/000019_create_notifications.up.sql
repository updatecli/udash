BEGIN;

-- notification_rules records the notification rules already evaluated. What a rule matches
-- when it is first seen, or when its definition changes, is not sent.
--
-- The timestamps hold the UTC wall clock, like pipelineReports.
CREATE TABLE IF NOT EXISTS notification_rules (
  name            text PRIMARY KEY,
  -- definition_hash changes along with the configuration of the rule.
  definition_hash text NOT NULL,
  created_at      timestamp NOT NULL,
  -- updated_at is when the rule was last evaluated. One left aside for long starts anew.
  updated_at      timestamp NOT NULL
);

-- notification_deliveries records what each channel was told about, so that it is only
-- told once.
CREATE TABLE IF NOT EXISTS notification_deliveries (
  rule            text NOT NULL,
  channel         text NOT NULL,
  -- key identifies what is told, such as the url of a pull request, or a hash of a url too
  -- long to be indexed.
  key             text NOT NULL,
  -- attempts counts the failed attempts, and last_error is why the last one failed.
  attempts        integer NOT NULL DEFAULT 0,
  last_error      text NOT NULL DEFAULT '',
  next_attempt_at timestamp NOT NULL,
  -- sent_at is null until the channel accepts the message. It is also set on what
  -- needs no message, such as what a new rule already matches.
  sent_at         timestamp,
  created_at      timestamp NOT NULL,
  -- updated_at is refreshed as long as the rule matches the key.
  updated_at      timestamp NOT NULL,
  PRIMARY KEY (rule, channel, key)
);

CREATE INDEX IF NOT EXISTS idx_notification_deliveries_updated_at
ON notification_deliveries (updated_at);

COMMIT;
