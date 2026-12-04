package runtime

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/d7z-team/mini-go/compiler/types"
	ir "github.com/d7z-team/mini-go/runtime/bytecode"
)

type preparedValueCase struct {
	key    uint64
	text   string
	target int
}

type preparedValueSwitch struct {
	fallback     int
	signMask     uint64
	stringValues bool
	cases        []preparedValueCase
	strings      map[string]int
	dense        []int
	base         uint64
}

func prepareValueSwitch(payload ir.SwitchValuePayload, artifact *ir.Artifact, constantIndexes map[string]int) (*preparedValueSwitch, error) {
	p := &preparedValueSwitch{fallback: int(payload.Default), cases: make([]preparedValueCase, 0, len(payload.Cases))}
	kind, _ := types.View(&artifact.TypeTable, payload.Type).Primitive()
	p.stringValues = kind == types.PrimitiveString
	if kind >= types.PrimitiveInt && kind <= types.PrimitiveInt64 {
		p.signMask = 1 << 63
	}
	for _, c := range payload.Cases {
		constant := artifact.Constants[constantIndexes[c.Constant]]
		v := preparedValueCase{target: int(c.Target)}
		var err error
		text := string(constant.Value)
		if !p.stringValues && len(text) > 0 && text[0] == '"' {
			err = json.Unmarshal(constant.Value, &text)
			if err != nil {
				return nil, err
			}
		}
		if p.stringValues {
			v.text, err = ir.DecodeStringConstant(constant.Value)
		} else if p.signMask != 0 {
			var signed int64
			signed, err = strconv.ParseInt(text, 10, 64)
			v.key = uint64(signed) ^ p.signMask
		} else {
			v.key, err = strconv.ParseUint(text, 10, 64)
		}
		if err != nil {
			return nil, fmt.Errorf("switch case %s: %w", c.Constant, err)
		}
		p.cases = append(p.cases, v)
	}
	if len(p.cases) <= 4 {
		return p, nil
	}
	if p.stringValues {
		p.strings = make(map[string]int, len(p.cases))
		for _, c := range p.cases {
			p.strings[c.text] = c.target
		}
		p.cases = nil
		return p, nil
	}
	slices.SortFunc(p.cases, func(a, b preparedValueCase) int {
		return cmp.Compare(a.key, b.key)
	})
	p.base = p.cases[0].key
	width := p.cases[len(p.cases)-1].key - p.base
	if width < 4096 && width < uint64(len(p.cases))*2 {
		p.dense = make([]int, int(width)+1)
		for i := range p.dense {
			p.dense[i] = p.fallback
		}
		for _, c := range p.cases {
			p.dense[c.key-p.base] = c.target
		}
		p.cases = nil
	}
	return p, nil
}

func (p *preparedValueSwitch) target(value vmValue) int {
	if p.stringValues {
		text, _ := value.payload().(string)
		if p.strings != nil {
			if target, ok := p.strings[text]; ok {
				return target
			}
			return p.fallback
		}
		for _, c := range p.cases {
			if c.text == text {
				return c.target
			}
		}
		return p.fallback
	}
	return p.numericTarget(value.scalar)
}

func (p *preparedValueSwitch) numericTarget(value uint64) int {
	key := value ^ p.signMask
	if p.dense != nil {
		if offset := key - p.base; key >= p.base && offset < uint64(len(p.dense)) {
			return p.dense[offset]
		}
		return p.fallback
	}
	if len(p.cases) <= 4 {
		for _, c := range p.cases {
			if c.key == key {
				return c.target
			}
		}
		return p.fallback
	}
	index, found := slices.BinarySearchFunc(p.cases, key, func(c preparedValueCase, key uint64) int {
		return cmp.Compare(c.key, key)
	})
	if found {
		return p.cases[index].target
	}
	return p.fallback
}
