package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

const DefaultOperatorRole = "swarm-operator"

// TeleportProfile is the active tsh identity Swarm runs under. Teleport is the
// source of truth for these values; Swarm does not maintain a second cluster
// configuration file.
type TeleportProfile struct {
	Proxy   string              `json:"proxy"`
	Cluster string              `json:"cluster,omitempty"`
	User    string              `json:"user"`
	Roles   []string            `json:"roles,omitempty"`
	Traits  map[string][]string `json:"traits,omitempty"`
}

type tshStatusJSON struct {
	Active *struct {
		ProfileURL string              `json:"profile_url"`
		Cluster    string              `json:"cluster"`
		Username   string              `json:"username"`
		Roles      []string            `json:"roles"`
		Traits     map[string][]string `json:"traits"`
	} `json:"active"`
}

func ParseTeleportStatusJSON(data []byte) (TeleportProfile, error) {
	var status tshStatusJSON
	if err := json.Unmarshal(data, &status); err != nil {
		return TeleportProfile{}, fmt.Errorf("parse tsh status: %w", err)
	}
	if status.Active == nil {
		return TeleportProfile{}, fmt.Errorf("tsh has no active Teleport profile; run tsh login")
	}
	proxy, err := proxyFromProfileURL(status.Active.ProfileURL)
	if err != nil {
		return TeleportProfile{}, err
	}
	profile := TeleportProfile{
		Proxy:   proxy,
		Cluster: strings.TrimSpace(status.Active.Cluster),
		User:    strings.TrimSpace(status.Active.Username),
		Roles:   cleanStrings(status.Active.Roles),
		Traits:  status.Active.Traits,
	}
	if profile.Proxy == "" {
		return TeleportProfile{}, fmt.Errorf("active Teleport profile has no proxy")
	}
	if profile.User == "" {
		return TeleportProfile{}, fmt.Errorf("active Teleport profile has no username")
	}
	if profile.Cluster == "" {
		profile.Cluster = clusterFromProxy(profile.Proxy)
	}
	return profile, nil
}

func proxyFromProfileURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("active Teleport profile has no profile_url")
	}
	if !strings.Contains(raw, "://") {
		return strings.TrimSuffix(raw, "/"), nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse Teleport profile URL: %w", err)
	}
	if strings.TrimSpace(u.Host) == "" {
		return "", fmt.Errorf("active Teleport profile has invalid profile_url %q", raw)
	}
	return u.Host, nil
}

func cleanStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, value := range in {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// DiscoverTeleportProfile asks tsh for the selected profile in structured form.
// --client avoids a server round trip; commands that need the cluster perform
// their own normal preflight afterwards.
func (c *Client) DiscoverTeleportProfile(ctx context.Context) (TeleportProfile, error) {
	if c == nil {
		return TeleportProfile{}, fmt.Errorf("no Teleport client")
	}
	res, runErr := c.Run(ctx, []string{"status", "--format=json", "--client"}, 15*time.Second)
	if runErr == nil && res.Code == 0 {
		if profile, err := ParseTeleportStatusJSON([]byte(res.Stdout)); err == nil {
			return profile, nil
		}
		if profile, err := parseTeleportStatusText(res.Stdout, c.Proxy); err == nil {
			return profile, nil
		}
	}
	legacy, legacyErr := c.Run(ctx, []string{"status"}, 15*time.Second)
	if legacyErr == nil && legacy.Code == 0 {
		if profile, err := parseTeleportStatusText(legacy.Stdout, c.Proxy); err == nil {
			return profile, nil
		}
	}
	if runErr != nil || res.Code != 0 {
		return TeleportProfile{}, tshCmdErr("tsh status --format=json --client", res, runErr)
	}
	return TeleportProfile{}, fmt.Errorf("could not parse the active Teleport profile; run tsh login")
}

func parseTeleportStatusText(output, proxy string) (TeleportProfile, error) {
	user := strings.TrimSpace(LoggedInAs(output))
	if user == "" {
		return TeleportProfile{}, fmt.Errorf("tsh status has no active user")
	}
	field := func(name string) string {
		prefix := strings.ToLower(strings.TrimSpace(name)) + ":"
		for _, line := range strings.Split(output, "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(strings.ToLower(line), prefix) {
				return strings.TrimSpace(line[len(prefix):])
			}
		}
		return ""
	}
	profile := TeleportProfile{
		Proxy:   strings.TrimSpace(proxy),
		Cluster: field("Cluster"),
		User:    user,
	}
	if profile.Proxy == "" {
		if raw := field("Profile URL"); raw != "" {
			if discovered, err := proxyFromProfileURL(raw); err == nil {
				profile.Proxy = discovered
			}
		}
	}
	if profile.Cluster == "" {
		profile.Cluster = clusterFromProxy(profile.Proxy)
	}
	return profile, nil
}

func SwarmDir() (string, error) {
	if env := strings.TrimSpace(os.Getenv("BEAM_SWARM_DIR")); env != "" {
		return filepath.Abs(env)
	}
	root, err := core.FindRepoRoot()
	if err != nil {
		// Outside a checkout on the controller, use the store swarm init made there.
		if onControllerBeam() {
			return remoteDataDir(), nil
		}
		return "", err
	}
	return filepath.Join(root, ".swarm"), nil
}

// ActiveTeleportProfile reads the selected tsh identity. Flags and state may
// already have proxy/user; otherwise tsh status is the source of truth.
func ActiveTeleportProfile(ctx context.Context, proxy, user string) (TeleportProfile, error) {
	c := &Client{Proxy: strings.TrimSpace(proxy), User: strings.TrimSpace(user)}
	if c.Proxy == "" || c.User == "" {
		if st, err := LoadState(); err == nil {
			if c.Proxy == "" {
				c.Proxy = strings.TrimSpace(st.Proxy)
			}
			if c.User == "" {
				c.User = strings.TrimSpace(st.User)
			}
		}
	}
	if c.Proxy == "" {
		c.Proxy = strings.TrimSpace(os.Getenv("TELEPORT_PROXY"))
	}
	return c.DiscoverTeleportProfile(ctx)
}
