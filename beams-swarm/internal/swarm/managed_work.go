package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const managedResultPoll = 500 * time.Millisecond

func (c *Supervisor) startManagedResearcher(ctx context.Context, m Member, taskFile string) (string, error) {
	if c == nil || c.Run == nil {
		return "", fmt.Errorf("managed researcher needs a run")
	}
	name := managedResearcherService(c.Run.ID)
	args := []string{
		"beam-service", "start",
		"--name", name,
		"--cmd", remoteGuestBin,
		"--env", "HOME=/home/beams",
		"--env", "BEAM_ID=" + m.UUID,
		"--env", "BEAM_ALIAS=" + m.Alias,
		"--env", "BEAM_HANDLE=" + researcherHandle(m.Alias),
		"--label", "run-id=" + c.Run.ID,
		"--label", "researcher=" + sanitizeHandle(m.Alias),
		"--label", "component=researcher",
		"--",
		"work", "--task-file", taskFile,
	}
	res, err := c.execGuest(ctx, m, 15*time.Second, args...)
	if err != nil || res.Code != 0 {
		return "", guestRunErr("start managed researcher "+m.Alias, res, err)
	}
	_ = c.appendJournal("beam-service-start", m.Alias, name)
	return name, nil
}

func (c *Supervisor) stopManagedResearcher(ctx context.Context, m Member, name string) {
	if strings.TrimSpace(name) == "" {
		return
	}
	res, err := c.execGuest(ctx, m, 10*time.Second, "beam-service", "stop", "--name", name)
	if err != nil || res.Code != 0 {
		_ = c.appendJournal("beam-service-stop", m.Alias, oneLine(guestRunErr("stop "+name, res, err).Error()))
		return
	}
	_ = c.appendJournal("beam-service-stop", m.Alias, name)
}

func (c *Supervisor) managedResearcherResult(ctx context.Context, m Member, serviceName, preferred, goal string) (*workOut, error) {
	if c == nil || c.Run == nil {
		return nil, fmt.Errorf("managed researcher needs a run")
	}
	local := filepath.Join(c.Run.researcherDir(m.Alias), "work-result.json")
	ticker := time.NewTicker(managedResultPoll)
	defer ticker.Stop()
	remoteProbe := time.NewTicker(5 * time.Second)
	defer remoteProbe.Stop()
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c.stopManagedResearcher(stopCtx, m, serviceName)
	}()

	readLocal := func() (*workOut, error) {
		data, err := os.ReadFile(local)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil
			}
			return nil, err
		}
		var out workOut
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, err
		}
		if strings.TrimSpace(out.Report) == "" {
			return &out, fmt.Errorf("managed researcher returned an empty report")
		}
		out.Beam = m.Alias
		out.UUID = m.UUID
		out.Goal = goal
		if out.Brain == "" {
			out.Brain = preferred
		}
		return &out, nil
	}

	for {
		if out, err := readLocal(); err != nil || out != nil {
			return out, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		case <-remoteProbe.C:
			// The authenticated transport is primary. This remote read is only a
			// recovery path when VNet/app access is unavailable or the final
			// exchange was interrupted after the guest persisted its result.
			res, err := c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "cat", guestResultPath(c.Run.ID)}, 10*time.Second)
			if err == nil && res.Code == 0 && strings.TrimSpace(res.Stdout) != "" {
				var out workOut
				if json.Unmarshal([]byte(res.Stdout), &out) == nil && strings.TrimSpace(out.Report) != "" {
					out.Beam, out.UUID, out.Goal = m.Alias, m.UUID, goal
					if out.Brain == "" {
						out.Brain = preferred
					}
					if err := os.MkdirAll(filepath.Dir(local), 0o755); err == nil {
						data, _ := json.MarshalIndent(out, "", "  ")
						_ = os.WriteFile(local, append(data, '\n'), 0o600)
					}
					return &out, nil
				}
			}
			// If beam-init says the service has exited and no result exists,
			// surface its bounded logs instead of retrying a dead researcher.
			show, showErr := c.execGuest(ctx, m, 10*time.Second, "beam-service", "show", "--name", serviceName)
			if showErr == nil && show.Code == 0 {
				var svc beamInitService
				if json.Unmarshal([]byte(show.Stdout), &svc) == nil && !beamInitServiceActive(svc) {
					logs, _ := c.execGuest(ctx, m, 10*time.Second, "beam-service", "logs", "--name", serviceName)
					detail := clip(strings.TrimSpace(logs.Stdout+" "+logs.Stderr), 800)
					if detail == "" {
						detail = strings.TrimSpace(string(svc.Status))
					}
					return nil, fmt.Errorf("managed researcher %s exited before publishing a result: %s", m.Alias, detail)
				}
			}
		}
	}
}
