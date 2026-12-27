package server

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/sirupsen/logrus"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/model"
)

// ListInventoryPackagesResponse lists package versions of the inventory.
type ListInventoryPackagesResponse struct {
	// Packages lists the package versions of the requested page.
	Packages []model.InventoryPackage `json:"packages"`
	// TotalCount counts the package versions matching the request, across every page.
	TotalCount int `json:"total_count"`
}

// GetInventoryPackageResponse is a package version along with where it is used.
type GetInventoryPackageResponse struct {
	// Package is the package version.
	Package model.InventoryPackage `json:"package"`
	// SCMs lists the scms handling the package version, the most recently found first,
	// each with the pipelines handling it.
	SCMs []model.InventorySCMUsage `json:"scms"`
}

// SearchInventoryUsagesResponse lists where package versions are used.
type SearchInventoryUsagesResponse struct {
	// Usages lists the usages of the requested page.
	Usages []model.InventoryUsage `json:"usages"`
	// TotalCount counts the usages matching the request, across every page.
	TotalCount int `json:"total_count"`
}

// inventorySearchWindow holds the time range and the pagination of an inventory search.
type inventorySearchWindow struct {
	// StartTime and EndTime only keep what a report found within that range.
	// Time format is RFC3339: 2006-01-02T15:04:05Z07:00
	StartTime string `json:"start_time,omitempty"`
	EndTime   string `json:"end_time,omitempty"`
	// Limit is the maximum number of results to return, unset returns them all.
	Limit int `json:"limit,omitempty"`
	// Page is the page number for pagination, starting at 1.
	Page int `json:"page,omitempty"`
}

func (w inventorySearchWindow) validate() error {
	if err := validateTimeRangeParams(w.StartTime, w.EndTime); err != nil {
		return err
	}
	if w.Limit < 0 || w.Page < 0 {
		return errors.New(ErrInvalidPaginationParams + ": limit and page must not be negative")
	}
	if w.Limit > maxPaginationLimit {
		return fmt.Errorf("%s: limit exceeds maximum of %d", ErrInvalidPaginationParams, maxPaginationLimit)
	}
	return nil
}

func (w inventorySearchWindow) window() inventorySearchWindow { return w }

// bindInventorySearch binds the JSON body of a search into req and validates its window,
// answering 400 and returning false when either fails.
func bindInventorySearch(c *gin.Context, req interface{ window() inventorySearchWindow }) bool {
	err := c.ShouldBindJSON(req)
	if err == nil {
		err = req.window().validate()
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, DefaultResponseModel{Err: err.Error()})
		return false
	}
	return true
}

// SearchInventoryPackagesRequest holds the filters used to search package versions.
type SearchInventoryPackagesRequest struct {
	// Purl only keeps the versions of that package, such as "pkg:docker/library/nginx".
	Purl string `json:"purl,omitempty"`
	// Types only keeps the packages of these purl types, such as "docker".
	Types []string `json:"types,omitempty"`
	// Name only keeps the packages whose name contains it, case ignored, such as "nginx"
	// for pkg:docker/library/nginx. The purl type and qualifiers are not part of the name.
	Name string `json:"name,omitempty"`
	// Version only keeps that version. A leading "v" in front of a digit is ignored.
	Version string `json:"version,omitempty"`
	// Skipped only keeps the skipped package versions when true, the others when false.
	// Unset does not filter anything out.
	Skipped *bool `json:"skipped,omitempty"`
	// Role only keeps the package versions with an "available" or an "in_use" usage.
	Role string `json:"role,omitempty"`
	// ScmID only keeps the package versions used by that scm.
	ScmID string `json:"scmid,omitempty"`
	// ScmIDs adds more scms to scmid: the package versions used by any of them are kept.
	// "none" adds the package versions used by pipelines running without scm.
	ScmIDs []string `json:"scmids,omitempty"`
	// Repositories keeps every branch of these repository urls, alongside scmid and
	// scmids, such as "https://github.com/updatecli/udash.git".
	Repositories []string `json:"repositories,omitempty"`
	// PipelineID only keeps the package versions handled by that pipeline.
	PipelineID string `json:"pipeline_id,omitempty"`
	inventorySearchWindow
}

