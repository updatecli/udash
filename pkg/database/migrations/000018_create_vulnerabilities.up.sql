BEGIN;

-- vulnerabilities holds the advisories reported against the package versions of the
-- inventory, as each vulnerability database reports them.
--
-- source names the vulnerability database the record comes from, such as "osv.dev".
-- An advisory known to several databases has one row per database, so that none of
-- them overwrites what another one says. They are tied together by their id and aliases.
--
-- The timestamps hold the UTC wall clock, like pipelineReports.
CREATE TABLE IF NOT EXISTS vulnerabilities (
  source       text NOT NULL,
  -- id is the identifier the source gives, such as GHSA-xxxx-xxxx-xxxx or GO-2024-0001.
  id           text NOT NULL,
  -- source_url is the page of the advisory at its source.
  source_url   text NOT NULL DEFAULT '',
  -- aliases lists the identifiers of the same advisory elsewhere, such as its CVE.
  aliases      text[] NOT NULL DEFAULT '{}',
  summary      text NOT NULL DEFAULT '',
  details      text NOT NULL DEFAULT '',
  -- severity is one of critical, high, medium, low or unknown.
  severity     text NOT NULL DEFAULT 'unknown'
               CHECK (severity IN ('critical', 'high', 'medium', 'low', 'unknown')),
  cvss_score   numeric(3, 1),
  cvss_vector  text NOT NULL DEFAULT '',
  -- affected lists the packages the advisory covers, with the versions fixing it, as
  -- the source reports them. It lets a package found later be linked without fetching
  -- the advisory again.
  affected     jsonb NOT NULL DEFAULT '[]',
  "references" jsonb NOT NULL DEFAULT '[]',
  published_at timestamp,
  -- modified_at is when the source last changed the advisory.
  modified_at  timestamp,
  withdrawn_at timestamp,
  created_at   timestamp NOT NULL DEFAULT now(),
  updated_at   timestamp NOT NULL DEFAULT now(),
  PRIMARY KEY (source, id)
);

-- A lookup by CVE matches the id or any of the aliases.
CREATE INDEX IF NOT EXISTS idx_vulnerabilities_id ON vulnerabilities (id);
CREATE INDEX IF NOT EXISTS idx_vulnerabilities_aliases ON vulnerabilities USING GIN (aliases);

-- inventory_package_vulnerabilities links a package version to the advisories a source
-- reports against it.
CREATE TABLE IF NOT EXISTS inventory_package_vulnerabilities (
  package_id       uuid NOT NULL REFERENCES inventory_packages(id) ON DELETE CASCADE,
  source           text NOT NULL,
  vulnerability_id text NOT NULL,
  -- fixed_versions lists the versions of the package fixing the advisory.
  fixed_versions   text[] NOT NULL DEFAULT '{}',
  -- created_at is when the source reported the advisory against the version first.
  created_at       timestamp NOT NULL DEFAULT now(),
  updated_at       timestamp NOT NULL DEFAULT now(),
  PRIMARY KEY (package_id, source, vulnerability_id),
  FOREIGN KEY (source, vulnerability_id) REFERENCES vulnerabilities(source, id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_inventory_package_vulnerabilities_vulnerability
ON inventory_package_vulnerabilities (source, vulnerability_id);

-- inventory_package_scans records when a source was last asked about a package version,
-- which tells what to scan next.
CREATE TABLE IF NOT EXISTS inventory_package_scans (
  package_id uuid NOT NULL REFERENCES inventory_packages(id) ON DELETE CASCADE,
  source     text NOT NULL,
  -- error is why the source could not tell about the package version, empty on success.
  error      text NOT NULL DEFAULT '',
  created_at timestamp NOT NULL DEFAULT now(),
  -- updated_at is when the source was last asked.
  updated_at timestamp NOT NULL DEFAULT now(),
  PRIMARY KEY (package_id, source)
);

CREATE INDEX IF NOT EXISTS idx_inventory_package_scans_source_updated_at
ON inventory_package_scans (source, updated_at);

COMMIT;
