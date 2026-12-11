package ui

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const interruptConfirmWindow = 2 * time.Second

// InterruptContext cancels on SIGTERM immediately. Ctrl+C (SIGINT) on an
// interactive terminal warns once and cancels only on a second press within
// interruptConfirmWindow. After the window, the next Ctrl+C warns again.
func InterruptContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go watchInterrupt(ctx, cancel, ch, confirmInterrupt, func() {
		Active.Warn("press Ctrl+C again to quit")
	}, interruptConfirmWindow)
	return ctx, func() {
		signal.Stop(ch)
		cancel()
	}
}

func confirmInterrupt() bool {
	return Active != nil && Active.interactive && !Active.quiet
}

func watchInterrupt(ctx context.Context, cancel context.CancelFunc, signals <-chan os.Signal, confirm func() bool, warn func(), window time.Duration) {
	armed := false
	var armTimer *time.Timer
	var armC <-chan time.Time
	stopArm := func() {
		if armTimer != nil {
			armTimer.Stop()
		}
	}
	defer stopArm()
	for {
		select {
		case sig, ok := <-signals:
			if !ok {
				return
			}
			if sig == syscall.SIGTERM || confirm == nil || !confirm() {
				cancel()
				return
			}
			if armed {
				cancel()
				return
			}
			armed = true
			if warn != nil {
				warn()
			}
			if window <= 0 {
				continue
			}
			if armTimer == nil {
				armTimer = time.NewTimer(window)
			} else {
				if !armTimer.Stop() {
					select {
					case <-armTimer.C:
					default:
					}
				}
				armTimer.Reset(window)
			}
			armC = armTimer.C
		case <-armC:
			armed = false
			armC = nil
		case <-ctx.Done():
			return
		}
	}
}