// SearchInventoryUsagesRequest holds the filters used to search where packages are used.
type SearchInventoryUsagesRequest struct {
	// Purl is the package to look for, such as "pkg:docker/library/nginx".
	Purl string `json:"purl" binding:"required"`
	// Version only keeps that version. A leading "v" in front of a digit is ignored.
	Version string `json:"version,omitempty"`
	// Role only keeps the "available" or the "in_use" usages.
	Role string `json:"role,omitempty"`
	// ScmID only keeps the usages of that scm.
	ScmID string `json:"scmid,omitempty"`
	// ScmIDs adds more scms to scmid: the usages of any of them are kept. "none" adds
	// the usages of pipelines running without scm.
	ScmIDs []string `json:"scmids,omitempty"`
	// Repositories keeps every branch of these repository urls, alongside scmid and
	// scmids, such as "https://github.com/updatecli/udash.git".
	Repositories []string `json:"repositories,omitempty"`
	// PipelineID only keeps the usages of that pipeline.
	PipelineID string `json:"pipeline_id,omitempty"`
	inventorySearchWindow
}

// SearchInventorySCMPackagesRequest holds the filters used to search the packages by scm.
type SearchInventorySCMPackagesRequest struct {
	// Purl only keeps that package, such as "pkg:docker/library/nginx".
	Purl string `json:"purl,omitempty"`
	// Types only keeps the packages of these purl types, such as "docker".
	Types []string `json:"types,omitempty"`
	// Name only keeps the packages whose name contains it, case ignored, such as "nginx"
	// for pkg:docker/library/nginx. The purl type and qualifiers are not part of the name.
	Name string `json:"name,omitempty"`
	// ScmID only keeps that scm.
	ScmID string `json:"scmid,omitempty"`
	// ScmIDs adds more scms to scmid: any of them is kept. "none" adds the rows of
	// pipelines running without scm.
	ScmIDs []string `json:"scmids,omitempty"`
	// Repositories keeps every branch of these repository urls, alongside scmid and
	// scmids, such as "https://github.com/updatecli/udash.git".
	Repositories []string `json:"repositories,omitempty"`
	// PipelineID only reads what that pipeline found.
	PipelineID string `json:"pipeline_id,omitempty"`
	// Version only keeps the rows where that version is in use or available. Every
	// version of a kept row is still returned.
	Version string `json:"version,omitempty"`
	// Role only keeps the rows with an "available" or an "in_use" version matching the
	// other filters.
	Role string `json:"role,omitempty"`
	// Skipped, when true, only keeps the rows where a matching version is skipped. When
	// false, it only keeps the rows where none is.
	Skipped *bool `json:"skipped,omitempty"`
	// Outdated, when true, only keeps the rows where a pipeline uses another version than
	// the one its source found. When false, it only keeps the rows where none does.
	Outdated *bool `json:"outdated,omitempty"`
	inventorySearchWindow
}

func (r SearchInventorySCMPackagesRequest) params() database.SearchInventorySCMPackagesParams {
	return database.SearchInventorySCMPackagesParams{
		Purl:         r.Purl,
		Types:        r.Types,
		Name:         r.Name,
		ScmID:        r.ScmID,
		ScmIDs:       r.ScmIDs,
		Repositories: r.Repositories,
		PipelineID:   r.PipelineID,
		StartTime:    r.StartTime,
		EndTime:      r.EndTime,
		Version:      r.Version,
		Role:         r.Role,
		Skipped:      r.Skipped,
		Outdated:     r.Outdated,
		Limit:        capLimit(r.Limit),
		Page:         r.Page,
	}
}

// ListInventoryTypesResponse lists the ecosystems of the inventory.
type ListInventoryTypesResponse struct {
	// Types lists the purl types, in alphabetical order.
	Types []model.InventoryType `json:"types"`
}

// SearchInventoryPurlsRequest holds the filters used to search packages, each with the
// scms handling it.
type SearchInventoryPurlsRequest struct {
	SearchInventorySCMPackagesRequest
	// SCMLimit is the maximum number of scms returned per package, 5 when unset.
	SCMLimit int `json:"scm_limit,omitempty"`
}

