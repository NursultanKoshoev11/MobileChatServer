package realtime

import (
	"runtime"
	"testing"
)

// goroutineAndBufferBytes is what a live client costs outside the heap the
// measurement below can see: two goroutine stacks (ReadPump and WritePump,
// 8 KiB each to start) and the connection's read and write buffers.
const goroutineAndBufferBytes = 2*8*1024 + 2*1024

// measurePerClientBytes allocates clients and reports the heap each one takes,
// so the ceiling test follows the Client struct and send buffer rather than a
// number written down once and forgotten.
func measurePerClientBytes(t *testing.T) uint64 {
	t.Helper()
	const sample = 2000
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	clients := make([]*Client, 0, sample)
	for i := 0; i < sample; i++ {
		clients = append(clients, &Client{Send: make(chan Event, sendBufferSize)})
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(clients)
	if after.HeapAlloc <= before.HeapAlloc {
		t.Skip("heap measurement was not usable in this run")
	}
	return (after.HeapAlloc-before.HeapAlloc)/sample + goroutineAndBufferBytes
}

// The connection ceiling used to promise far more memory than the API
// container has, so reaching it meant an OOM kill instead of a refused
// connection. This keeps the ceiling and the container's budget in step: raise
// maxTotalConnections and this test asks for API_MEM_LIMIT to go up with it.
func TestConnectionCeilingFitsTheMemoryBudget(t *testing.T) {
	perClient := measurePerClientBytes(t)
	atCeiling := uint64(maxTotalConnections) * perClient
	allowed := uint64(apiMemoryBudgetBytes) / websocketMemoryShare

	t.Logf("%d bytes per client, %d clients = %d MiB of a %d MiB budget (share 1/%d = %d MiB)",
		perClient, maxTotalConnections, atCeiling>>20, apiMemoryBudgetBytes>>20,
		websocketMemoryShare, allowed>>20)

	if atCeiling > allowed {
		t.Fatalf("maxTotalConnections=%d needs %d MiB, over the %d MiB WebSocket share of the API's %d MiB; lower the ceiling or raise API_MEM_LIMIT",
			maxTotalConnections, atCeiling>>20, allowed>>20, apiMemoryBudgetBytes>>20)
	}
}

// The per-user and per-IP caps have to stay under the total, or they promise
// room the hub will refuse.
func TestPerClientCapsStayUnderTheCeiling(t *testing.T) {
	if maxConnectionsPerUser > maxTotalConnections {
		t.Fatalf("maxConnectionsPerUser=%d is over maxTotalConnections=%d", maxConnectionsPerUser, maxTotalConnections)
	}
	if maxConnectionsPerIP > maxTotalConnections {
		t.Fatalf("maxConnectionsPerIP=%d is over maxTotalConnections=%d", maxConnectionsPerIP, maxTotalConnections)
	}
}
