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
// Errors that only describe the destination (connection refused, reset, ...)
// happen while the path is alive and must keep the outbound's history intact:
// one refused target must not fail over a working outbound.
func IsPathDeadDialError(err error) bool {
	if err == nil || E.IsClosedOrCanceled(err) {
		return false
	}
	return errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.EHOSTDOWN) ||
		errors.Is(err, syscall.ENETDOWN)
}