// SearchInventoryPurlsResponse lists packages, each with the scms handling it.
type SearchInventoryPurlsResponse struct {
	// Purls lists the packages of the requested page.
	Purls []model.InventoryPurl `json:"purls"`
	// TotalCount counts the packages matching the request, across every page.
	TotalCount int `json:"total_count"`
}

// SearchInventorySCMPackagesResponse lists the packages by scm.
type SearchInventorySCMPackagesResponse struct {
	// SCMPackages lists the rows of the requested page.
	SCMPackages []model.InventorySCMPackage `json:"scm_packages"`
	// TotalCount counts the rows matching the request, across every page.
	TotalCount int `json:"total_count"`
}

// UpdateInventoryPackageRequest changes a package version.
type UpdateInventoryPackageRequest struct {
	// Skipped marks the package version as not to be used, or clears the mark.
	Skipped *bool `json:"skipped" binding:"required"`
	// Reason explains why the package version is skipped. It is ignored when clearing
	// the mark.
	Reason string `json:"reason,omitempty"`
}

// respondWithInventoryError answers a failed inventory request.
func respondWithInventoryError(c *gin.Context, err error) {
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, DefaultResponseModel{Err: ErrPackageNotFound})
		return
	}

	respondWithError(c, err)
}

// ListInventoryPackages lists the package versions of the inventory
// @Summary List inventory packages
// @Description List the package versions handled by the pipelines, identified by their versionless package URL (purl) and their version, the most recently found first
// @Tags Inventory
// @Produce json
// @Param purl query string false "Only keep the versions of that package, such as pkg:docker/library/nginx"
// @Param name query string false "Only keep the packages whose name contains it, case ignored, such as nginx"
// @Param version query string false "Only keep that version"
// @Param skipped query bool false "Only keep the skipped package versions, or the others"
// @Param limit query string false "Limit the number of package versions returned"
// @Param page query string false "Page number for pagination, default is 1"
// @Success 200 {object} ListInventoryPackagesResponse
// @Failure 400 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/inventory/packages [get]
func ListInventoryPackages(c *gin.Context) {
	limit, page, err := getPaginationParamFromURLQuery(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, DefaultResponseModel{Err: ErrInvalidPaginationParams + ": " + err.Error()})
		return
	}

	params := database.SearchInventoryPackagesParams{
		Purl:    c.Query("purl"),
		Name:    c.Query("name"),
		Version: c.Query("version"),
		Limit:   limit,
		Page:    page,
	}

	if value := c.Query("skipped"); value != "" {
		skipped, err := strconv.ParseBool(value)
		if err != nil {
			c.JSON(http.StatusBadRequest, DefaultResponseModel{Err: "invalid skipped parameter"})
			return
		}
		params.Skipped = &skipped
	}

	searchInventoryPackages(c, params)
}

// SearchInventoryPackages searches the package versions of the inventory
// @Summary Search inventory packages
// @Description Search the package versions handled by the pipelines, the most recently found first
// @Tags Inventory
// @Accept json
// @Produce json
// @Param body body SearchInventoryPackagesRequest true "Package filters"
// @Success 200 {object} ListInventoryPackagesResponse
// @Failure 400 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/inventory/packages/search [post]
func SearchInventoryPackages(c *gin.Context) {
	req := SearchInventoryPackagesRequest{}
	if !bindInventorySearch(c, &req) {
		return
	}

	searchInventoryPackages(c, database.SearchInventoryPackagesParams{
		Purl:         req.Purl,
		Types:        req.Types,
		Name:         req.Name,
		Version:      req.Version,
		Skipped:      req.Skipped,
		Role:         req.Role,
		ScmID:        req.ScmID,
		ScmIDs:       req.ScmIDs,
		Repositories: req.Repositories,
		PipelineID:   req.PipelineID,
		StartTime:    req.StartTime,
		EndTime:      req.EndTime,
		Limit:        capLimit(req.Limit),
		Page:         req.Page,
	})
}

