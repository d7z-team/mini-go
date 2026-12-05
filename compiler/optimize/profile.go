package optimize

import (
	"cmp"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/d7z-team/mini-go/compiler/hir"
	"github.com/d7z-team/mini-go/compiler/identity"
)

// Profile accepts a runtime GuestProfileSnapshot as explicit offline feedback.
// PC, generation and opcode are intentionally not used as source identities.
type Profile struct {
	SampleEvery uint64
	Dropped     uint64
	Samples     []ProfileSample
	hotSites    map[inlineTarget]map[hir.Location]bool
}

type ProfileSample struct {
	Generation uint64
	Module     string
	FunctionID string
	PC         int
	Opcode     string
	Location   hir.Location
	Count      uint64
}

// Normalize owns the feedback and combines samples by stable source location.
// Its digest isolates compilation caches from both sample order and VM PCs.
func (p *Profile) Normalize() (*Profile, string, error) {
	if p == nil {
		return nil, "", nil
	}
	if len(p.Samples) > 65536 {
		return nil, "", errors.New("PGO profile exceeds 65536 samples")
	}
	type key struct {
		module, function string
		location         hir.Location
	}
	counts := make(map[key]uint64, len(p.Samples))
	for _, s := range p.Samples {
		if s.Module == "" || s.FunctionID == "" || s.Count == 0 || s.Location.Line < 0 || s.Location.Column < 0 {
			return nil, "", fmt.Errorf("invalid PGO sample for %q.%s", s.Module, s.FunctionID)
		}
		k := key{s.Module, s.FunctionID, s.Location}
		if ^uint64(0)-counts[k] < s.Count {
			return nil, "", errors.New("PGO sample count overflow")
		}
		counts[k] += s.Count
	}
	out := &Profile{Samples: make([]ProfileSample, 0, len(counts))}
	for k, n := range counts {
		out.Samples = append(out.Samples, ProfileSample{Module: k.module, FunctionID: k.function, Location: k.location, Count: n})
	}
	slices.SortFunc(out.Samples, func(a, b ProfileSample) int {
		if c := cmp.Compare(a.Module, b.Module); c != 0 {
			return c
		}
		if c := cmp.Compare(a.FunctionID, b.FunctionID); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Location.File, b.Location.File); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Location.Line, b.Location.Line); c != 0 {
			return c
		}
		return cmp.Compare(a.Location.Column, b.Location.Column)
	})
	peaks := make(map[inlineTarget]uint64)
	for _, s := range out.Samples {
		k := inlineTarget{s.Module, s.FunctionID}
		peaks[k] = max(peaks[k], s.Count)
	}
	out.hotSites = make(map[inlineTarget]map[hir.Location]bool, len(peaks))
	for _, s := range out.Samples {
		k := inlineTarget{s.Module, s.FunctionID}
		if s.Count < max(1, peaks[k]/4) {
			continue
		}
		if out.hotSites[k] == nil {
			out.hotSites[k] = make(map[hir.Location]bool)
		}
		out.hotSites[k][s.Location] = true
	}
	w := identity.New("minigo.pgo.source.v1")
	for _, s := range out.Samples {
		w.String(s.Module)
		w.String(s.FunctionID)
		w.String(s.Location.File)
		w.Uint(uint64(s.Location.Line))
		w.Uint(uint64(s.Location.Column))
		w.Uint(s.Count)
	}
	digest, err := w.Sum()
	return out, hex.EncodeToString(digest[:]), err
}
