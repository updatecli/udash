// Package spec reads the settings of a kind of channel or rule, its spec in the configuration.
package spec

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/go-viper/mapstructure/v2"
)

// Decode reads spec into out, a pointer to the settings of a kind. It refuses the
// settings which out does not have, so that a misspelled one is not silently ignored. It also
// refuses settings without a value: an empty filter would select everything.
func Decode(spec map[string]any, out any) error {
	for _, name := range slices.Sorted(maps.Keys(spec)) {
		if spec[name] == nil {
			return fmt.Errorf("invalid spec: %s has no value, set one or remove it", name)
		}
	}

	decoder, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		ErrorUnused: true,
		Result:      out,
		// An unquoted number is refused rather than converted: YAML already dropped its
		// leading zeros. The error leaves the value out, since it can be a secret.
		DecodeHook: func(from, to reflect.Type, data any) (any, error) {
			if to.Kind() == reflect.String && from.Kind() != reflect.String {
				return nil, fmt.Errorf("expected a string, got a %s: quote the value", from.Kind())
			}
			return data, nil
		},
	})
	if err != nil {
		return err
	}

	if err := decoder.Decode(spec); err != nil {
		return fmt.Errorf("invalid spec: %w", err)
	}
	return nil
}

// ResolveSecret returns a secret set either inline, by the name of an environment variable
// or by the path of a file. It returns an empty string when none is set. name is the name
// of the inline setting, the others being suffixed by Env and File.
//
// Its errors never hold the secret.
func ResolveSecret(name, inline, env, file string) (string, error) {
	set := 0
	for _, value := range []string{inline, env, file} {
		if value != "" {
			set++
		}
	}
	if set > 1 {
		return "", fmt.Errorf("only one of %[1]s, %[1]sEnv and %[1]sFile can be set", name)
	}

	switch {
	case env != "":
		value := os.Getenv(env)
		if value == "" {
			return "", fmt.Errorf("%sEnv: the environment variable %q is unset or empty", name, env)
		}
		return value, nil
	case file != "":
		content, err := os.ReadFile(file) // #nosec G304 -- the operator picks the path
		if err != nil {
			return "", fmt.Errorf("%sFile: %w", name, err)
		}
		value := strings.TrimRight(string(content), "\r\n")
		if value == "" {
			return "", fmt.Errorf("%sFile: %q is empty", name, file)
		}
		return value, nil
	}
	return inline, nil
}

// RequireSecret is ResolveSecret for a secret which must be set.
func RequireSecret(name, inline, env, file string) (string, error) {
	value, err := ResolveSecret(name, inline, env, file)
	if err == nil && value == "" {
		return "", fmt.Errorf("one of %[1]s, %[1]sEnv or %[1]sFile is required", name)
	}
	return value, err
}

// IsHTTPURL tells whether s is an absolute http or https url.
func IsHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
