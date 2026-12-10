package swarm

import (
	"encoding/json"
	"os"
)

// attemptRecord is durable accounting, including failed and cancelled turns.
type attemptRecord struct {
	RunID     string       `json:"run_id"`
	Round     int          `json:"round"`
	UTC       string       `json:"utc"`
	Provider  ProviderSpec `json:"provider"`
	Usage     Usage        `json:"usage"`
	Failovers []Failover   `json:"failovers,omitempty"`
	Error     string       `json:"error,omitempty"`
}

func appendAttempt(path string, a attemptRecord) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	data, err := json.Marshal(a)
	if err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
