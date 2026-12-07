// Hostname normalisation for WorkspaceLifecycle.TenantForHostname: a request that has no tenant yet
// (a public theme endpoint served before anyone has logged in) has only a Host header to go on. A Host
// header is attacker-controlled, so a caller must treat the resolved tenant as a presentation hint and
// never as an authorization fact.
package tenancy

import (
	"strings"

	"github.com/metap-org/metap/pkg/kit/ascii"
)

// NormalizeHostname lowercases, drops a trailing dot and any :port suffix, and refuses anything
// that isn't plausibly a hostname. Returns ("", false) rather than a sanitized best-effort: a
// header this far from a hostname is not a typo to be repaired.
func NormalizeHostname(raw string) (string, bool) {
	// An IPv6 literal ([::1]:8080) is never a tenant hostname here — reject rather than try to
	// parse brackets, since nothing would ever match anyway.
	if strings.HasPrefix(raw, "[") {
		return "", false
	}
	host, _, _ := strings.Cut(raw, ":")
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" || len(host) > 253 {
		return "", false
	}
	for _, c := range host {
		if !ascii.IsLower(c) && !ascii.IsDigit(c) && c != '-' && c != '.' {
			return "", false
		}
	}
	return host, true
}
