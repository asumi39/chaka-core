// Package diaglog provides a bounded, redacting, thread-safe in-memory log ring
// buffer shared across chaka-core, the privileged kernel helper, and mobile builds.
package diaglog

import (
	"regexp"
	"strings"
)

var (
	// Matches query parameters like ?token=abc, &auth_key=xyz, password=..., etc.
	querySecretRe = regexp.MustCompile(`(?i)([?&;\s"']?(?:token|authkey|auth_key|secret|password|key)=)([^&\s"'#]+)`)
	// Matches Authorization: <scheme> <value> or bare Authorization: <value>.
	authHeaderRe = regexp.MustCompile(`(?i)(authorization\s*:\s*)(?:bearer\s+)?([^\r\n,;"']+)`)
	// Matches Bearer <token>.
	bearerRe = regexp.MustCompile(`(?i)(bearer\s+)([A-Za-z0-9._~+/=-]+)`)
	// Matches Tailscale pre-auth / API keys.
	tsKeyRe = regexp.MustCompile(`tskey-[A-Za-z0-9_-]+`)
	// Matches subscription URL path segments /sub/<token> while preserving trailing paths like /diag/ping.
	subPathRe = regexp.MustCompile(`(/sub/)([^/\s?#"']+)`)
)

// Redact masks secrets, access passes, bearer tokens, Tailscale keys, and
// subscription path tokens before log lines enter the diagnostic ring buffer.
func Redact(msg string) string {
	if msg == "" {
		return ""
	}
	out := querySecretRe.ReplaceAllString(msg, "${1}<redacted>")
	out = authHeaderRe.ReplaceAllString(out, "${1}<redacted>")
	out = bearerRe.ReplaceAllString(out, "${1}<redacted>")
	out = tsKeyRe.ReplaceAllString(out, "tskey-<redacted>")
	out = subPathRe.ReplaceAllString(out, "${1}<redacted>")
	return strings.TrimSpace(out)
}
