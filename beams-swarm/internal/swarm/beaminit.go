package swarm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	defaultBeamInitSocket = "/run/beam-init"
	beamInitResponseLimit = 1 << 20
	beamInitTimeout       = 5 * time.Second
)

var beamInitSocket = defaultBeamInitSocket

type beamInitCreateService struct {
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args"`
	Env      map[string]string `json:"env"`
	Liveness any               `json:"liveness"`
	PTY      bool              `json:"pty"`
	Labels   map[string]string `json:"labels"`
}

type beamInitService struct {
	Cmd                      string            `json:"cmd"`
	Args                     []string          `json:"args"`
	Status                   json.RawMessage   `json:"status"`
	AutomaticRestartAttempts int               `json:"automatic_restart_attempts"`
	Labels                   map[string]string `json:"labels"`
}

func beamInitClient() *http.Client {
	dialer := &net.Dialer{}
	return &http.Client{
		Timeout: beamInitTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", beamInitSocket)
			},
		},
	}
}

func beamInitRequest(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://beam-init"+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := beamInitClient().Do(req)
	if err != nil {
		return fmt.Errorf("beam-init %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, beamInitResponseLimit+1))
	if err != nil {
		return fmt.Errorf("beam-init %s %s: %w", method, path, err)
	}
	if len(data) > beamInitResponseLimit {
		return fmt.Errorf("beam-init %s %s response too large", method, path)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &beamInitHTTPError{Method: method, Path: path, Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("beam-init %s %s invalid json: %w", method, path, err)
		}
	}
	return nil
}

type beamInitHTTPError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *beamInitHTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("beam-init %s %s: HTTP %d", e.Method, e.Path, e.Status)
	}
	return fmt.Sprintf("beam-init %s %s: HTTP %d: %s", e.Method, e.Path, e.Status, e.Body)
}

func beamInitServicePath(name string) string {
	return "/service/" + url.PathEscape(strings.TrimSpace(name))
}

func beamInitShow(ctx context.Context, name string) (beamInitService, error) {
	var service beamInitService
	err := beamInitRequest(ctx, http.MethodPost, beamInitServicePath(name)+"/show", nil, &service)
	return service, err
}

func beamInitServiceActive(service beamInitService) bool {
	raw := strings.ToLower(strings.TrimSpace(string(service.Status)))
	return strings.Contains(raw, "running") || strings.Contains(raw, "frozen") || strings.Contains(raw, "restarting") || strings.Contains(raw, "stopping")
}

func beamInitServiceOutcome(service beamInitService) (done, success bool, detail string) {
	raw := bytes.TrimSpace(service.Status)
	if len(raw) == 0 {
		return false, false, ""
	}
	var status map[string]json.RawMessage
	if err := json.Unmarshal(raw, &status); err != nil {
		var label string
		if json.Unmarshal(raw, &label) == nil {
			return true, false, label
		}
		return false, false, string(raw)
	}
	if _, ok := status["Running"]; ok {
		return false, false, ""
	}
	if _, ok := status["Frozen"]; ok {
		return false, false, ""
	}
	if v, ok := status["Exited"]; ok {
		var code int
		_ = json.Unmarshal(v, &code)
		return true, code == 0, ""
	}
	if v, ok := status["Error"]; ok {
		var msg string
		_ = json.Unmarshal(v, &msg)
		return true, false, msg
	}
	return false, false, ""
}

func beamInitEnsureService(ctx context.Context, name, cmd string, args []string, env, labels map[string]string) error {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(cmd) == "" {
		return fmt.Errorf("beam-init service needs name and command")
	}
	if service, err := beamInitShow(ctx, name); err == nil {
		if beamInitServiceActive(service) {
			return nil
		}
		if err := beamInitRequest(ctx, http.MethodDelete, beamInitServicePath(name), nil, nil); err != nil {
			return err
		}
	} else {
		var httpErr *beamInitHTTPError
		if !errors.As(err, &httpErr) || httpErr.Status != http.StatusNotFound {
			return err
		}
	}
	return beamInitRequest(ctx, http.MethodPost, beamInitServicePath(name), beamInitCreateService{
		Cmd: cmd, Args: append([]string(nil), args...), Env: env, Liveness: nil, PTY: false, Labels: labels,
	}, nil)
}

func beamInitStopService(ctx context.Context, name string, prune bool) error {
	path := beamInitServicePath(name)
	if prune {
		err := beamInitRequest(ctx, http.MethodDelete, path, nil, nil)
		var httpErr *beamInitHTTPError
		if errors.As(err, &httpErr) && httpErr.Status == http.StatusNotFound {
			return nil
		}
		return err
	}
	err := beamInitRequest(ctx, http.MethodPost, path+"/stop", nil, nil)
	var httpErr *beamInitHTTPError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}

func beamInitLogs(ctx context.Context, name string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://beam-init"+beamInitServicePath(name)+"/logs?follow=false", nil)
	if err != nil {
		return "", err
	}
	resp, err := beamInitClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, beamInitResponseLimit+1))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &beamInitHTTPError{Method: http.MethodGet, Path: beamInitServicePath(name) + "/logs", Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if len(data) > beamInitResponseLimit {
		data = data[:beamInitResponseLimit]
	}
	return string(data), nil
}

func beamInitList(ctx context.Context) (map[string]json.RawMessage, error) {
	var services map[string]json.RawMessage
	if err := beamInitRequest(ctx, http.MethodGet, "/services", nil, &services); err != nil {
		return nil, err
	}
	if services == nil {
		services = map[string]json.RawMessage{}
	}
	return services, nil
}

func beamInitPruneManaged(ctx context.Context, required map[string]string) error {
	services, err := beamInitList(ctx)
	if err != nil {
		return err
	}
	var first error
	for name := range services {
		service, err := beamInitShow(ctx, name)
		if err != nil {
			continue
		}
		if service.Labels["managed-by"] != "beam-swarm" {
			continue
		}
		match := true
		for key, value := range required {
			if service.Labels[key] != value {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if err := beamInitStopService(ctx, name, true); err != nil && first == nil {
			first = err
		}
	}
	return first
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
		return beamInitPruneManaged(ctx, labelsWithoutManager(labels))
	case "start":
		if strings.TrimSpace(cmd) == "" {
			return fmt.Errorf("beam-service start requires --cmd")
		}
		return beamInitEnsureService(ctx, name, cmd, commandArgs, env, labels)
	case "stop":
		return beamInitStopService(ctx, name, true)
	case "show":
		service, err := beamInitShow(ctx, name)
		if err != nil {
			return err
		}
		data, _ := json.Marshal(service)
		_, err = os.Stdout.Write(append(data, '\n'))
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

func labelsWithoutManager(labels map[string]string) map[string]string {
	out := map[string]string{}
	for key, value := range labels {
		if key == "managed-by" {
			continue
		}
		out[key] = value
	}
	return out
}

func managedResearcherService(runID string) string {
	id := sanitizeHandle(runID)
	if len(id) > 24 {
		id = id[len(id)-24:]
	}
	return "swarm-" + id
}
