//go:build !unix

package exechost

import (
	"context"
	"errors"
	"os"
)

// NativeSupported reports whether this platform provides native child processes.
const NativeSupported = false

var errBrokenPipe = errors.New("broken pipe")

func startNative(context.Context, Spec, []*stream) (*os.Process, bool, error) {
	return nil, false, errors.ErrUnsupported
}

func signalNative(*os.Process, int32) error { return errors.ErrUnsupported }
func (*child) supervise(context.Context) {
	panic("unsupported process service")
}
