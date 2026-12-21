// Package childenv filters credentials inherited by subprocesses.
package childenv

import (
	"os"
	"strings"
)

// Only a policy worker may receive its selected provider key.
func Filter(env []string, allowKey string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if key != allowKey && (strings.HasSuffix(upper, "_KEY") || strings.Contains(upper, "TOKEN") ||
			strings.Contains(upper, "PASSWORD") || strings.Contains(upper, "SECRET") ||
			strings.Contains(upper, "CREDENTIAL") || strings.Contains(upper, "AUTHORIZATION") ||
			upper == "SSH_AUTH_SOCK" || upper == "APIKEY" || upper == "API_KEY") {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func Public() []string { return Filter(os.Environ(), "") }