func searchInventoryPackages(c *gin.Context, params database.SearchInventoryPackagesParams) {
	packages, totalCount, err := database.SearchInventoryPackages(c, params)
	if err != nil {
		logrus.Errorf("searching inventory packages: %s", err)
		respondWithError(c, err)
		return
	}

	c.JSON(http.StatusOK, ListInventoryPackagesResponse{
		Packages:   packages,
		TotalCount: totalCount,
	})
}

// GetInventoryPackage returns a package version along with the scms and pipelines using it
// @Summary Get an inventory package
// @Description Get a package version, along with the scms using it and, for each of them, the pipelines handling it
// @Tags Inventory
// @Produce json
// @Param id path string true "Package ID"
// @Success 200 {object} GetInventoryPackageResponse
// @Failure 400 {object} DefaultResponseModel
// @Failure 404 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/inventory/packages/{id} [get]
func GetInventoryPackage(c *gin.Context) {
	id := c.Param("id")

	pkg, err := database.GetInventoryPackage(c, id)
	if err != nil {
		logrus.Errorf("getting inventory package: %s", err)
		respondWithInventoryError(c, err)
		return
	}

	usages, _, err := database.SearchInventoryUsages(c, database.SearchInventoryUsagesParams{PackageID: id})
	if err != nil {
		logrus.Errorf("getting inventory package usages: %s", err)
		respondWithError(c, err)
		return
	}

	c.JSON(http.StatusOK, GetInventoryPackageResponse{
		Package: *pkg,
		SCMs:    database.GroupInventoryUsagesBySCM(usages),
	})
}

// UpdateInventoryPackage marks a package version as skipped, or clears the mark
// @Summary Update an inventory package
// @Description Mark a package version as not to be used, or clear the mark. Who marked it is recorded.
// @Tags Inventory
// @Accept json
// @Produce json
// @Param id path string true "Package ID"
// @Param body body UpdateInventoryPackageRequest true "Package changes"
// @Success 200 {object} model.InventoryPackage
// @Failure 400 {object} DefaultResponseModel
// @Failure 401 {object} DefaultResponseModel
// @Failure 403 {object} DefaultResponseModel
// @Failure 404 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/inventory/packages/{id} [patch]
func UpdateInventoryPackage(c *gin.Context) {
	req := UpdateInventoryPackageRequest{}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, DefaultResponseModel{Err: err.Error()})
		return
	}

	pkg, err := database.SetInventoryPackageSkipped(c, c.Param("id"), *req.Skipped, req.Reason, acknowledgerFromContext(c), time.Now().UTC())
	if err != nil {
		logrus.Errorf("updating inventory package: %s", err)
		respondWithInventoryError(c, err)
		return
	}

	c.JSON(http.StatusOK, pkg)
}

// DeleteInventoryPackage removes a package version and its usages from the inventory
// @Summary Delete an inventory package
// @Description Delete a package version along with its usages. The next report finding it adds it back.
// @Tags Inventory
// @Produce json
// @Param id path string true "Package ID"
// @Success 204
// @Failure 400 {object} DefaultResponseModel
// @Failure 401 {object} DefaultResponseModel
// @Failure 403 {object} DefaultResponseModel
// @Failure 404 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/inventory/packages/{id} [delete]
func DeleteInventoryPackage(c *gin.Context) {
	if err := database.DeleteInventoryPackage(c, c.Param("id")); err != nil {
		logrus.Errorf("deleting inventory package: %s", err)
		respondWithInventoryError(c, err)
		return
	}

	c.Status(http.StatusNoContent)
}

