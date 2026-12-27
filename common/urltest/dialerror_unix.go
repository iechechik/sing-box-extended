//go:build unix

package urltest

import (
	"errors"
	"syscall"

	E "github.com/sagernet/sing/common/exceptions"
)

// IsPathDeadDialError reports whether a dial error indicates that the outbound
// path itself is dead, so the URLTest history of the outbound should be dropped
// and the group should re-evaluate its selection.
//
// Errors that only describe the destination (connection refused, reset, timeout,
// EHOSTUNREACH/ENETUNREACH from an ICMP reply of the remote side, ...) happen
// while the path may be alive and must keep the outbound's history intact: one
// unreachable target must not fail over a working outbound. Repeated destination
// errors are handled by URLTestGroup.noteDialFailure: after a few consecutive
// dial failures the outbound is probed and its history is dropped only if the
// probe fails too.
func IsPathDeadDialError(err error) bool {
	if err == nil || E.IsClosedOrCanceled(err) {
		return false
	}
	return errors.Is(err, syscall.EHOSTDOWN) ||
		errors.Is(err, syscall.ENETDOWN) ||
		errors.Is(err, syscall.ENETUNREACH)
}
