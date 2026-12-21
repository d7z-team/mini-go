package rpc

import "sync"

// Budget bounds bytes and handler concurrency shared by Endpoints or Host sessions.
// A nil budget imposes no additional process-wide limit.
type Budget struct {
	mu              sync.Mutex
	maxBytes, bytes int
	maxCalls, calls int
}

// NewBudget creates a bounded shared owner for wire bytes and admitted handlers.
func NewBudget(maxBytes, maxCalls int) (*Budget, error) {
	if maxBytes <= 0 || maxCalls <= 0 {
		return nil, StatusError{Code: CodeInvalidArgument, Message: "RPC budget limits must be positive"}
	}
	return &Budget{maxBytes: maxBytes, maxCalls: maxCalls}, nil
}

func (b *Budget) acquire(bytes, calls int) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if bytes > b.maxBytes-b.maxBytes/8-b.bytes || calls > b.maxCalls-b.calls {
		return false
	}
	b.bytes += bytes
	b.calls += calls
	return true
}

func (b *Budget) reserveUpTo(n int) int {
	if n <= 0 {
		return 0
	}
	if b == nil {
		return n
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	grant := max(0, min(n, b.maxBytes-b.maxBytes/8-b.bytes))
	b.bytes += grant
	return grant
}

func (b *Budget) acquireControl(bytes int) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if bytes > b.maxBytes-b.bytes {
		return false
	}
	b.bytes += bytes
	return true
}

func (b *Budget) release(bytes, calls int) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.bytes -= bytes
	b.calls -= calls
	b.mu.Unlock()
}

// Usage reports currently owned wire bytes and admitted handlers.
func (b *Budget) Usage() (bytes, calls int) {
	if b == nil {
		return 0, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bytes, b.calls
}
