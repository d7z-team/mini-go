package runtime

import "testing"

// Hand-built fixtures prepare storage before entering the execution path.
// Concurrent fixtures prepare the shared function before starting workers.
func newTestFrame(t testing.TB, module *moduleInstance, function *loadedFunction, args []vmValue, captured []*slot, executionContextID int64, batches ...*managedAllocationBatch) (*frame, bool, error) {
	t.Helper()
	if function.Storage == nil {
		if err := prepareFrameStorage(function, module); err != nil {
			t.Fatal(err)
		}
	}
	return newFrame(module, function, args, captured, executionContextID, batches...)
}
