package rpc

// Limits bounds one RPC session. Zero fields select protocol defaults.
type Limits struct {
	MaxFrameBytes      int
	MaxMessageBytes    int
	MaxInFlightBytes   int
	MaxBindings        int
	MaxPendingCalls    int
	MaxPendingResults  int
	MaxPendingControls int
	MaxResources       int
	MaxMethods         int
	MaxValueDepth      int
	MaxValueElements   int
}

// NormalizeLimits fills zero-valued limits with bounded protocol defaults.
func NormalizeLimits(limits Limits) Limits { return normalizeLimits(limits) }

// ValidateLimits checks common limits. Endpoint transport adds frame and window constraints.
func ValidateLimits(l Limits) error {
	if l.MaxFrameBytes < 0 || l.MaxMessageBytes < 0 || l.MaxInFlightBytes < 0 ||
		l.MaxBindings < 0 || l.MaxPendingCalls < 0 || l.MaxPendingResults < 0 || l.MaxPendingControls < 0 ||
		l.MaxResources < 0 || l.MaxMethods < 0 || l.MaxValueDepth < 0 || l.MaxValueElements < 0 {
		return StatusError{Code: CodeInvalidArgument, Message: "RPC limits must not be negative"}
	}
	return nil
}

func normalizeLimits(limits Limits) Limits {
	if limits.MaxFrameBytes == 0 {
		limits.MaxFrameBytes = 1 << 20
	}
	if limits.MaxMessageBytes == 0 {
		limits.MaxMessageBytes = 8 << 20
	}
	if limits.MaxInFlightBytes == 0 {
		limits.MaxInFlightBytes = 16 << 20
	}
	if limits.MaxBindings == 0 {
		limits.MaxBindings = 4096
	}
	if limits.MaxPendingCalls == 0 {
		limits.MaxPendingCalls = 1024
	}
	if limits.MaxPendingResults == 0 {
		limits.MaxPendingResults = 1024
	}
	if limits.MaxPendingControls == 0 {
		limits.MaxPendingControls = 4096
	}
	if limits.MaxResources == 0 {
		limits.MaxResources = 65_536
	}
	if limits.MaxMethods == 0 {
		limits.MaxMethods = 4096
	}
	if limits.MaxValueDepth == 0 {
		limits.MaxValueDepth = 128
	}
	if limits.MaxValueElements == 0 {
		limits.MaxValueElements = 1_000_000
	}
	return limits
}
