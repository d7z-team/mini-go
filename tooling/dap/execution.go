package dap

import (
	"errors"
	"slices"

	protocol "github.com/google/go-dap"

	minigoruntime "github.com/d7z-team/mini-go/runtime"
)

func (s *Session) poll() error {
	if s.execution == nil {
		return nil
	}
	state := s.execution.State()
	if s.resumePending {
		s.resumePending = false
		if _, err := s.execution.Continue(); err != nil {
			return s.failExecution(err)
		}
	} else if state == minigoruntime.ExecutionRunning || state == minigoruntime.ExecutionPending {
		_, err := s.execution.Poll()
		if err != nil {
			return s.failExecution(err)
		}
	}
	return s.publishState()
}

func (s *Session) publishState() error {
	if s.execution == nil {
		return nil
	}
	if err := s.publishOutput(s.target.Output); err != nil {
		return err
	}
	switch s.execution.State() {
	case minigoruntime.ExecutionPaused:
		snapshot, err := s.execution.DebugSnapshot()
		if err != nil {
			return err
		}
		if snapshot.Epoch == s.lastEpoch {
			return nil
		}
		s.lastEpoch = snapshot.Epoch
		threadID := 1
		if len(snapshot.Threads) != 0 {
			threadID = int(snapshot.Threads[0].ID)
		}
		stop := protocol.StoppedEventBody{Reason: snapshot.Reason, ThreadId: threadID, AllThreadsStopped: true}
		if s.entry {
			s.entry = false
			stop.Reason = "entry"
		} else if snapshot.Reason == "breakpoint" && len(snapshot.Frames) > 0 {
			hits, err := s.checkBreakpoint(snapshot.Frames[0])
			if err != nil {
				stop.Description = err.Error()
			} else if len(hits) == 0 && s.rules != nil {
				// Resume on the next select iteration so an endless logpoint loop
				// cannot starve disconnect or terminate requests.
				s.resumePending = true
				return nil
			} else {
				stop.HitBreakpointIds = hits
			}
		}
		return s.send(&protocol.StoppedEvent{Event: s.event("stopped"), Body: stop})
	case minigoruntime.ExecutionCompleted:
		return s.finish(0)
	case minigoruntime.ExecutionFailed, minigoruntime.ExecutionCanceled:
		return s.finish(1)
	}
	return nil
}

func (s *Session) publishOutput(output OutputReader) error {
	if output == nil {
		return nil
	}
	for _, chunk := range output.Drain() {
		if err := s.outputEvent(chunk.Category, string(chunk.Data)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Session) outputEvent(category, text string) error {
	return s.send(&protocol.OutputEvent{Event: s.event("output"), Body: protocol.OutputEventBody{Category: category, Output: text}})
}

func (s *Session) failExecution(err error) error {
	if s.terminated {
		return nil
	}
	if flushErr := s.publishOutput(s.target.Output); flushErr != nil {
		return flushErr
	}
	if sendErr := s.outputEvent("stderr", err.Error()+"\n"); sendErr != nil {
		return sendErr
	}
	if s.breakOnPanic && s.execution != nil && s.target.Options.Debugger != nil {
		events := s.target.Options.Debugger.Events()
		if len(events) > 0 && events[len(events)-1].Kind == minigoruntime.EventPanic {
			event := events[len(events)-1]
			s.exception = err
			snap := minigoruntime.DebugSnapshot{Epoch: s.lastEpoch + 1, Reason: "exception", Threads: []minigoruntime.DebugThread{{ID: event.ExecutionContextID, Name: "panic"}}}
			for i, f := range event.Stack {
				snap.Frames = append(snap.Frames, minigoruntime.DebugFrame{
					ID: i + 1, ThreadID: event.ExecutionContextID, Generation: f.Generation, ProgramHash: f.ProgramHash,
					SourceHash: f.SourceHash, SymbolsHash: f.SymbolsHash, ModulePath: f.ModulePath, FunctionID: f.FunctionID,
					HasSymbols: f.Loc.File != "", File: f.Loc.File, Line: f.Loc.Line, Column: f.Loc.Column,
				})
			}
			s.fatalSnapshot = snap
			return s.send(&protocol.StoppedEvent{Event: s.event("stopped"), Body: protocol.StoppedEventBody{Reason: "exception", Description: "Uncaught panic", Text: err.Error(), ThreadId: int(event.ExecutionContextID), AllThreadsStopped: true}})
		}
	}
	return s.finish(1)
}

func (s *Session) finish(code int) error {
	if s.terminated {
		return nil
	}
	s.terminated = true
	output := s.target.Output
	s.closeTarget()
	if err := s.publishOutput(output); err != nil {
		return err
	}
	if err := s.send(&protocol.ExitedEvent{Event: s.event("exited"), Body: protocol.ExitedEventBody{ExitCode: code}}); err != nil {
		return err
	}
	return s.send(&protocol.TerminatedEvent{Event: s.event("terminated")})
}

func (s *Session) requirePaused() error {
	if s.resumePending || s.execution == nil || s.execution.State() != minigoruntime.ExecutionPaused {
		return errors.New("execution is not paused")
	}
	return nil
}

func (s *Session) debugSnapshot() (minigoruntime.DebugSnapshot, error) {
	if s.exception != nil {
		snapshot := s.fatalSnapshot
		snapshot.Frames = slices.Clone(snapshot.Frames)
		return snapshot, nil
	}
	if err := s.requirePaused(); err != nil {
		return minigoruntime.DebugSnapshot{}, err
	}
	return s.execution.DebugSnapshot()
}
