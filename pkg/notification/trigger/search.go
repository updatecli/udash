package trigger

import (
	"errors"
	"fmt"
	"slices"

	"github.com/updatecli/udash/pkg/database"
)

// SearchPullRequests returns the open pull requests of the reports of the last days, or of
// every report when days is 0, apart from the acknowledged ones. A label no report carries
// yet matches nothing.
//
// An acknowledgement depends on the worst result of every pipeline of a pull request, while
// a search with labels or repositories only knows about some of them. So whether one is
// acknowledged comes from a search without any filter, as in the frontend.
func SearchPullRequests(params database.SearchOpenActionsParams, days int) (open, acknowledged []database.OpenActionData, err error) {
	params.Options = database.ReportSearchOptions{Days: days}

	all, err := searchAcknowledged(database.SearchOpenActionsParams{Ctx: params.Ctx, Options: params.Options})
	if err != nil {
		return nil, nil, err
	}
	isAcknowledged := map[string]bool{}
	for _, a := range all {
		isAcknowledged[a.URL] = true
	}

	matching, _, acknowledgedCount, err := database.SearchOpenActions(params)
	if errors.Is(err, database.ErrLabelNotFound) {
		return []database.OpenActionData{}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("searching open pull requests: %w", err)
	}
	if acknowledgedCount > 0 {
		more, err := searchAcknowledged(params)
		if err != nil {
			return nil, nil, err
		}
		matching = append(matching, more...)
	}

	open = make([]database.OpenActionData, 0, len(matching))
	seen := map[string]bool{}
	for _, a := range matching {
		// One acknowledged in between is in both searches.
		if seen[a.URL] {
			continue
		}
		seen[a.URL] = true

		if isAcknowledged[a.URL] {
			acknowledged = append(acknowledged, a)
			continue
		}
		a.Acknowledgement = nil
		open = append(open, a)
	}
	slices.SortStableFunc(open, func(a, b database.OpenActionData) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return open, acknowledged, nil
}

func searchAcknowledged(params database.SearchOpenActionsParams) ([]database.OpenActionData, error) {
	params.Acknowledged = true
	actions, _, _, err := database.SearchOpenActions(params)
	if err != nil {
		return nil, fmt.Errorf("searching acknowledged pull requests: %w", err)
	}
	return actions, nil
}
