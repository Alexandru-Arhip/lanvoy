//go:build !linux

package main

// timeFromNetwork reports, where the kernel does not say, that the clock
// was not set over the network.
func timeFromNetwork() bool { return false }
