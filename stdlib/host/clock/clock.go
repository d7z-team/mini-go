// Package clock provides the optional wall time sample for an instance.
package clock

import (
	"context"
	"time"
)

// System reads the local host wall clock once per sample.
type System struct{}

func (System) Sample(context.Context) (int64, int32, error) {
	now := time.Now()
	return now.Unix(), int32(now.Nanosecond()), nil
}
