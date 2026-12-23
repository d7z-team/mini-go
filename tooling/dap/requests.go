package dap

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	protocol "github.com/google/go-dap"

	minigoruntime "github.com/d7z-team/mini-go/runtime"
)

func (s *Session) handle(ctx context.Context, message protocol.Message) (bool, error) {
	request, ok := message.(protocol.RequestMessage)
	if !ok {
		return false, nil
	}
	base := request.GetRequest()
	if !s.initialized && base.Command != "initialize" {
		return false, s.sendError(base, "debug adapter is not initialized")
	}
	if s.terminated && base.Command != "disconnect" && base.Command != "terminate" {
		return false, s.sendError(base, "debug session ended")
	}
	switch value := message.(type) {
	case *protocol.SourceRequest:
		text, err := s.sourceContent(ctx, value.Arguments.SourceReference)
		if err != nil {
			return false, s.sendError(base, err.Error())
		}
		return false, s.send(&protocol.SourceResponse{Response: s.response(base), Body: protocol.SourceResponseBody{Content: text, MimeType: "text/x-mini-go"}})
	case *protocol.InitializeRequest:
		if s.initialized {
			return false, s.sendError(base, "debug adapter is already initialized")
		}
		s.linesStartAt1, s.columnsStartAt1 = value.Arguments.LinesStartAt1, value.Arguments.ColumnsStartAt1
		if value.Arguments.PathFormat != "" {
			if value.Arguments.PathFormat != "path" && value.Arguments.PathFormat != "uri" {
				return false, s.sendError(base, "pathFormat must be path or uri")
			}
			s.pathFormat = value.Arguments.PathFormat
		}
		s.initialized = true
		return false, s.send(&protocol.InitializeResponse{Response: s.response(base), Body: protocol.Capabilities{
			SupportsConfigurationDoneRequest: true, SupportsTerminateRequest: true,
			SupportsEvaluateForHovers: true, SupportsConditionalBreakpoints: true, SupportsLogPoints: true,
			SupportsExceptionInfoRequest: true,
			ExceptionBreakpointFilters:   []protocol.ExceptionBreakpointsFilter{{Filter: "uncaught", Label: "Uncaught panic"}},
		}})
	case *protocol.LaunchRequest:
		if s.launched {
			return false, s.sendError(base, "debug target is already launched")
		}
		var config LaunchConfig
		if err := json.Unmarshal(value.Arguments, &config); err != nil {
			return false, s.sendError(base, "invalid launch arguments: "+err.Error())
		}
		if strings.TrimSpace(config.Directory) == "" {
			config.Directory = "."
		}
		if s.launcher == nil {
			return false, s.sendError(base, "debug launcher is not configured")
		}
		target, err := s.launcher(ctx, config)
		if err != nil {
			return false, s.sendError(base, err.Error())
		}
		s.target = target
		if target.Program == nil {
			s.closeTarget()
			return false, s.sendError(base, "launcher returned a nil program")
		}
		s.noDebug, s.entry = config.NoDebug, config.StopOnEntry && !config.NoDebug
		s.rules = map[sourceLine][]breakpointRule{}
		if s.noDebug {
			s.breakOnPanic = false
		}
		s.target.Options.Debugger = minigoruntime.NewDebugger()
		instance, err := target.Program.Instantiate(ctx, s.target.Options)
		if err != nil {
			s.closeTarget()
			return false, s.sendError(base, err.Error())
		}
		s.instance, s.launched, s.launcher = instance, true, nil
		if err := s.send(&protocol.LaunchResponse{Response: s.response(base)}); err != nil {
			return false, err
		}
		return false, s.send(&protocol.InitializedEvent{Event: s.event("initialized")})
	case *protocol.SetExceptionBreakpointsRequest:
		s.breakOnPanic = !s.noDebug && slices.Contains(value.Arguments.Filters, "uncaught")
		return false, s.send(&protocol.SetExceptionBreakpointsResponse{Response: s.response(base)})
	case *protocol.ExceptionInfoRequest:
		if s.exception == nil || int(s.fatalSnapshot.Threads[0].ID) != value.Arguments.ThreadId {
			return false, s.sendError(base, "no uncaught panic on this thread")
		}
		return false, s.send(&protocol.ExceptionInfoResponse{Response: s.response(base), Body: protocol.ExceptionInfoResponseBody{ExceptionId: "panic", Description: s.exception.Error(), BreakMode: "unhandled"}})
	case *protocol.EvaluateRequest:
		v, err := s.evaluate(value.Arguments.FrameId, value.Arguments.Expression)
		if err != nil {
			return false, s.sendError(base, err.Error())
		}
		return false, s.send(&protocol.EvaluateResponse{Response: s.response(base), Body: protocol.EvaluateResponseBody{Result: v.Value, Type: v.Type, VariablesReference: v.VariablesReference, IndexedVariables: v.IndexedVariables, NamedVariables: v.NamedVariables}})
	case *protocol.SetBreakpointsRequest:
		return false, s.setBreakpoints(ctx, base, value.Arguments)
	case *protocol.ConfigurationDoneRequest:
		if !s.launched {
			return false, s.sendError(base, "debug target is not launched")
		}
		if s.configured {
			return false, s.sendError(base, "configuration is already complete")
		}
		execution, err := s.instance.StartMain()
		if err != nil {
			return false, s.failRequest(base, err)
		}
		s.execution, s.configured = execution, true
		if s.entry {
			if err := execution.RequestPause(); err != nil {
				return false, s.failRequest(base, err)
			}
		}
		if err := s.send(&protocol.ConfigurationDoneResponse{Response: s.response(base)}); err != nil {
			return false, err
		}
		return false, s.publishState()
	case *protocol.ThreadsRequest:
		threads := []protocol.Thread{{Id: 1, Name: "Mini-Go"}}
		if snapshot, err := s.debugSnapshot(); err == nil {
			threads = make([]protocol.Thread, len(snapshot.Threads))
			for index, thread := range snapshot.Threads {
				threads[index] = protocol.Thread{Id: int(thread.ID), Name: thread.Name}
			}
		}
		return false, s.send(&protocol.ThreadsResponse{Response: s.response(base), Body: protocol.ThreadsResponseBody{Threads: threads}})
	case *protocol.StackTraceRequest:
		snapshot, err := s.debugSnapshot()
		if err != nil {
			return false, s.sendError(base, err.Error())
		}
		thread := slices.DeleteFunc(snapshot.Frames, func(f minigoruntime.DebugFrame) bool { return int(f.ThreadID) != value.Arguments.ThreadId })
		start := min(max(value.Arguments.StartFrame, 0), len(thread))
		end := len(thread)
		if levels := value.Arguments.Levels; levels > 0 && levels < end-start {
			end = start + levels
		}
		frames := make([]protocol.StackFrame, 0, end-start)
		for _, frame := range thread[start:end] {
			item := protocol.StackFrame{Id: frame.ID, Name: frame.FunctionID, ModuleId: frame.ModulePath}
			if frame.HasSymbols && frame.File != "" {
				identity := SourceIdentity{
					Generation: frame.Generation, ProgramHash: frame.ProgramHash, SymbolsHash: frame.SymbolsHash,
					Module: frame.ModulePath, File: frame.File, SourceHash: frame.SourceHash,
				}
				item.Source = s.frameSource(identity, snapshot.Epoch)
				item.Line = s.clientLine(frame.Line)
				item.Column = s.clientColumn(ctx, identity, frame.Line, frame.Column)
			}
			frames = append(frames, item)
		}
		return false, s.send(&protocol.StackTraceResponse{Response: s.response(base), Body: protocol.StackTraceResponseBody{StackFrames: frames, TotalFrames: len(thread)}})
	case *protocol.ScopesRequest:
		if err := s.requirePaused(); err != nil {
			return false, s.sendError(base, err.Error())
		}
		scopes, err := s.execution.DebugScopes(value.Arguments.FrameId)
		if err != nil {
			return false, s.sendError(base, err.Error())
		}
		result := make([]protocol.Scope, len(scopes))
		for index, scope := range scopes {
			result[index] = protocol.Scope{Name: scope.Name, PresentationHint: strings.ToLower(scope.Name), VariablesReference: scope.VariablesReference, NamedVariables: scope.NamedVariables}
		}
		return false, s.send(&protocol.ScopesResponse{Response: s.response(base), Body: protocol.ScopesResponseBody{Scopes: result}})
	case *protocol.VariablesRequest:
		if err := s.requirePaused(); err != nil {
			return false, s.sendError(base, err.Error())
		}
		variables, err := s.execution.DebugVariables(value.Arguments.VariablesReference, value.Arguments.Start, value.Arguments.Count)
		if err != nil {
			return false, s.sendError(base, err.Error())
		}
		result := make([]protocol.Variable, len(variables))
		for index, variable := range variables {
			result[index] = protocol.Variable{Name: variable.Name, Value: variable.Value, Type: variable.Type, VariablesReference: variable.VariablesReference, IndexedVariables: variable.IndexedVariables, NamedVariables: variable.NamedVariables}
		}
		return false, s.send(&protocol.VariablesResponse{Response: s.response(base), Body: protocol.VariablesResponseBody{Variables: result}})
	case *protocol.ContinueRequest:
		if s.exception == nil {
			if err := s.requirePaused(); err != nil {
				return false, s.sendError(base, err.Error())
			}
		}
		if err := s.send(&protocol.ContinueResponse{Response: s.response(base), Body: protocol.ContinueResponseBody{AllThreadsContinued: true}}); err != nil {
			return false, err
		}
		if s.exception != nil {
			return false, s.finish(1)
		}
		if err := s.send(&protocol.ContinuedEvent{Event: s.event("continued"), Body: protocol.ContinuedEventBody{ThreadId: value.Arguments.ThreadId, AllThreadsContinued: true}}); err != nil {
			return false, err
		}
		s.resumePending = true
		return false, nil
	case *protocol.NextRequest:
		return false, s.step(base, value.Arguments.ThreadId, s.execution.StepOver)
	case *protocol.StepInRequest:
		return false, s.step(base, value.Arguments.ThreadId, s.execution.StepInto)
	case *protocol.StepOutRequest:
		return false, s.step(base, value.Arguments.ThreadId, s.execution.StepOut)
	case *protocol.PauseRequest:
		if s.execution == nil || s.noDebug {
			return false, s.sendError(base, "execution is not running")
		}
		if err := s.execution.RequestPause(); err != nil {
			return false, s.sendError(base, err.Error())
		}
		return false, s.send(&protocol.PauseResponse{Response: s.response(base)})
	case *protocol.TerminateRequest:
		if err := s.send(&protocol.TerminateResponse{Response: s.response(base)}); err != nil {
			return false, err
		}
		return false, s.finish(1)
	case *protocol.DisconnectRequest:
		if err := s.send(&protocol.DisconnectResponse{Response: s.response(base)}); err != nil {
			return false, err
		}
		if err := s.finish(1); err != nil {
			return false, err
		}
		return true, nil
	default:
		return false, s.sendError(base, "unsupported request "+base.Command)
	}
}

