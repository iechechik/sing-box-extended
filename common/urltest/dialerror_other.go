//go:build !unix

package urltest

import (
	E "github.com/sagernet/sing/common/exceptions"
)

// IsPathDeadDialError reports whether a dial error indicates that the outbound
// path itself is dead, so the URLTest history of the outbound should be dropped
// and the group should re-evaluate its selection.
func IsPathDeadDialError(err error) bool {
	return err != nil && !E.IsClosedOrCanceled(err)
}
