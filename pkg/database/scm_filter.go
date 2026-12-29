package database

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// MaxScmIDs is the most scms a single filter accepts.
const MaxScmIDs = 50

// scmIDList merges the single scm id and the list of scm ids a filter accepts into one
// list, without blanks or duplicates. More than MaxScmIDs is an invalid parameter.
func scmIDList(single string, list []string) ([]string, error) {
	ids := []string{}
	seen := map[string]bool{}
	for _, id := range append([]string{single}, list...) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}

	if len(ids) > MaxScmIDs {
		return nil, fmt.Errorf("%w: at most %d scm ids, got %d", ErrInvalidParameter, MaxScmIDs, len(ids))
	}

	return ids, nil
}

// parseScmIDs is scmIDList for filters which only take scm ids, parsed as uuids.
func parseScmIDs(single string, list []string) ([]uuid.UUID, error) {
	ids, err := scmIDList(single, list)
	if err != nil {
		return nil, err
	}

	parsed := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		value, err := parseUUIDParameter("scm id", id)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, value)
	}

	return parsed, nil
}

// MaxRepositories is the most repositories a single filter accepts.
const MaxRepositories = 50

// maxRepositoryLength is the longest repository url a filter accepts.
const maxRepositoryLength = 2048

// repositoryList cleans the repository urls of a filter: without blanks or duplicates,
// at most MaxRepositories, each at most maxRepositoryLength long.
func repositoryList(list []string) ([]string, error) {
	urls := []string{}
	seen := map[string]bool{}
	for _, url := range list {
		url = strings.TrimSpace(url)
		if url == "" || seen[url] {
			continue
		}
		if len(url) > maxRepositoryLength {
			return nil, fmt.Errorf("%w: repository url longer than %d characters", ErrInvalidParameter, maxRepositoryLength)
		}
		seen[url] = true
		urls = append(urls, url)
	}

	if len(urls) > MaxRepositories {
		return nil, fmt.Errorf("%w: at most %d repositories, got %d", ErrInvalidParameter, MaxRepositories, len(urls))
	}

	return urls, nil
}

// ValidateRepositories reports why a filter would refuse a list of repository urls, or
// ignore some of it.
func ValidateRepositories(list []string) error {
	for _, url := range list {
		if strings.TrimSpace(url) == "" {
			return fmt.Errorf("%w: empty repository url", ErrInvalidParameter)
		}
	}
	_, err := repositoryList(list)
	return err
}

// inventoryScmCondition returns the condition keeping the inventory usages of any of
// the scms, or of any branch of the repositories, on the "u" usage alias. "none" (or
// "null", "nil") keeps the usages of pipelines running without scm, on top of the other
// scm ids and repositories. It is empty when none of them is given.
func inventoryScmCondition(single string, list, repositories []string) (string, []any, error) {
	ids, err := scmIDList(single, list)
	if err != nil {
		return "", nil, err
	}

	urls, err := repositoryList(repositories)
	if err != nil {
		return "", nil, err
	}

	withoutSCM := false
	parsed := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		switch id {
		case "none", "null", "nil":
			withoutSCM = true
			continue
		}
		value, err := parseUUIDParameter("scm id", id)
		if err != nil {
			return "", nil, err
		}
		parsed = append(parsed, value)
	}

	// One array keeps the condition on the scm_id index: an IN subquery under an OR
	// would scan every usage.
	var condition string
	var args []any
	if len(parsed) > 0 || len(urls) > 0 {
		condition = "u.scm_id = ANY(ARRAY(SELECT id FROM scms WHERE url = ANY(?)) || ?::uuid[])"
		args = []any{urls, parsed}
	}

	switch {
	case withoutSCM && condition != "":
		// Wrapped, so the OR stays apart from the conditions it is joined to.
		return "(" + condition + " OR u.scm_id IS NULL)", args, nil
	case withoutSCM:
		return "u.scm_id IS NULL", nil, nil
	}

	return condition, args, nil
}
