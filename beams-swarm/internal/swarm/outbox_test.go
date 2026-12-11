package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gravitational/teleport-toys/beams-swarm/internal/core"
)

func TestConcurrentOutboxWritersPreservePendingBatch(t *testing.T) {
	observerGuestFixture(t)
	if err := guestQueue(Message{ID: "pending", Kind: KindAsk, Text: "first batch"}); err != nil {
		t.Fatal(err)
	}
	if err := guestDrainOutbox(); err != nil {
		t.Fatal(err)
	}
	drain := filepath.Join(guestBoardDir, "outbox.drain")
	original, err := os.ReadFile(drain)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for writer := 0; writer < 8; writer++ {
		wg.Add(1)
		go func(writer int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				if err := guestQueue(Message{ID: fmt.Sprintf("%d-%d", writer, i), Kind: KindAsk, Text: "next batch"}); err != nil {
					t.Error(err)
				}
				if err := guestDrainOutbox(); err != nil {
					t.Error(err)
				}
			}
		}(writer)
	}
	wg.Wait()
	pending, err := os.ReadFile(drain)
	if err != nil || string(pending) != string(original) {
		t.Fatalf("unacknowledged batch changed: %v", err)
	}
	if err := os.Remove(drain); err != nil {
		t.Fatal(err)
	} // supervisor acknowledgment
	if err := guestDrainOutbox(); err != nil {
		t.Fatal(err)
	}
	next := readNDJSON[Message](drain)
	seen := map[string]bool{}
	for _, msg := range next {
		seen[msg.ID] = true
	}
	if len(next) != 96 || len(seen) != 96 {
		t.Fatalf("lost concurrent appends: messages=%d ids=%d", len(next), len(seen))
	}
}

func TestBrokerRetiresBatchOnlyAfterCanonicalPersistence(t *testing.T) {
	rc := regressionRun(t)
	rc.Members = []Member{{Beam: core.Beam{Alias: "alpha"}}}
	line, _ := json.Marshal(Message{ID: "durable", RunID: rc.ID, Kind: KindAsk, Text: "fixture question"})
	ack := 0
	c := &Supervisor{Run: rc, State: &State{Beams: rc.Members}, Experiment: &Experiment{Research: Research{Communication: CommunicationBoard}},
		Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
			joined := strings.Join(args, " ")
			if len(args) > 3 && args[1] == "scp" && args[2] == "alpha:"+remoteDrain {
				return Result{}, os.WriteFile(args[3], append(line, '\n'), 0o600)
			}
			if strings.Contains(joined, "rm -f "+remoteDrain) {
				messages, err := rc.LoadBoard()
				if err != nil || len(messages) != 1 || messages[0].ID != "durable" {
					t.Errorf("ACK preceded persistence: %+v %v", messages, err)
				}
				ack++
			}
			if strings.Contains(joined, " observe ") {
				data, _ := json.Marshal(ObserverSnapshot{RunID: rc.ID})
				return Result{Stdout: string(data)}, nil
			}
			return Result{}, nil
		}},
	}
	if err := os.Mkdir(rc.boardPath(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.BrokerTick(context.Background()); err == nil || ack != 0 {
		t.Fatalf("failed write retired batch: err=%v ACKs=%d", err, ack)
	}
	if err := os.Remove(rc.boardPath()); err != nil {
		t.Fatal(err)
	}
	if err := c.BrokerTick(context.Background()); err != nil || ack != 1 {
		t.Fatalf("retry did not persist/retire: err=%v ACKs=%d", err, ack)
	}
	// Failed retirement/replayed remote data cannot duplicate board facts.
	if err := c.BrokerTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	messages, err := rc.LoadBoard()
	if err != nil || len(messages) != 1 {
		t.Fatalf("replayed batch duplicated canonical messages: %+v %v", messages, err)
	}
}

func TestDrainOutboxExecsGuestBinary(t *testing.T) {
	rc := regressionRun(t)
	var got [][]string
	c := &Supervisor{Run: rc, Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
		got = append(got, append([]string(nil), args...))
		if strings.Contains(strings.Join(args, " "), "scp") {
			return Result{Code: 1, Stderr: "No such file or directory"}, nil
		}
		return Result{}, nil
	}}}
	data, err := c.drainOutbox(context.Background(), "alpha")
	if err != nil || data != nil {
		t.Fatalf("quiet drain %v %q", err, data)
	}
	joined := fmt.Sprintf("%v", got)
	if !strings.Contains(joined, remoteGuestBin) || !strings.Contains(joined, "drain-outbox") {
		t.Fatalf("exec %v", got)
	}
	if strings.Contains(joined, "bash") {
		t.Fatalf("drain used a login shell: %v", got)
	}
}

