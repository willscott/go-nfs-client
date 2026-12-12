// SPDX-License-Identifier: BSD-2-Clause
package nfs

import (
	"testing"
	"time"
)

func TestCloseStopsCacheCleanup(t *testing.T) {
	target := serveReadCursor(t, 0).Target
	done := make(chan struct{})
	go func() {
		target.cleanupCache()
		close(done)
	}()
	target.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cache cleanup still running after Close")
	}
}
