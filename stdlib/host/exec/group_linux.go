package exechost

import (
	"os"

	"golang.org/x/sys/unix"
)

// Linux 6.9 added PIDFD_SIGNAL_PROCESS_GROUP. A retained pidfd avoids
// signalling a reused numeric group after the original leader exits.
const signalProcessGroup = 1 << 2

type processGroup int

func watchGroup(proc *os.Process) processGroup {
	fd, err := unix.PidfdOpen(proc.Pid, 0)
	if err != nil {
		return -1
	}
	return processGroup(fd)
}

func (g processGroup) kill() bool {
	return g >= 0 && unix.PidfdSendSignal(int(g), unix.SIGKILL, nil, signalProcessGroup) == nil
}

func (g processGroup) active() bool {
	return g >= 0 && unix.PidfdSendSignal(int(g), 0, nil, signalProcessGroup) == nil
}

func (g processGroup) close() {
	if g >= 0 {
		_ = unix.Close(int(g))
	}
}
