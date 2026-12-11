package swarm

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	remoteBoardDir = "/home/beams/swarm/board"
	remoteDrain    = remoteBoardDir + "/outbox.drain"
	remoteInbox    = remoteBoardDir + "/inbox.ndjson"
)

const resetGuestBoardScript = `set -e
rm -rf /home/beams/swarm/work /home/beams/swarm/experiment /home/beams/swarm/shared /home/beams/swarm/memory /home/beams/swarm/artifacts
mkdir -p /home/beams/swarm/board /home/beams/swarm/run /home/beams/swarm/work /home/beams/swarm/artifacts
: > /home/beams/swarm/board/inbox.ndjson
: > /home/beams/swarm/board/outbox.ndjson
rm -f /home/beams/swarm/board/outbox.drain
rm -f /home/beams/swarm/run/scoreboard.json
rm -f /home/beams/swarm/run/budget.json /home/beams/swarm/run/summary-budget.json /home/beams/swarm/run/local-workers-stop.json /home/beams/swarm/run/summary-provider-health.json
rm -f /home/beams/swarm/run/transport.offset
rm -f /home/beams/swarm/run/transport.board.offset
rm -f /home/beams/swarm/run/transport.report.sha256
rm -f /home/beams/swarm/run/transport.artifacts.json
rm -f /home/beams/swarm/run/transport.state
`

func (c *Supervisor) resetGuestBoards(ctx context.Context) error {
	if c == nil || c.State == nil || c.Client == nil {
		return nil
	}
	return c.eachAgent(ctx, func(ctx context.Context, m Member) error {
		if res, err := c.Client.Run(ctx, []string{"beams", "exec", m.Alias, "--", "bash", "-lc", resetGuestBoardScript}, 30*time.Second); err != nil || res.Code != 0 {
			err = tshCmdErr("reset guest "+m.Alias, res, err)
			_ = c.appendJournal("run-reset", m.Alias, err.Error())
			return err
		}
		return nil
	})
}

// BrokerTick drains guest outboxes into the canonical log, then fans a
// per-agent inbox. Overlapping ticks are skipped so tsh calls do not stack.
func (c *Supervisor) BrokerTick(ctx context.Context) error {
	if c == nil || c.Run == nil || c.Client == nil {
		return nil
	}
	if !brokerMu.TryLock() {
		return nil
	}
	defer func() {
		brokerMu.Unlock()
		c.scheduleArtifactSync(ctx)
	}()

	type drained struct {
		alias string
		data  []byte
	}
	var (
		mu      sync.Mutex
		batches []drained
		first   error
	)
	if err := c.eachReachableAgent(ctx, func(ctx context.Context, m Member) error {
		if c.agentTransportLive(m.Alias) {
			return nil
		}
		data, err := c.drainOutbox(ctx, m.Alias)
		if err != nil {
			c.brokerSkip.mark(m.Alias)
			_ = c.appendJournal("broker-drain", m.Alias, err.Error())
			return nil
		}
		c.brokerSkip.clear(m.Alias)
		if len(data) == 0 {
			return nil
		}
		mu.Lock()
		batches = append(batches, drained{alias: m.Alias, data: data})
		mu.Unlock()
		return nil
	}); err != nil {
		first = err
	}

	for _, b := range batches {
		var ingestErr error
		if c.communicationOn() {
			_, _, ingestErr = c.Run.ingestOutboxDurable(b.data, c.handleForAlias(b.alias))
		} else {
			ingestErr = c.ingestLifecycle(b.data, c.handleForAlias(b.alias))
		}
		if ingestErr != nil {
			if first == nil {
				first = ingestErr
			}
			continue
		}
		// Retire the remote batch only AFTER canonical persistence succeeds.
		if res, err := c.Client.Run(ctx, []string{"beams", "exec", b.alias, "--", "rm", "-f", remoteDrain}, 15*time.Second); err != nil || res.Code != 0 {
			if first == nil {
				first = tshCmdErr("ack outbox "+b.alias, res, err)
			}
		}
	}

	runID := c.Run.ID
	msgs, err := c.Run.LoadBoard()
	if err != nil {
		return err
	}
	msgs = MessagesForRun(msgs, runID)
	if !c.communicationOn() {
		if err := c.pushRunControl(ctx); err != nil && first == nil {
			first = err
		}
		c.pushProviderHealth(ctx)
		c.pullEventTails(ctx)
		return first
	}
	if err := c.eachReachableAgent(ctx, func(ctx context.Context, m Member) error {
		alias := m.Alias
		if c.agentTransportLive(alias) {
			return nil
		}
		inbox := BuildInbox(msgs, alias, inboxFactCap, inboxByteCap)
		path, werr := c.Run.WriteAgentInbox(alias, inbox)
		if werr != nil {
			c.brokerSkip.mark(alias)
			_ = c.appendJournal("broker-inbox", alias, werr.Error())
			return nil
		}
		if err := c.pushGuestInbox(ctx, alias, path); err != nil {
			c.brokerSkip.mark(alias)
			_ = c.appendJournal("broker-inbox", alias, err.Error())
			return nil
		}
		c.brokerSkip.clear(alias)
		return nil
	}); err != nil && first == nil {
		first = err
	}
	if err := c.pushRunControl(ctx); err != nil && first == nil {
		first = err
	}
	c.pushProviderHealth(ctx)
	c.pullEventTails(ctx)
	return first
}

