package server

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"
	"github.com/updatecli/udash/pkg/database"
	"github.com/updatecli/udash/pkg/model"
)

// ListSCMsResponse represents the response for the ListSCMs endpoint.
type ListSCMsResponse struct {
	// SCMs is a list of SCMs.
	SCMs []model.SCM `json:"scms"`
	// TotalCount is the total number of SCMs matching the query.
	TotalCount int `json:"total_count"`
}

// SearchSCMsRequest represents the filters used to search SCM records.
type SearchSCMsRequest struct {
	// ScmID is the ID of the SCM to filter by.
	ScmID string `json:"scmid"`
	// ScmIDs adds more scms to scmid: any of them is returned.
	ScmIDs []string `json:"scmids,omitempty"`
	// Repositories returns the scms of any of these repository urls, alongside url.
	Repositories []string `json:"repositories,omitempty"`
	// StartTime is the start time for the time range filter.
	// Time format is RFC3339: 2006-01-02T15:04:05Z07:00
	StartTime string `json:"start_time"`
	// EndTime is the end time for the time range filter.
	// Time format is RFC3339: 2006-01-02T15:04:05Z07:00
	EndTime string `json:"end_time"`
	// Labels filters SCM summaries by report labels.
	Labels map[string]string `json:"labels,omitempty"`
	// Results filters SCM summaries by pipeline result, such as "✔", "✗", "⚠" or
	// "-". An empty list does not filter anything out.
	Results []string `json:"results,omitempty"`
	// OpenAction filters SCM summaries by whether a pipeline carries an action left open,
	// such as a pull request still waiting to be merged. This is optional: unset does not
	// filter anything out, true only keeps the pipelines with an open action and false only
	// the ones without.
	OpenAction *bool `json:"open_action,omitempty"`
	// Purl summarizes only the pipelines handling that package now, according to the
	// package inventory, such as "pkg:docker/library/nginx".
	Purl string `json:"purl,omitempty"`
	// Version narrows purl down to the pipelines using that version of the package.
	Version string `json:"version,omitempty"`
	// URL is the SCM URL to filter by.
	URL string `json:"url,omitempty"`
	// Branch is the SCM branch to filter by.
	Branch string `json:"branch,omitempty"`
	// Summary indicates if the response should contain SCM summary data.
	Summary bool `json:"summary,omitempty"`
	// Limit is the maximum number of SCMs to return.
	Limit int `json:"limit,omitempty"`
	// Page is the page number for pagination.
	Page int `json:"page,omitempty"`
}

// SearchSCMs searches SCMs using JSON filters.
// @Summary Search SCMs
// @Description Search SCM data using JSON filters. When summary is true, the response contains SCM summary data for all matching SCMs.
// @Tags SCMs
// @Accept json
// @Produce json
// @Param body body SearchSCMsRequest true "SCM search filters"
// @Success 200 {object} ListSCMsResponse
// @Failure 400 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/pipeline/scms/search [post]
func SearchSCMs(c *gin.Context) {
	queryParams := SearchSCMsRequest{}

	if err := c.ShouldBindJSON(&queryParams); err != nil {
		logrus.Errorf("failed to read json body: %s", err)
		c.JSON(http.StatusBadRequest, DefaultResponseModel{
			Err: err.Error(),
		})
		return
	}

	if !checkPageLimit(c, &queryParams.Limit) {
		return
	}

	if err := validateTimeRangeParams(queryParams.StartTime, queryParams.EndTime); err != nil {
		c.JSON(http.StatusBadRequest, DefaultResponseModel{
			Err: err.Error(),
		})
		return
	}

	rows, totalCount, err := getSCMRows(c, queryParams)
	if err != nil {
		logrus.Errorf("searching for scms: %s", err)
		respondWithError(c, err)

		return
	}

	if queryParams.Summary {
		findSCMSummary(c, findSCMSummaryParams{
			ScmRows:    rows,
			TotalCount: totalCount,
			StartTime:  queryParams.StartTime,
			EndTime:    queryParams.EndTime,
			Labels:     queryParams.Labels,
			Results:    queryParams.Results,
			OpenAction: queryParams.OpenAction,
			Purl:       queryParams.Purl,
			Version:    queryParams.Version,
		})
		return
	}

	c.JSON(http.StatusOK, ListSCMsResponse{
		SCMs:       rows,
		TotalCount: totalCount,
	})
}

