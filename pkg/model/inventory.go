package model

import (
	"time"

	"github.com/google/uuid"
)

// InventoryPackage is a package version handled by Updatecli pipelines, identified by
// its versionless package URL (purl) and its version.
type InventoryPackage struct {
	// ID is the unique identifier of the package version.
	ID uuid.UUID `json:"id"`
	// Purl is the canonical, versionless package URL, such as pkg:docker/library/nginx.
	Purl string `json:"purl"`
	// Version is the normalised version: a leading "v" in front of a digit is dropped.
	Version string `json:"version"`
	// Skipped tells whether the package version is marked as not to be used.
	Skipped bool `json:"skipped"`
	// SkippedReason explains why the package version is skipped.
	SkippedReason string `json:"skipped_reason,omitempty"`
	// SkippedBy is who marked the package version as skipped.
	SkippedBy string `json:"skipped_by,omitempty"`
	// SkippedAt is when the package version was marked as skipped.
	SkippedAt *time.Time `json:"skipped_at,omitempty"`
	// CreatedAt is when a report found the package version for the first time.
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt is when the row last changed.
	UpdatedAt time.Time `json:"updated_at"`
	// LastPipelineReportAt is the creation date of the last report which found it.
	LastPipelineReportAt time.Time `json:"last_pipeline_report_at"`
	// UsageCount counts the usages of the package version, it is only set by searches.
	UsageCount int `json:"usage_count"`
	// SCMCount counts the distinct scms using the package version, it is only set by searches.
	SCMCount int `json:"scm_count"`
	// Vulnerability is the status of the package version against the enabled vulnerability
	// databases. It is only set by searches, and only when one is enabled.
	Vulnerability *InventoryVulnerabilityStatus `json:"vulnerability,omitempty"`
}

// InventoryVulnerabilityStatus is what the enabled vulnerability databases tell about a
// package version.
type InventoryVulnerabilityStatus struct {
	// State is "affected", "clear" when a database knows no advisory, "pending" when none
	// was asked yet, "failed" when the ones asked could not tell, or "unsupported" when
	// none is asked about the version.
	State string `json:"state"`
	// Count counts the advisories affecting the version.
	Count int `json:"count,omitempty"`
	// Severity is the severity of the most severe of them.
	Severity string `json:"severity,omitempty"`
}

// InventoryUsage is a pipeline, and the scm of this pipeline, handling a package version.
type InventoryUsage struct {
	// PackageID is the identifier of the package version.
	PackageID uuid.UUID `json:"package_id"`
	// Purl is the package URL of the package version.
	Purl string `json:"purl"`
	// Version is the version of the package version.
	Version string `json:"version"`
	// Role is how the pipeline handles the package version: "available" for the version
	// a source found, "in_use" for the version a target found in the scm.
	Role string `json:"role"`
	// PipelineID identifies the pipeline.
	PipelineID string `json:"pipeline_id"`
	// PipelineName is the name of the pipeline in its last report.
	PipelineName string `json:"pipeline_name,omitempty"`
	// SCM is the scm of the pipeline, unset when the pipeline runs without scm.
	SCM *SCM `json:"scm,omitempty"`
	// LastReportID is the last report which found the package version.
	LastReportID uuid.UUID `json:"last_report_id"`
	// CreatedAt is when the pipeline handled the package version for the first time.
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt is when the row last changed.
	UpdatedAt time.Time `json:"updated_at"`
	// LastPipelineReportAt is the creation date of the last report which found it.
	LastPipelineReportAt time.Time `json:"last_pipeline_report_at"`
}

// InventorySCMUsage groups the usages of a package version by scm.
type InventorySCMUsage struct {
	// SCM is the scm, unset for the pipelines running without scm.
	SCM *SCM `json:"scm,omitempty"`
	// LastPipelineReportAt is the latest LastPipelineReportAt of its usages.
	LastPipelineReportAt time.Time `json:"last_pipeline_report_at"`
	// Usages lists the pipelines of the scm handling the package version.
	Usages []InventoryUsage `json:"usages"`
}

// InventorySCMPackage is a package as an scm handles it: the versions its pipelines
// found in use there, and the versions their sources found available.
type InventorySCMPackage struct {
	// Purl is the canonical, versionless package URL.
	Purl string `json:"purl"`
	// SCM is the scm, unset for the pipelines running without scm.
	SCM *SCM `json:"scm,omitempty"`
	// InUse lists the versions the pipelines found in use in the scm.
	InUse []InventoryPackage `json:"in_use"`
	// Available lists the versions the sources of these pipelines found.
	Available []InventoryPackage `json:"available"`
	// Outdated tells whether a pipeline found a version in use other than the one its
	// source found available.
	Outdated bool `json:"outdated"`
	// PipelineCount counts the pipelines handling the package in the scm.
	PipelineCount int `json:"pipeline_count"`
	// LastPipelineReportAt is the creation date of the last report which found it there.
	LastPipelineReportAt time.Time `json:"last_pipeline_report_at"`
}

// InventoryType is a purl type of the inventory, such as "docker": an ecosystem.
type InventoryType struct {
	// Type is the purl type, in lower case.
	Type string `json:"type"`
	// PackageCount counts the packages of that type, each version of a package once.
	PackageCount int `json:"package_count"`
}

// InventoryVersionSummary is a package version as a package summary lists it: how many
// of the package's repositories found it.
type InventoryVersionSummary struct {
	InventoryPackage
	// RepositoryCount counts the scms of the package, among those matching the search,
	// where a pipeline found the version in this role.
	RepositoryCount int `json:"repository_count"`
}

// InventoryPurl is a package, versions aside, with the scms handling it.
type InventoryPurl struct {
	// Purl is the canonical, versionless package URL.
	Purl string `json:"purl"`
	// SCMCount counts the scms handling the package, among those matching the search.
	SCMCount int `json:"scm_count"`
	// OutdatedCount counts those of these scms where a pipeline is behind.
	OutdatedCount int `json:"outdated_count"`
	// LastPipelineReportAt is the creation date of the last report which found it.
	LastPipelineReportAt time.Time `json:"last_pipeline_report_at"`
	// InUse lists the versions found in use, the most used first.
	InUse []InventoryVersionSummary `json:"in_use"`
	// Available lists the versions found available, the most found first.
	Available []InventoryVersionSummary `json:"available"`
	// SCMPackages lists the first scms handling the package, ordered by repository.
	SCMPackages []InventorySCMPackage `json:"scm_packages"`
}
