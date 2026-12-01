//go:build linux

package privdrop

import (
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// TestExecForwardsSignals sends SIGHUP to this process; a late one must not
// kill the test binary.
func TestMain(m *testing.M) {
	sink := make(chan os.Signal, 1)
	signal.Notify(sink, syscall.SIGHUP)
	go func() {
		for range sink {
		}
	}()
	os.Exit(m.Run())
}

// A SIGHUP with no test handler registered (as when one lands after
// TestExecForwardsSignals returned) must not end the binary.
func TestLateSIGHUPDoesNotKill(t *testing.T) {
	_ = syscall.Kill(os.Getpid(), syscall.SIGHUP)
	time.Sleep(200 * time.Millisecond)
}
