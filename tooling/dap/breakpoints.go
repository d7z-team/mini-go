package dap

import (
	"context"
	"errors"
	"strings"

	protocol "github.com/google/go-dap"

	minigoruntime "github.com/d7z-team/mini-go/runtime"
)

type sourceLine struct {
	module, file string
	line         int
}
type breakpointRule struct {
	id             int
	condition, log string
}

func (s *Session) setBreakpoints(ctx context.Context, req *protocol.Request, args protocol.SetBreakpointsArguments) error {
	if !s.launched {
		return s.sendError(req, "debug target is not launched")
	}
	if s.noDebug {
		return s.send(&protocol.SetBreakpointsResponse{Response: s.response(req), Body: protocol.SetBreakpointsResponseBody{Breakpoints: make([]protocol.Breakpoint, max(len(args.Breakpoints), len(args.Lines)))}})
	}
	modulePath, file, err := s.sourceIdentity(args.Source)
	if err != nil {
		return s.sendError(req, err.Error())
	}
	lines := make([]int, 0, len(args.Breakpoints))
	for _, breakpoint := range args.Breakpoints {
		lines = append(lines, s.runtimeLine(breakpoint.Line))
	}
	if len(args.Breakpoints) == 0 {
		for _, line := range args.Lines {
			lines = append(lines, s.runtimeLine(line))
		}
	}
	resolved, err := s.instance.SetBreakpoints(modulePath, file, lines)
	if err != nil {
		return s.sendError(req, err.Error())
	}
	for key := range s.rules {
		if key.module == modulePath && key.file == file {
			delete(s.rules, key)
		}
	}
	breakpoints := make([]protocol.Breakpoint, len(resolved))
	for index, breakpoint := range resolved {
		s.breakpointID++
		breakpoints[index] = protocol.Breakpoint{
			Id: s.breakpointID, Verified: breakpoint.Verified, Source: &args.Source,
			Line:   s.clientLine(breakpoint.Line),
			Column: s.clientColumn(ctx, SourceIdentity{Module: modulePath, File: file}, breakpoint.Line, breakpoint.Column),
		}
		if breakpoint.Verified {
			rule := breakpointRule{id: s.breakpointID}
			if index < len(args.Breakpoints) {
				bp := args.Breakpoints[index]
				rule.condition, rule.log = bp.Condition, bp.LogMessage
			}
			key := sourceLine{modulePath, file, breakpoint.Line}
			s.rules[key] = append(s.rules[key], rule)
		} else {
			breakpoints[index].Message = "breakpoint is not currently resolvable"
		}
	}
	return s.send(&protocol.SetBreakpointsResponse{Response: s.response(req), Body: protocol.SetBreakpointsResponseBody{Breakpoints: breakpoints}})
}

func (s *Session) checkBreakpoint(frame minigoruntime.DebugFrame) ([]int, error) {
	rules := s.rules[sourceLine{frame.ModulePath, frame.File, frame.Line}]
	var hits []int
	for _, rule := range rules {
		if rule.condition != "" {
			v, err := s.evaluate(frame.ID, rule.condition)
			if err != nil {
				return nil, err
			}
			if v.Value == "false" {
				continue
			}
			if v.Value != "true" {
				return nil, errors.New("breakpoint condition must be boolean")
			}
		}
		if rule.log == "" {
			hits = append(hits, rule.id)
			continue
		}
		var text strings.Builder
		rest := rule.log
		for {
			prefix, expr, found := strings.Cut(rest, "{")
			text.WriteString(prefix)
			if !found {
				break
			}
			expr, rest, found = strings.Cut(expr, "}")
			if !found {
				return nil, errors.New("missing } in logpoint")
			}
			v, err := s.evaluate(frame.ID, expr)
			if err != nil {
				return nil, err
			}
			text.WriteString(v.Value)
		}
		if err := s.outputEvent("console", text.String()+"\n"); err != nil {
			return nil, err
		}
	}
	return hits, nil
}
