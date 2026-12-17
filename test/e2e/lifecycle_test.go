//go:build e2e

package e2e

import "testing"

func TestHarnessStartsAndStopsWithoutExternalAPIs(t *testing.T) {
	h := newHarness(t)
	h.stopServer()
	if h.server.ProcessState == nil || !h.server.ProcessState.Exited() {
		t.Fatal("server process is still running")
	}
}
