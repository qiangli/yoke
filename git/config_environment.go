package git

import (
	"fmt"
	"strconv"
	"strings"
)

// EnvironmentConfig reads the two command-scope configuration formats Git
// passes to children. Values are data, including quotes and whitespace.
func EnvironmentConfig(lookup func(string) (string, bool)) (map[string]string, error) {
	settings := make(map[string]string)
	add := func(k, v, source string) error {
		key, err := canonicalConfigKey(k)
		if err != nil {
			return fmt.Errorf("invalid key in %s", source)
		}
		settings[key] = v
		return nil
	}
	if count, _ := lookup("GIT_CONFIG_COUNT"); count != "" {
		n, err := strconv.Atoi(count)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid GIT_CONFIG_COUNT")
		}
		for i := 0; i < n; i++ {
			suffix := strconv.Itoa(i)
			k, ok := lookup("GIT_CONFIG_KEY_" + suffix)
			v, found := lookup("GIT_CONFIG_VALUE_" + suffix)
			if !ok || !found {
				return nil, fmt.Errorf("incomplete GIT_CONFIG_COUNT entry")
			}
			if err := add(k, v, "GIT_CONFIG_COUNT"); err != nil {
				return nil, err
			}
		}
	}
	params, _ := lookup("GIT_CONFIG_PARAMETERS")
	if strings.TrimSpace(params) != "" {
		parsed, err := configParameters(params)
		if err != nil {
			return nil, err
		}
		for k, v := range parsed {
			settings[k] = v
		}
	}
	return settings, nil
}
