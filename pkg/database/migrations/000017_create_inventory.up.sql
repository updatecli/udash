BEGIN;

-- The package inventory lists every package version, identified by its versionless
-- package URL (purl) and its version, which Updatecli reports handle.
--
-- A row exists once per purl and version. The decisions taken on a package version,
-- such as skipping it, are stored here, so they apply wherever it is used.
--
-- The timestamps hold the UTC wall clock, like pipelineReports.
CREATE TABLE IF NOT EXISTS inventory_packages (
  id                      uuid PRIMARY KEY DEFAULT uuid_generate_v4(),
  -- purl is canonical and versionless, such as pkg:docker/library/nginx.
  purl                    text NOT NULL,
  -- version is normalised: a leading "v" in front of a digit is dropped.
  version                 text NOT NULL,
  skipped                 boolean NOT NULL DEFAULT false,
  skipped_reason          text NOT NULL DEFAULT '',
  skipped_by              text NOT NULL DEFAULT '',
  skipped_at              timestamp,
  created_at              timestamp NOT NULL DEFAULT now(),
  updated_at              timestamp NOT NULL DEFAULT now(),
  -- last_pipeline_report_at is the creation date of the last report which found it.
  last_pipeline_report_at timestamp NOT NULL,
  CONSTRAINT inventory_packages_purl_version_unique UNIQUE (purl, version)
);

CREATE INDEX IF NOT EXISTS idx_inventory_packages_last_pipeline_report_at
ON inventory_packages (last_pipeline_report_at);

-- inventory_usages links a package version to the pipelines, and the scms of these
-- pipelines, which handle it. A package version used by several scms has one row per scm.
--
-- role tells how the pipeline handles it:
--   * available: the version a source found, such as the latest release
--   * in_use: the version a target found in the scm before updating it
CREATE TABLE IF NOT EXISTS inventory_usages (
  package_id              uuid NOT NULL REFERENCES inventory_packages(id) ON DELETE CASCADE,
  role                    text NOT NULL CHECK (role IN ('available', 'in_use')),
  pipeline_id             text NOT NULL,
  -- scm_id is null for a pipeline running without scm. scms.id is not a primary key,
  -- so nothing enforces the reference, like for pipelineReports.target_db_scm_ids.
  scm_id                  uuid,
  -- last_report_id is the last report which found it.
  last_report_id          uuid NOT NULL,
  created_at              timestamp NOT NULL DEFAULT now(),
  updated_at              timestamp NOT NULL DEFAULT now(),
  last_pipeline_report_at timestamp NOT NULL,
  CONSTRAINT inventory_usages_unique UNIQUE NULLS NOT DISTINCT (package_id, role, pipeline_id, scm_id)
);

CREATE INDEX IF NOT EXISTS idx_inventory_usages_scm_id ON inventory_usages (scm_id);
CREATE INDEX IF NOT EXISTS idx_inventory_usages_pipeline_id ON inventory_usages (pipeline_id);
-- Deleting a report looks up the usages it was the last to find.
CREATE INDEX IF NOT EXISTS idx_inventory_usages_last_report_id ON inventory_usages (last_report_id);
CREATE INDEX IF NOT EXISTS idx_inventory_usages_last_pipeline_report_at
ON inventory_usages (last_pipeline_report_at);

COMMIT;
