//go:build !js

package client

// yieldToRuntime is a no-op off the Web target; native builds run the engine on
// a real thread and never need to hand control back to an event loop.
func yieldToRuntime() {}