func TestDrainOutboxRefusesMoreThanTheExchangeAccepts(t *testing.T) {
	rc := regressionRun(t)
	drain := strings.Repeat("{}\n", agentTransportMaxOutbox+1)
	c := &Supervisor{Run: rc, Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
		if args[1] == "scp" {
			return Result{}, os.WriteFile(args[3], []byte(drain), 0o600)
		}
		return Result{}, nil
	}}}
	if _, err := c.drainOutbox(context.Background(), "alpha"); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("flooded outbox accepted: %v", err)
	}
	drain = drain[3:]
	if data, err := c.drainOutbox(context.Background(), "alpha"); err != nil || len(data) != len(drain) {
		t.Fatalf("outbox at the cap refused: %v", err)
	}
}

func TestDrainOutboxQuietWhenTeleportSaysMissing(t *testing.T) {
	rc := regressionRun(t)
	c := &Supervisor{Run: rc, Client: &Client{transport: func(_ context.Context, args []string, _ time.Duration) (Result, error) {
		if strings.Contains(strings.Join(args, " "), "scp") {
			return Result{Code: 1, Stderr: "ERROR: could not access remote path \"/home/beams/swarm/board/outbox.drain\"\n\tfile does not exist\n"}, nil
		}
		return Result{}, nil
	}}}
	data, err := c.drainOutbox(context.Background(), "eager-apex")
	if err != nil || data != nil {
		t.Fatalf("missing drain file was an error: %v %q", err, data)
	}
}

func TestOutboxRotationErrorAndStaleLifecycleAreRetained(t *testing.T) {
	rc := regressionRun(t)
	c := &Supervisor{Run: rc, Client: &Client{transport: func(context.Context, []string, time.Duration) (Result, error) {
		return Result{Code: 1, Stderr: "rotation failed"}, nil
	}}}
	if _, err := c.drainOutbox(context.Background(), "alpha"); err == nil {
		t.Fatal("nonzero rotation exit was ignored")
	}
	c.Client.transport = func(_ context.Context, args []string, _ time.Duration) (Result, error) {
		if args[1] == "scp" {
			return Result{Code: 1, Stderr: "transport disconnected"}, context.DeadlineExceeded
		}
		return Result{}, nil
	}
	if _, err := c.drainOutbox(context.Background(), "alpha"); err == nil {
		t.Fatal("copy transport failure was treated as a quiet tick")
	}
	line, _ := json.Marshal(Message{ID: "stale", RunID: "run-other", Kind: "RESEARCHER_STARTED", Text: "old process"})
	if _, _, err := rc.ingestOutboxDurable(line, "RESEARCHER-alpha"); err != nil {
		t.Fatal(err)
	}
	if err := c.ingestLifecycle(line, "RESEARCHER-alpha"); err != nil {
		t.Fatal(err)
	}
	journal := readNDJSON[JournalEvent](rc.journalPath())
	for _, event := range journal {
		if event.Kind == "researcher_started" {
			t.Fatalf("foreign lifecycle contaminated run: %+v", event)
		}
	}
}
