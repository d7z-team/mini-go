package runtime

func timeNow(ctx intrinsicContext, _ []vmValue) ([]vmValue, error) {
	ctx.vm.hostMu.Lock()
	now := ctx.vm.clock.Now()
	ctx.vm.hostMu.Unlock()
	return []vmValue{
		newVMValue("Int64", now.Unix()),
		newVMValue("Int64", int64(now.Nanosecond())),
	}, nil
}