// SearchInventoryUsages searches where a package is used
// @Summary Search inventory usages
// @Description Search the scms and pipelines handling a package, or a version of it, and when a report last found them
// @Tags Inventory
// @Accept json
// @Produce json
// @Param body body SearchInventoryUsagesRequest true "Usage filters"
// @Success 200 {object} SearchInventoryUsagesResponse
// @Failure 400 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/inventory/usages/search [post]
func SearchInventoryUsages(c *gin.Context) {
	req := SearchInventoryUsagesRequest{}
	if !bindInventorySearch(c, &req) {
		return
	}

	usages, totalCount, err := database.SearchInventoryUsages(c, database.SearchInventoryUsagesParams{
		Purl:         req.Purl,
		Version:      req.Version,
		Role:         req.Role,
		ScmID:        req.ScmID,
		ScmIDs:       req.ScmIDs,
		Repositories: req.Repositories,
		PipelineID:   req.PipelineID,
		StartTime:    req.StartTime,
		EndTime:      req.EndTime,
		Limit:        capLimit(req.Limit),
		Page:         req.Page,
	})
	if err != nil {
		logrus.Errorf("searching inventory usages: %s", err)
		respondWithError(c, err)
		return
	}

	c.JSON(http.StatusOK, SearchInventoryUsagesResponse{
		Usages:     usages,
		TotalCount: totalCount,
	})
}

// SearchInventorySCMPackages searches the packages by scm
// @Summary Search inventory packages by scm
// @Description Search the packages each scm handles, one row per package and scm, with the versions found in use there next to the versions found available, ordered by package then repository
// @Tags Inventory
// @Accept json
// @Produce json
// @Param body body SearchInventorySCMPackagesRequest true "Filters"
// @Success 200 {object} SearchInventorySCMPackagesResponse
// @Failure 400 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/inventory/scms/search [post]
func SearchInventorySCMPackages(c *gin.Context) {
	req := SearchInventorySCMPackagesRequest{}
	if !bindInventorySearch(c, &req) {
		return
	}

	rows, totalCount, err := database.SearchInventorySCMPackages(c, req.params())
	if err != nil {
		logrus.Errorf("searching inventory packages by scm: %s", err)
		respondWithError(c, err)
		return
	}

	c.JSON(http.StatusOK, SearchInventorySCMPackagesResponse{
		SCMPackages: rows,
		TotalCount:  totalCount,
	})
}

// ListInventoryTypes lists the package types of the inventory
// @Summary List inventory package types
// @Description List the purl types of the inventory, such as docker or golang, each with how many packages it holds, versions aside
// @Tags Inventory
// @Produce json
// @Success 200 {object} ListInventoryTypesResponse
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/inventory/types [get]
func ListInventoryTypes(c *gin.Context) {
	types, err := database.ListInventoryTypes(c)
	if err != nil {
		logrus.Errorf("listing inventory types: %s", err)
		respondWithError(c, err)
		return
	}

	c.JSON(http.StatusOK, ListInventoryTypesResponse{Types: types})
}

// defaultSCMLimit is how many scms a package lists when a search does not say.
const defaultSCMLimit = 5

// SearchInventoryPurls searches packages, each with the scms handling it
// @Summary Search inventory packages with their scms
// @Description Search the packages, versions aside, ordered by purl. Each lists its first scms with the versions found in use there next to the versions found available, and a summary of every matching scm: how many there are, how many are behind, and how many find each version.
// @Tags Inventory
// @Accept json
// @Produce json
// @Param body body SearchInventoryPurlsRequest true "Filters"
// @Success 200 {object} SearchInventoryPurlsResponse
// @Failure 400 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/inventory/purls/search [post]
func SearchInventoryPurls(c *gin.Context) {
	req := SearchInventoryPurlsRequest{}
	if !bindInventorySearch(c, &req) {
		return
	}

	if req.SCMLimit < 0 || req.SCMLimit > maxPaginationLimit {
		c.JSON(http.StatusBadRequest, DefaultResponseModel{Err: fmt.Sprintf("scm_limit must be between 0 and %d", maxPaginationLimit)})
		return
	}
	if req.SCMLimit == 0 {
		req.SCMLimit = defaultSCMLimit
	}

	purls, totalCount, err := database.SearchInventoryPurls(c, database.SearchInventoryPurlsParams{
		SearchInventorySCMPackagesParams: req.params(),
		SCMLimit:                         req.SCMLimit,
	})
	if err != nil {
		logrus.Errorf("searching inventory packages with their scms: %s", err)
		respondWithError(c, err)
		return
	}

	c.JSON(http.StatusOK, SearchInventoryPurlsResponse{
		Purls:      purls,
		TotalCount: totalCount,
	})
}