func (s *Session) step(request *protocol.Request, threadID int, resume func() (minigoruntime.RunResult, error)) error {
	if err := s.requirePaused(); err != nil {
		return s.sendError(request, err.Error())
	}
	snapshot, err := s.debugSnapshot()
	if err != nil || len(snapshot.Threads) == 0 || int(snapshot.Threads[0].ID) != threadID {
		return s.sendError(request, "thread is not the paused task")
	}
	_, resumeErr := resume()
	if resumeErr != nil && s.execution.State() == minigoruntime.ExecutionPaused {
		return s.sendError(request, resumeErr.Error())
	}
	response := s.response(request)
	if err := s.send(&response); err != nil {
		return err
	}
	if err := s.send(&protocol.ContinuedEvent{Event: s.event("continued"), Body: protocol.ContinuedEventBody{ThreadId: threadID, AllThreadsContinued: true}}); err != nil {
		return err
	}
	if resumeErr != nil {
		return s.failExecution(resumeErr)
	}
	return s.publishState()
}

func (s *Session) failRequest(request *protocol.Request, err error) error {
	if sendErr := s.sendError(request, err.Error()); sendErr != nil {
		return sendErr
	}
	if s.execution != nil && s.execution.State() == minigoruntime.ExecutionPaused {
		return nil
	}
	return s.failExecution(err)
}