func (c *Supervisor) scheduleArtifactSync(ctx context.Context) {
	if !c.artifactSharingOn() {
		return
	}
	go func() {
		if !artifactMu.TryLock() {
			return
		}
		defer artifactMu.Unlock()
		if err := c.syncCollectiveArtifacts(ctx); err != nil {
			_ = c.appendJournal("artifact-sync", "", err.Error())
		}
	}()
}

func waitArtifactSync(d time.Duration) {
	got := make(chan struct{})
	go func() {
		artifactMu.Lock()
		artifactMu.Unlock()
		close(got)
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-got:
	case <-timer.C:
	}
}

func (c *Supervisor) pullEventTails(ctx context.Context) {
	_ = c.eachReachableAgent(ctx, func(ctx context.Context, m Member) error {
		if c.agentTransportLive(m.Alias) {
			return nil
		}
		c.pullEventTail(ctx, m.Alias)
		return nil
	})
	c.refreshRunBudget()
}

func (c *Supervisor) drainOutbox(ctx context.Context, alias string) ([]byte, error) {
	if res, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", remoteGuestBin, "drain-outbox"}, brokerIOTimeout); err != nil || res.Code != 0 {
		return nil, tshCmdErr("rotate outbox "+alias, res, err)
	}
	tmp := filepath.Join(os.TempDir(), "swarm-drain-"+sanitizeHandle(c.Run.ID)+"-"+sanitizeHandle(alias)+".ndjson")
	defer os.Remove(tmp)
	res, err := c.Client.Run(ctx, []string{"beams", "scp", alias + ":" + remoteDrain, tmp}, brokerIOTimeout)
	if err != nil || res.Code != 0 {
		if missingRemoteDrain(res.Stderr) {
			return nil, nil // No pending outbox is an ordinary quiet tick.
		}
		return nil, guestRunErr("copy outbox "+alias, res, err)
	}
	// Same bounds as the HTTP exchange. shortcut: scp still copies the whole
	// file to a temp file first; check its size on the Beam if disk matters.
	if info, err := os.Stat(tmp); err == nil && info.Size() > agentTransportMaxBody {
		return nil, fmt.Errorf("outbox %s is larger than %d bytes", alias, agentTransportMaxBody)
	}
	data, rerr := os.ReadFile(tmp)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return nil, nil
		}
		return nil, rerr
	}
	if bytes.Count(data, []byte("\n")) > agentTransportMaxOutbox {
		return nil, fmt.Errorf("outbox %s has more than %d messages", alias, agentTransportMaxOutbox)
	}
	return data, nil
}

// missingRemoteDrain is an empty outbox. tsh says "file does not exist";
// OpenSSH says "no such file".
func missingRemoteDrain(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "no such file") || strings.Contains(s, "does not exist")
}

func (c *Supervisor) pushGuestInbox(ctx context.Context, alias, local string) error {
	if _, err := c.Client.Run(ctx, []string{"beams", "exec", alias, "--", "mkdir", "-p", remoteBoardDir}, brokerIOTimeout); err != nil {
		return err
	}
	res, err := c.Client.Run(ctx, []string{"beams", "scp", local, alias + ":" + remoteInbox}, brokerIOTimeout)
	if err != nil || res.Code != 0 {
		return guestRunErr("scp inbox "+alias, res, err)
	}
	return nil
}
