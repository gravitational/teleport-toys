package swarm

import (
	"strings"
)

// LoggedInAs extracts the Teleport user from `tsh status` output.
// tsh pads the value after "Logged in as:", so callers must trim.
func LoggedInAs(status string) string {
	for _, line := range strings.Split(status, "\n") {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if !strings.HasPrefix(lower, "logged in as:") {
			continue
		}
		_, value, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		return strings.TrimSpace(value)
	}
	return ""
}

func sameOwner(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// rosterIdentityOK accepts the roster owner, or this Beam's own delegated
// identity. A Beam created by the controller logs in as bot-beam-<its uuid>,
// while the roster owner is the controller's identity. The caller has already
// checked that the Beam's owner label matches the roster.
func rosterIdentityOK(email, rosterOwner, beamID string) bool {
	if sameOwner(email, rosterOwner) {
		return true
	}
	beamID = strings.TrimSpace(beamID)
	return beamID != "" && sameOwner(email, "bot-beam-"+beamID)
}

func sessionExpired(stdout, stderr string) bool {
	blob := strings.ToLower(stdout + "\n" + stderr)
	return strings.Contains(blob, "[expired]") ||
		strings.Contains(blob, "cert has expired") ||
		strings.Contains(blob, "active profile expired")
}

func sessionNeedsLogin(stdout, stderr string) bool {
	if sessionExpired(stdout, stderr) {
		return true
	}
	blob := strings.ToLower(stdout + "\n" + stderr)
	return strings.Contains(blob, "not logged in") ||
		strings.Contains(blob, "please login") ||
		strings.Contains(blob, "no existing credentials") ||
		strings.Contains(blob, "no credentials")
}
