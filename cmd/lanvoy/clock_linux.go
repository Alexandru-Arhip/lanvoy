package main

import "golang.org/x/sys/unix"

// timeFromNetwork reports whether the kernel's clock was set over the
// network, as timedatectl's "System clock synchronized" does: its maximum
// error, which a time service keeps small, is under 16 seconds.
func timeFromNetwork() bool {
	var tx unix.Timex
	_, err := unix.Adjtimex(&tx)
	return err == nil && tx.Maxerror < 16_000_000
}