// ListSCMs returns a list of SCMs from the database.
// @Summary List SCMs
// @Description List SCMs data from the database
// @Tags SCMs
// @Param scmid query []string false "ID of the SCM, repeat it for several" collectionFormat(multi)
// @Param url query string false "URL of the SCM"
// @Param branch query string false "Branch of the SCM"
// @Param summary query bool false "Return a summary of the SCMs"
// @Param limit query string false "Limit the number of reports returned, default and maximum is 1000"
// @Param page query string false "Page number for pagination, default is 1"
// @Param start_time query string false "Start time for filtering SCMs (RFC3339 format)"
// @Param end_time query string false "End time for filtering SCMs (RFC3339 format)"
// @Success 200 {object} ListSCMsResponse
// @Failure 400 {object} DefaultResponseModel
// @Failure 500 {object} DefaultResponseModel
// @Router /api/v1beta1/pipeline/scms [get]
func ListSCMs(c *gin.Context) {
	queryValues := c.Request.URL.Query()
	summaryValue := queryValues.Get("summary")

	summary := false
	if summaryValue != "" {
		parsedSummary, err := strconv.ParseBool(summaryValue)
		if err != nil {
			c.JSON(http.StatusBadRequest, DefaultResponseModel{
				Err: ErrInvalidSummaryParam,
			})
			return
		}

		summary = parsedSummary
	}

	limit, page, err := getPaginationParamFromURLQuery(c)
	if err != nil {
		logrus.Errorf("getting pagination params: %s", err)
		c.JSON(http.StatusBadRequest, DefaultResponseModel{
			Err: ErrInvalidPaginationParams + ": " + err.Error(),
		})
		return
	}

	startTime := queryValues.Get("start_time")
	endTime := queryValues.Get("end_time")

	if err := validateTimeRangeParams(startTime, endTime); err != nil {
		c.JSON(http.StatusBadRequest, DefaultResponseModel{
			Err: err.Error(),
		})
		return
	}

	rows, totalCount, err := getSCMRows(c, SearchSCMsRequest{
		ScmIDs:    queryValues["scmid"],
		URL:       queryValues.Get("url"),
		Branch:    queryValues.Get("branch"),
		StartTime: startTime,
		EndTime:   endTime,
		Summary:   summary,
		Limit:     limit,
		Page:      page,
	})
	if err != nil {
		logrus.Errorf("searching for scms: %s", err)
		respondWithError(c, err)

		return
	}

	if summary {
		findSCMSummary(c, findSCMSummaryParams{
			ScmRows:    rows,
			TotalCount: totalCount,
			StartTime:  queryValues.Get("start_time"),
			EndTime:    queryValues.Get("end_time"),
			Labels:     map[string]string{},
		})
		return
	}

	c.JSON(http.StatusOK, ListSCMsResponse{
		SCMs:       rows,
		TotalCount: totalCount,
	})
}

func getSCMRows(c *gin.Context, params SearchSCMsRequest) ([]model.SCM, int, error) {
	limit := params.Limit
	page := params.Page
	if params.Summary {
		limit = 0
		page = 0
	}

	return database.GetSCM(c, database.GetSCMParams{
		ID:     params.ScmID,
		IDs:    params.ScmIDs,
		URLs:   params.Repositories,
		URL:    params.URL,
		Branch: params.Branch,
		// An scm which saw no report during the requested range has nothing to show for
		// it, so the range narrows the listing itself and not only the summary built
		// from it.
		StartTime: params.StartTime,
		EndTime:   params.EndTime,
		Limit:     limit,
		Page:      page,
	})
}

// FindSCMSummaryResponse represents the response for the FindSCMSummary endpoint.
type FindSCMSummaryResponse struct {
	TotalCount int                                  `json:"total_count"`
	Data       map[string]database.SCMBranchDataset `json:"data"`
}

// findSCMSummaryParams contains the filters applied to a git repositories summary.
type findSCMSummaryParams struct {
	// ScmRows are the SCMs to summarize.
	ScmRows []model.SCM
	// TotalCount is the number of SCMs matching the search, before pagination.
	TotalCount int
	// StartTime and EndTime define the time range the reports are summarized over.
	StartTime string
	EndTime   string
	// Labels restricts the summary to the reports matching those labels.
	Labels map[string]string
	// Results restricts the summary to the pipelines whose result is one of them. An empty
	// list does not filter anything out.
	Results []string
	// OpenAction restricts the summary to the pipelines which carry an open action, or to
	// the ones which do not. A nil value does not filter anything out.
	OpenAction *bool
	// Purl and Version restrict the summary to the pipelines handling that package, or
	// that version of it.
	Purl    string
	Version string
}

// findSCMSummary returns a summary of all git repositories detected.
func findSCMSummary(c *gin.Context, params findSCMSummaryParams) {
	var data map[string]database.SCMBranchDataset

	dataset, err := database.GetSCMSummary(database.GetSCMSummaryParams{
		Ctx:                    c,
		ScmRows:                params.ScmRows,
		TotalCount:             params.TotalCount,
		MonitoringDurationDays: monitoringDurationDays,
		StartTime:              params.StartTime,
		EndTime:                params.EndTime,
		Labels:                 params.Labels,
		Results:                params.Results,
		OpenAction:             params.OpenAction,
		Purl:                   params.Purl,
		Version:                params.Version,
	})
	if err != nil {
		logrus.Errorf("getting scm summary failed: %s", err)
		respondWithError(c, err)
		return
	}

	if dataset != nil {
		data = dataset.Data
	}

	c.JSON(http.StatusOK, FindSCMSummaryResponse{
		Data:       data,
		TotalCount: params.TotalCount,
	})
}
