package swarm

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Writers and rotation share a separate inode lock. Rotating an open outbox
// without this lock can lose appends to the old file.
func lockGuestOutbox() (*os.File, error) {
	if err := os.MkdirAll(guestBoardDir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(guestBoardDir, "outbox.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func guestDrainOutbox() error {
	lock, err := lockGuestOutbox()
	if err != nil {
		return err
	}
	defer unlockProcess(lock)
	drain := filepath.Join(guestBoardDir, "outbox.drain")
	if info, err := os.Stat(drain); err == nil && info.Size() > 0 {
		return nil // An unacknowledged batch must be replayed unchanged.
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	outbox := filepath.Join(guestBoardDir, "outbox.ndjson")
	if info, err := os.Stat(outbox); err == nil && info.Size() > 0 {
		return os.Rename(outbox, drain)
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
