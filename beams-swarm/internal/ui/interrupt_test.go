package ui

import (
	"context"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestWatchInterruptRequiresSecondSIGINT(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan os.Signal, 2)
	var warns atomic.Int32
	go watchInterrupt(ctx, cancel, ch, func() bool { return true }, func() { warns.Add(1) }, 0)
	ch <- os.Interrupt
	select {
	case <-ctx.Done():
		t.Fatal("first Ctrl+C cancelled")
	case <-time.After(50 * time.Millisecond):
	}
	if warns.Load() != 1 {
		t.Fatalf("warns=%d", warns.Load())
	}
	ch <- os.Interrupt
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("second Ctrl+C did not cancel")
	}
}

func TestWatchInterruptSIGTERMCancelsImmediately(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan os.Signal, 1)
	go watchInterrupt(ctx, cancel, ch, func() bool { return true }, func() { t.Error("warned on SIGTERM") }, time.Second)
	ch <- syscall.SIGTERM
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("SIGTERM did not cancel")
	}
}

func TestWatchInterruptNonInteractiveCancelsOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan os.Signal, 1)
	go watchInterrupt(ctx, cancel, ch, func() bool { return false }, func() { t.Error("warned when confirm is off") }, time.Second)
	ch <- os.Interrupt
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("non-interactive Ctrl+C did not cancel")
	}
}

func TestWatchInterruptRearmsAfterWindow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan os.Signal, 2)
	var warns atomic.Int32
	go watchInterrupt(ctx, cancel, ch, func() bool { return true }, func() { warns.Add(1) }, 40*time.Millisecond)
	ch <- os.Interrupt
	time.Sleep(80 * time.Millisecond)
	select {
	case <-ctx.Done():
		t.Fatal("Ctrl+C after confirm window cancelled")
	default:
	}
	ch <- os.Interrupt
	select {
	case <-ctx.Done():
		t.Fatal("first Ctrl+C after rearm cancelled")
	case <-time.After(10 * time.Millisecond):
	}
	if warns.Load() != 2 {
		t.Fatalf("warns=%d", warns.Load())
	}
	ch <- os.Interrupt
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("second Ctrl+C after rearm did not cancel")
	}
}
