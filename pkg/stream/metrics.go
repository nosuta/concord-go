package stream

import "sync/atomic"

// OpenEventCount and OpenEventNanos accumulate OpenEvent invocations and their
// total wall time. They are the store/read-path census instrumentation
// (STORE_TODO S0): a caller reads a delta across an operation to see how many
// wraps it decrypted and how much crypto that cost. The two atomic adds are
// negligible next to the NIP-44 open and Schnorr verify they measure, so the
// counters stay always-on rather than behind a build tag.
var (
	openEventCount atomic.Int64
	openEventNanos atomic.Int64
)

// OpenEventStats returns the cumulative OpenEvent count and nanoseconds since
// process start. Callers take a delta around the operation they measure; the
// values are process-global, so a test must not run in parallel with another
// that asserts on them.
func OpenEventStats() (count int64, nanos int64) {
	return openEventCount.Load(), openEventNanos.Load()
}
