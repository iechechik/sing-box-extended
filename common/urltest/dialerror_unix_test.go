//go:build unix

package urltest

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"

	E "github.com/sagernet/sing/common/exceptions"
)

type dialTimeoutError struct{}

func (dialTimeoutError) Error() string   { return "i/o timeout" }
func (dialTimeoutError) Timeout() bool   { return true }
func (dialTimeoutError) Temporary() bool { return true }

func opErr(errno syscall.Errno) error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: errno}}
}

func TestIsPathDeadDialErrorTrue(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EHOSTDOWN, syscall.ENETDOWN, syscall.ENETUNREACH} {
		if !IsPathDeadDialError(errno) {
			t.Fatalf("raw %v должен считаться dead-path", errno)
		}
		if !IsPathDeadDialError(opErr(errno)) {
			t.Fatalf("%v в net.OpError/os.SyscallError должен считаться dead-path", errno)
		}
		if !IsPathDeadDialError(E.Cause(errno, "wrap")) {
			t.Fatalf("%v в E.Cause должен считаться dead-path", errno)
		}
	}
}

func TestIsPathDeadDialErrorFalse(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"EHOSTUNREACH raw", syscall.EHOSTUNREACH},
		{"EHOSTUNREACH wrapped", opErr(syscall.EHOSTUNREACH)},
		{"ECONNREFUSED", opErr(syscall.ECONNREFUSED)},
		{"ECONNRESET", opErr(syscall.ECONNRESET)},
		{"timeout", &net.OpError{Op: "dial", Net: "tcp", Err: dialTimeoutError{}}},
		{"EOF", io.EOF},
		{"closed", os.ErrClosed},
		{"canceled", context.Canceled},
		{"plain", errors.New("boom")},
	}
	for _, c := range cases {
		if IsPathDeadDialError(c.err) {
			t.Fatalf("%s не должен считаться dead-path", c.name)
		}
	}
}
