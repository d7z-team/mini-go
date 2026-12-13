package rpc

import "sync"

// endpointReceipt transfers one receive reservation from assembly to its consumer.
type endpointReceipt struct {
	once  sync.Once
	owner *Endpoint
	bytes int
}

func (receipt *endpointReceipt) release() {
	receipt.returnCredit(false)
}

func (receipt *endpointReceipt) returnCredit(wait bool) {
	if receipt == nil {
		return
	}
	receipt.once.Do(func() {
		e := receipt.owner
		e.mu.Lock()
		delete(e.receipts, receipt)
		e.receivedBytes -= receipt.bytes
		open := e.state == endpointOpen
		e.mu.Unlock()
		e.options.Budget.release(receipt.bytes, 0)
		if open {
			write := e.write
			if wait {
				write = e.writeAndWait
			}
			if err := write(endpointFrame{Kind: "credit", Origin: e.origin, Binding: uint64(receipt.bytes)}); err != nil {
				e.fail(err)
			}
		}
	})
}

func (e *Endpoint) removeResultLocked(id uint64) {
	if entry, ok := e.results[id]; ok {
		delete(e.results, id)
		e.resultBytes -= entry.bytes
		e.options.Budget.release(entry.bytes, 0)
	}
}
