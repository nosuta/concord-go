//go:build js

package client

import "time"

// yieldToRuntime hands control back to the browser's event loop so the Web
// worker can service queued RPC messages while a long fold or relay backfill
// runs. Go's wasm runtime only returns to JavaScript when every goroutine is
// blocked; a tight decrypt/apply loop otherwise starves the worker and every
// RPC times out (GUI-27). time.Sleep blocks this goroutine on a timer, which
// is enough to let the runtime drain pending messages. It is a no-op cost on
// native builds.
func yieldToRuntime() {
	time.Sleep(time.Millisecond)
}
