package runtime

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ProviderEnvNames returns only variables explicitly exposed by the operator.
func ProviderEnvNames() []string {
	names := []string{}
	seen := map[string]bool{}
	for _, name := range strings.Split(os.Getenv("APP_PROVIDER_KEY_ENVS"), ",") {
		name = strings.TrimSpace(name)
		if envName.MatchString(name) && !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	return names
}

func ProviderEnvKey(name string) (string, error) {
	for _, allowed := range ProviderEnvNames() {
		if name == allowed {
			value := os.Getenv(name)
			if strings.TrimSpace(value) == "" {
				return "", fmt.Errorf("%s is not set in the app environment", name)
			}
			return value, nil
		}
	}
	return "", fmt.Errorf("environment variable is not exposed in APP_PROVIDER_KEY_ENVS")
}

func (rt *Runtime) ConnectionKey(sealed []byte, name string) (string, error) {
	if name != "" {
		return ProviderEnvKey(name)
	}
	if sealed == nil {
		return "", nil
	}
	value, err := rt.Keys.Open(sealed, "connections.key_ciphertext")
	if err != nil {
		return "", fmt.Errorf("the stored provider key cannot be decrypted; re-enter it in Settings")
	}
	return string(value), nil
}
