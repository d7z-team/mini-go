package runtime

import (
	"context"
	"errors"
	"sync/atomic"
)

// ErrServiceBusy means the shared service budget cannot admit more work.
var ErrServiceBusy = errors.New("Mini-Go service capacity exhausted")

// ServiceBudgetOptions bounds work admitted by one host. Zero selects defaults.
type ServiceBudgetOptions struct {
	MaxInstances       int
	MaxBuilds          int
	MaxRequests        int
	MaxHeldResultBytes int64
}

// ServiceBudget is shared by the host across its engines, image loads and
// instances. Admission is nonblocking so callers can bound their own queues.
// Use NewServiceBudget to initialize it.
type ServiceBudget struct {
	instances, builds, requests, heldResults serviceQuota
}

func NewServiceBudget(options ServiceBudgetOptions) (*ServiceBudget, error) {
	if options.MaxInstances < 0 || options.MaxBuilds < 0 || options.MaxRequests < 0 || options.MaxHeldResultBytes < 0 {
		return nil, errors.New("service capacity limits cannot be negative")
	}
	if options.MaxInstances == 0 {
		options.MaxInstances = 16
	}
	if options.MaxBuilds == 0 {
		options.MaxBuilds = 2
	}
	if options.MaxRequests == 0 {
		options.MaxRequests = 64
	}
	if options.MaxHeldResultBytes == 0 {
		options.MaxHeldResultBytes = 128 << 20
	}
	return &ServiceBudget{
		instances:   serviceQuota{limit: int64(options.MaxInstances)},
		builds:      serviceQuota{limit: int64(options.MaxBuilds)},
		requests:    serviceQuota{limit: int64(options.MaxRequests)},
		heldResults: serviceQuota{limit: options.MaxHeldResultBytes},
	}, nil
}

type ServiceUsage struct {
	Instances, PeakInstances             int64
	Builds, PeakBuilds                   int64
	Requests, PeakRequests               int64
	HeldResultBytes, PeakHeldResultBytes int64
}

func (b *ServiceBudget) Usage() ServiceUsage {
	if b == nil {
		return ServiceUsage{}
	}
	return ServiceUsage{
		Instances: b.instances.used.Load(), PeakInstances: b.instances.peak.Load(),
		Builds: b.builds.used.Load(), PeakBuilds: b.builds.peak.Load(),
		Requests: b.requests.used.Load(), PeakRequests: b.requests.peak.Load(),
		HeldResultBytes: b.heldResults.used.Load(), PeakHeldResultBytes: b.heldResults.peak.Load(),
	}
}

// BeginBuild acquires one compile/load slot. Release it after the program has
// been prepared. A nil budget leaves admission with the caller.
func (b *ServiceBudget) BeginBuild(ctx context.Context) (func(), error) {
	if b == nil {
		return (*serviceQuota)(nil).reserve(ctx, 1)
	}
	return b.builds.reserve(ctx, 1)
}

// ReserveResult reserves bytes for a result owned by the caller. Reserve the
// configured snapshot limit before calling, then release when all references
// to the result and execution handle are dropped.
func (b *ServiceBudget) ReserveResult(ctx context.Context, bytes int64) (func(), error) {
	if bytes <= 0 {
		return nil, errors.New("result reservation must be positive")
	}
	if b == nil {
		return (*serviceQuota)(nil).reserve(ctx, bytes)
	}
	return b.heldResults.reserve(ctx, bytes)
}

type serviceQuota struct {
	limit      int64
	used, peak atomic.Int64
}

func (q *serviceQuota) reserve(ctx context.Context, amount int64) (func(), error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if q == nil {
		return func() {}, nil
	}
	for {
		used := q.used.Load()
		if amount > q.limit-used {
			return nil, ErrServiceBusy
		}
		if !q.used.CompareAndSwap(used, used+amount) {
			continue
		}
		for peak := q.peak.Load(); peak < used+amount; peak = q.peak.Load() {
			if q.peak.CompareAndSwap(peak, used+amount) {
				break
			}
		}
		break
	}
	var released atomic.Bool
	return func() {
		if released.CompareAndSwap(false, true) {
			q.used.Add(-amount)
		}
	}, nil
}
