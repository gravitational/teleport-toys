package core

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// BeamTTL is the Teleport Beams lifetime. VMs are purged after 24 hours.
const BeamTTL = 24 * time.Hour

type Beam struct {
	Alias           string    `json:"alias"`
	UUID            string    `json:"uuid"`
	Owner           string    `json:"owner"`
	RequestedRegion string    `json:"requested_region"`
	Region          string    `json:"region"`
	Phase           string    `json:"phase,omitempty"`
	Roles           []string  `json:"roles,omitempty"`
	URL             string    `json:"url"`
	Created         time.Time `json:"created,omitempty"`
	Expires         time.Time `json:"expires,omitempty"`
}

func BeamFromJSON(raw map[string]any) Beam {
	created := asTime(first(raw, "created", "created_at", "createdAt"))
	expires := asTime(first(raw, "expires", "expiry", "expires_at", "expiration", "Expiry"))
	if spec, ok := raw["spec"].(map[string]any); ok {
		if created.IsZero() {
			created = asTime(first(spec, "created", "created_at"))
		}
		if expires.IsZero() {
			expires = asTime(first(spec, "expires", "expiry", "expires_at"))
		}
	}
	if expires.IsZero() && !created.IsZero() {
		expires = created.Add(BeamTTL)
	}
	if created.IsZero() && !expires.IsZero() {
		created = expires.Add(-BeamTTL)
	}
	return Beam{
		Alias:           asString(first(raw, "id", "alias")),
		UUID:            asString(first(raw, "uuid", "name")),
		Owner:           asString(raw["owner"]),
		RequestedRegion: asString(raw["requested_region"]),
		Region:          asString(raw["region"]),
		Phase:           asString(first(raw, "phase", "phase_name")),
		Roles:           asStrings(raw["roles"]),
		URL:             asString(raw["url"]),
		Created:         created,
		Expires:         expires,
	}
}

func (b Beam) ShortUUID() string {
	if len(b.UUID) >= 8 {
		return b.UUID[:8]
	}
	return b.UUID
}

func (b Beam) LifetimeEnd() time.Time {
	if !b.Expires.IsZero() {
		return b.Expires
	}
	if !b.Created.IsZero() {
		return b.Created.Add(BeamTTL)
	}
	return time.Time{}
}

func first(raw map[string]any, keys ...string) any {
	for _, key := range keys {
		if v, ok := raw[key]; ok && v != nil && asString(v) != "" {
			return v
		}
	}
	return ""
}

func asString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case fmt.Stringer:
		return t.String()
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

func asStrings(v any) []string {
	items, _ := v.([]any)
	var out []string
	for _, item := range items {
		out = append(out, asString(item))
	}
	return out
}

func asTime(v any) time.Time {
	switch t := v.(type) {
	case time.Time:
		return t
	case string:
		s := strings.TrimSpace(t)
		for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "2006-01-02 15:04:05 MST", "2006-01-02 15:04 UTC"} {
			if tm, err := time.Parse(layout, s); err == nil {
				return tm
			}
		}
	case float64:
		return unixish(int64(t))
	case int64:
		return unixish(t)
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return unixish(n)
		}
	case map[string]any:
		if sec := asInt64(first(t, "seconds", "Seconds")); sec != 0 {
			nanos := asInt64(first(t, "nanos", "Nanos"))
			return time.Unix(sec, nanos).UTC()
		}
	}
	return time.Time{}
}

func unixish(n int64) time.Time {
	if n > 1e12 {
		return time.UnixMilli(n).UTC()
	}
	if n > 1e9 {
		return time.Unix(n, 0).UTC()
	}
	return time.Time{}
}

func asInt64(v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case float64:
		return int64(t)
	case json.Number:
		n, _ := t.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(t, 10, 64)
		return n
	default:
		return 0
	}
}
