//go:build unix && !linux

package exechost

import "os"

// Only signal a numeric group while its leader is still alive.
type processGroup struct{}

func watchGroup(*os.Process) processGroup { return processGroup{} }
func (processGroup) kill() bool           { return false }
func (processGroup) active() bool         { return false }
func (processGroup) close()               {}
