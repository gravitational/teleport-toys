package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPinTshArgv(t *testing.T) {
	proxy := "beams.example.com:443"
	got := PinTshArgv([]string{"tsh", "beams", "ls"}, proxy, "beams.example.com")
	if strings.Join(got, " ") != "tsh --add-keys-to-agent=no --proxy="+proxy+" beams ls" {
		t.Fatalf("got %q", strings.Join(got, " "))
	}
	status := PinTshArgv([]string{"tsh", "status"}, proxy, "beams.example.com")
	if strings.Join(status, " ") != "tsh --add-keys-to-agent=no status" {
		t.Fatalf("status %q", strings.Join(status, " "))
	}
	add := PinTshArgv([]string{"tsh", "beams", "add", "--no-console", "--format=json", "--phase", "swarm-researcher", "--region=eu-central-1"}, proxy, "beams.example.com")
	if strings.Join(add, " ") != "tsh --add-keys-to-agent=no --proxy="+proxy+" beams add --no-console --format=json --phase swarm-researcher --region=eu-central-1" {
		t.Fatalf("add %q", strings.Join(add, " "))
	}
}

func TestBeamFromJSONLifetime(t *testing.T) {
	created := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	b := BeamFromJSON(map[string]any{"id": "ember-gateway", "uuid": "u1", "created": created.Format(time.RFC3339)})
	if b.Alias != "ember-gateway" || b.Created.IsZero() || b.Expires.Sub(b.Created) != BeamTTL || b.Phase != "" {
		t.Fatalf("%+v", b)
	}
	expires := created.Add(BeamTTL)
	fromExpiry := BeamFromJSON(map[string]any{"id": "ember-gateway", "uuid": "u1", "phase": "swarm-researcher", "expires": expires.Format(time.RFC3339)})
	// A Beam can live shorter than BeamTTL, so expires says nothing about its start.
	if !fromExpiry.Created.IsZero() || !fromExpiry.Expires.Equal(expires) || fromExpiry.Phase != "swarm-researcher" {
		t.Fatalf("created from expires: %+v", fromExpiry)
	}
}

func TestBeamFromJSONRoles(t *testing.T) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(`{"id":"ember-gateway","uuid":"u1","roles":["swarm-researcher"],"phase":"default:v1"}`), &raw); err != nil {
		t.Fatal(err)
	}
	if b := BeamFromJSON(raw); len(b.Roles) != 1 || b.Roles[0] != "swarm-researcher" {
		t.Fatalf("%+v", b)
	}
	if b := BeamFromJSON(map[string]any{"id": "ctl", "uuid": "u2"}); b.Roles != nil {
		t.Fatalf("no roles listed: %+v", b)
	}
}
