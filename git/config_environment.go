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
	for params = strings.TrimSpace(params); params != ""; params = strings.TrimSpace(params) {
		var word strings.Builder
		if params[0] != '\'' {
			return nil, fmt.Errorf("invalid GIT_CONFIG_PARAMETERS")
		}
		for len(params) > 0 && params[0] != ' ' && params[0] != '\t' {
			switch params[0] {
			case '\'':
				value, rest, ok := strings.Cut(params[1:], "'")
				if !ok {
					return nil, fmt.Errorf("invalid GIT_CONFIG_PARAMETERS")
				}
				word.WriteString(value)
				params = rest
			case '=':
				word.WriteByte('=')
				params = params[1:]
			case '\\':
				if len(params) < 2 || (params[1] != '\'' && params[1] != '!') {
					return nil, fmt.Errorf("invalid GIT_CONFIG_PARAMETERS")
				}
				word.WriteByte(params[1])
				params = params[2:]
			default:
				return nil, fmt.Errorf("invalid GIT_CONFIG_PARAMETERS")
			}
		}
		k, v, _ := strings.Cut(word.String(), "=")
		if err := add(k, v, "GIT_CONFIG_PARAMETERS"); err != nil {
			return nil, err
		}
	}
	return settings, nil
}
