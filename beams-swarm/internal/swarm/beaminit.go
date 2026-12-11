package swarm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	beamctlBin            = "/usr/local/bin/beamctl"
	beamInitResponseLimit = 1 << 20
)

// runBeamctl runs the Beam's service manager client. Tests replace it, as
// Client.transport replaces tsh. Errors leave out the argv, which holds env.
var runBeamctl = func(ctx context.Context, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, beamctlBin, append([]string{"--json"}, args...)...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return out, fmt.Errorf("beamctl %s: %w: %s", args[0], err, bytes.TrimSpace(exit.Stderr))
		}
		return out, fmt.Errorf("beamctl %s: %w", args[0], err)
	}
	return out, nil
}

type beamInitService struct {
	Cmd                      string            `json:"cmd"`
	Args                     []string          `json:"args"`
	Status                   json.RawMessage   `json:"status"`
	AutomaticRestartAttempts int               `json:"automatic_restart_attempts"`
	Labels                   map[string]string `json:"labels"`
}

func beamInitShow(ctx context.Context, name string) (beamInitService, error) {
	var service beamInitService
	out, err := runBeamctl(ctx, "show", name)
	if err == nil {
		err = json.Unmarshal(out, &service)
	}
	return service, err
}

func beamInitServiceActive(service beamInitService) bool {
	raw := strings.ToLower(strings.TrimSpace(string(service.Status)))
	return strings.Contains(raw, "running") || strings.Contains(raw, "frozen") || strings.Contains(raw, "restarting") || strings.Contains(raw, "stopping")
}

// beamInitServiceOutcome reads the status beam-init 0.2 reports: "stopped",
// {"exited":{"reason":"exited","code":N}}, {"exited":{"reason":"signaled",...}}
// or {"error":"..."}. Running and frozen services are not done.
func beamInitServiceOutcome(service beamInitService) (done, success bool, detail string) {
	raw := bytes.TrimSpace(service.Status)
	var label string
	if json.Unmarshal(raw, &label) == nil {
		return true, false, label
	}
	var status struct {
		Exited *struct {
			Reason string `json:"reason"`
			Code   int    `json:"code"`
		} `json:"exited"`
		Error *string `json:"error"`
	}
	if json.Unmarshal(raw, &status) != nil {
		return false, false, string(raw)
	}
	if status.Exited != nil {
		return true, status.Exited.Reason == "exited" && status.Exited.Code == 0, string(raw)
	}
	if status.Error != nil {
		return true, false, *status.Error
	}
	return false, false, ""
}

func beamInitEnsureService(ctx context.Context, name, cmd string, args []string, env, labels map[string]string) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(cmd) == "" {
		return fmt.Errorf("beam-init service needs name and command")
	}
	out, err := runBeamctl(ctx, "list")
	var services map[string]json.RawMessage
	if err == nil {
		err = json.Unmarshal(out, &services)
	}
	if err != nil {
		return err
	}
	if status, ok := services[name]; ok {
		if beamInitServiceActive(beamInitService{Status: status}) {
			return nil
		}
		if err := beamInitStopService(ctx, name); err != nil {
			return err
		}
	}
	argv := []string{"start", "--name", name}
	for key, value := range labels {
		argv = append(argv, "--labels", key+"="+value)
	}
	for key, value := range env {
		argv = append(argv, "--env", key+"="+value)
	}
	_, err = runBeamctl(ctx, append(append(argv, "--", cmd), args...)...)
	return err
}

// beamInitStopService stops and removes a service; a missing one is already gone.
func beamInitStopService(ctx context.Context, name string) error {
	_, err := runBeamctl(ctx, "stop", "--prune", name)
	// shortcut: matches beamctl's message, exit code 1 is shared; switch if beamctl gets a not-found code.
	if err != nil && strings.Contains(err.Error(), "was not found") {
		return nil
	}
	return err
}

func beamInitLogs(ctx context.Context, name string) (string, error) {
	out, err := runBeamctl(ctx, "logs", name)
	return string(out[:min(len(out), beamInitResponseLimit)]), err
}

// beamInitPruneManaged stops and removes every service that has all labels.
func beamInitPruneManaged(ctx context.Context, labels map[string]string) error {
	var selector []string
	for key, value := range labels {
		selector = append(selector, key+"="+value)
	}
	_, err := runBeamctl(ctx, "stop", "--prune", "--selector", strings.Join(selector, ","))
	return err
}

func guestBeamService(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: swarm-guest beam-service start|stop|show|logs --name NAME ...")
	}
	action := strings.TrimSpace(args[0])
	name := ""
	cmd := ""
	env := map[string]string{}
	labels := map[string]string{"managed-by": "beam-swarm"}
	var commandArgs []string
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--name":
			if i+1 >= len(args) {
				return fmt.Errorf("--name requires a value")
			}
			i++
			name = args[i]
		case "--cmd":
			if i+1 >= len(args) {
				return fmt.Errorf("--cmd requires a value")
			}
			i++
			cmd = args[i]
		case "--env":
			if i+1 >= len(args) {
				return fmt.Errorf("--env requires KEY=VALUE")
			}
			i++
			key, value, ok := strings.Cut(args[i], "=")
			if !ok || strings.TrimSpace(key) == "" {
				return fmt.Errorf("--env requires KEY=VALUE")
			}
			env[key] = value
		case "--label":
			if i+1 >= len(args) {
				return fmt.Errorf("--label requires KEY=VALUE")
			}
			i++
			key, value, ok := strings.Cut(args[i], "=")
			if !ok || strings.TrimSpace(key) == "" {
				return fmt.Errorf("--label requires KEY=VALUE")
			}
			labels[key] = value
		case "--":
			commandArgs = append(commandArgs, args[i+1:]...)
			i = len(args)
		default:
			return fmt.Errorf("unknown beam-service argument %q", args[i])
		}
	}
	if action != "prune-managed" && strings.TrimSpace(name) == "" {
		return fmt.Errorf("beam-service requires --name")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	switch action {
	case "prune-managed":
		return beamInitPruneManaged(ctx, labels)
	case "start":
		if strings.TrimSpace(cmd) == "" {
			return fmt.Errorf("beam-service start requires --cmd")
		}
		return beamInitEnsureService(ctx, name, cmd, commandArgs, env, labels)
	case "stop":
		return beamInitStopService(ctx, name)
	case "show":
		out, err := runBeamctl(ctx, "show", name)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(out)
		return err
	case "logs":
		logs, err := beamInitLogs(ctx, name)
		if err != nil {
			return err
		}
		_, err = io.WriteString(os.Stdout, logs)
		return err
	default:
		return fmt.Errorf("unknown beam-service action %q", action)
	}
}

func managedResearcherService(runID string) string {
	id := sanitizeHandle(runID)
	if len(id) > 24 {
		id = id[len(id)-24:]
	}
	return "swarm-" + id
}
