package runtime

import (
	"context"
	"fmt"
	"io"

	"github.com/d7z-team/mini-go/ffi"
)

// readEntropy returns an owned prefix. Only the VM owner writes it back to the slice.
func readEntropy(ctx context.Context, reader io.Reader, size int) ffi.Result {
	data := make([]byte, size)
	var n int
	var err error
	if cancellable, ok := reader.(interface {
		ReadContext(context.Context, []byte) (int, error)
	}); ok {
		n, err = cancellable.ReadContext(ctx, data)
	} else {
		n, err = reader.Read(data)
	}
	if n < 0 || n > len(data) {
		err = fmt.Errorf("crypto/rand: invalid read count %d", n)
		n = 0
	} else if n == 0 && err == nil {
		err = io.ErrNoProgress
	}
	return ffi.Result{Payload: data[:n], Err: err}
}

func cryptoRandReadResult(n int, err error) []vmValue {
	message := ""
	ok := err == nil
	if err != nil {
		message = err.Error()
	}
	return []vmValue{
		newVMValue("Int", int64(n)),
		newVMValue("String", message),
		newVMValue("Bool", ok),
	}
}
