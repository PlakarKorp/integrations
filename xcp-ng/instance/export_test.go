package instance

import (
	"testing"
	"time"
)

// SetRetryDelay shortens the pause between destroy attempts for one test.
func SetRetryDelay(t *testing.T, d time.Duration) {
	old := retryDelay
	retryDelay = d
	t.Cleanup(func() { retryDelay = old })
}

// SetShutdownTimeout shortens the time a VM gets to shut down for one test.
func SetShutdownTimeout(t *testing.T, d time.Duration) {
	old := shutdownTimeout
	shutdownTimeout = d
	t.Cleanup(func() { shutdownTimeout = old })
}
