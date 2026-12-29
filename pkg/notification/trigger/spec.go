package trigger

import (
	"errors"
	"fmt"
	"strings"

	"github.com/updatecli/udash/pkg/database"
)

// ParseLabels reads labels written as "key=value", or "key" alone to match any value.
//
// They are a list rather than a map because viper lower-cases the keys of a map, while the
// labels are case sensitive.
func ParseLabels(list []string) (map[string]string, error) {
	labels := map[string]string{}
	for _, label := range list {
		key, value, _ := strings.Cut(label, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if key == "" {
			return nil, fmt.Errorf("labels must look like \"key=value\" or \"key\", got %q", label)
		}
		if _, found := labels[key]; found {
			return nil, fmt.Errorf("label %q is listed twice, and a pipeline has a single value for it", key)
		}
		labels[key] = value
	}
	return labels, nil
}

// maxRepositories is the most repositories a rule accepts. Each is searched with two urls.
const maxRepositories = database.MaxRepositories / 2

// ParseRepositories returns the urls to search for a list of repositories, with and without
// the ".git" suffix: the reports hold the url git uses, which the browser does not show.
func ParseRepositories(list []string) ([]string, error) {
	if len(list) > maxRepositories {
		return nil, fmt.Errorf("at most %d repositories, got %d", maxRepositories, len(list))
	}

	urls := make([]string, 0, 2*len(list))
	for _, repository := range list {
		repository = strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(repository), "/"), ".git")
		if repository == "" {
			return nil, errors.New("empty repository url")
		}
		urls = append(urls, repository, repository+".git")
	}
	return urls, database.ValidateRepositories(urls)
}
