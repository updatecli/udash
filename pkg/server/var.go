package server

var (
	// monitoringDurationDays is the default number of days to search for reports.
	// By default we keep this number as low as possible as it directly affects the
	// performance of the database queries.
	// The goal is to minimize the impact in small environment
	monitoringDurationDays int = 7
	// maxMonitoringDurationDays is the largest number of days a summary query may span.
	// The time range itself is indexed but the aggregation runs over every matching row,
	// so a wide window means scanning most of the table.
	maxMonitoringDurationDays int = 366
	// maxPaginationLimit is the largest number of records a single page may return.
	maxPaginationLimit int = 1000
	// maxSummaryBuckets is the largest number of buckets a summary may return.
	// maxMonitoringDurationDays bounds how much of the table a summary scans, this bounds
	// how large its response gets: an hourly summary of a year is a cheap scan but would
	// return more than eight thousand entries.
	maxSummaryBuckets int = 1000
	// errMessageType is the key used in JSON responses to indicate an error message.
	errMessageType = "error"
	// successMessageType is used to indicate a successful operation in API responses.
	successMessageType = "success"
)

const (
	// ErrInvalidPaginationParams is the error message returned when pagination parameters are invalid.
	ErrInvalidPaginationParams = "invalid pagination parameters"
	// ErrInvalidSummaryParam is the error message returned when the summary parameter is invalid.
	ErrInvalidSummaryParam = "invalid summary parameter"
	// ErrInvalidKeyOnlyParam is the error message returned when the keyonly parameter is invalid.
	ErrInvalidKeyOnlyParam = "invalid keyonly parameter"
	// ErrInvalidLatestParam is the error message returned when the latest parameter is invalid.
	ErrInvalidLatestParam = "invalid latest parameter"
	// ErrInvalidDaysParam is the error message returned when the days parameter is out of range.
	ErrInvalidDaysParam = "invalid days parameter"
	// ErrInvalidTimeRangeParams is the error message returned when only one of the time range boundaries is provided.
	ErrInvalidTimeRangeParams = "both start_time and end_time must be provided"
	// ErrInvalidMetricParam is the error message returned when the requested summary metric is not supported.
	ErrInvalidMetricParam = "invalid metric parameter"
	// ErrInvalidGranularityParam is the error message returned when the requested summary granularity is not supported.
	ErrInvalidGranularityParam = "invalid granularity parameter"
	// ErrTimeRangeTooWide is the error message returned when the requested time range spans more
	// than maxMonitoringDurationDays days.
	ErrTimeRangeTooWide = "requested time range exceeds the maximum allowed span"
	// ErrInvalidHoursParam is the error message returned when the hours parameter is out of range.
	ErrInvalidHoursParam = "invalid hours parameter"
	// ErrConflictingWindowParams is the error message returned when both days and hours are provided.
	ErrConflictingWindowParams = "days and hours cannot be combined"
	// ErrTooManyBuckets is the error message returned when the requested time range and granularity
	// would produce more than maxSummaryBuckets entries.
	ErrTooManyBuckets = "requested time range and granularity produce too many buckets"
	ErrInvalidJWT     = "JWT is invalid"

	// ErrInternal is returned instead of the details of an error which the caller cannot
	// do anything about, and which may describe the database.
	ErrInternal = "internal server error"
	// ErrReportNotFound is returned when the requested pipeline report does not exist.
	ErrReportNotFound = "report not found"
	// ErrPackageNotFound is returned when the requested inventory package does not exist.
	ErrPackageNotFound = "package not found"
	// ErrVulnerabilityNotFound is returned when no recorded advisory has the requested id or alias.
	ErrVulnerabilityNotFound = "vulnerability not found"

	// ErrUnauthenticated is returned when a request carries no usable credential.
	ErrUnauthenticated = "authentication required"
	// ErrInsufficientPermission is returned when the caller is authenticated but not
	// privileged enough for the endpoint.
	ErrInsufficientPermission = "insufficient permission"
	// ErrInsufficientScope is returned when the token used is not allowed to perform
	// the requested action, even though the identity behind it would be.
	ErrInsufficientScope = "token is not allowed to perform this action"
	// ErrSignInRequired is returned when an API token is used for an action which
	// requires an identity provider login, such as creating a token or revoking
	// another identity's.
	ErrSignInRequired = "this action requires signing in, it cannot be done with an API token"
	// ErrTokenNotFound is returned when the requested API token does not exist, or
	// belongs to somebody else.
	ErrTokenNotFound = "token not found"
	// ErrInvalidTokenRequest is returned when a token creation request is malformed.
	ErrInvalidTokenRequest = "invalid token request"

	// ErrNotificationRuleNotFound is returned when the requested notification rule does not
	// exist. Rules of the configuration file have no id, so they cannot be requested.
	ErrNotificationRuleNotFound = "notification rule not found"
	// ErrInvalidNotificationRule is returned when the body of a notification rule cannot be read.
	ErrInvalidNotificationRule = "invalid notification rule"

	// summaryMetricResult counts the pipeline reports per Updatecli result. It is the
	// only metric supported by the reports summary so far.
	summaryMetricResult = "result"
)
