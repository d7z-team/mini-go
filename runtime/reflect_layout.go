package runtime

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/types"
)

// reflectTypeLayout is the stable logical ABI used by reflect.Type. It is
// derived from canonical artifact types, never from the host Go ABI.
type reflectTypeLayout struct {
	align   int
	size    uint64
	bits    int
	chanDir int
}

const reflectWordSize = 8

func (m *moduleInstance) reflectTypeLayout(typ string) reflectTypeLayout {
	return m.reflectTypeLayoutSeen(strings.TrimSpace(typ), map[string]struct{}{})
}

func (m *moduleInstance) reflectTypeLayoutSeen(typ string, seen map[string]struct{}) reflectTypeLayout {
	typ = strings.TrimSpace(typ)
	if typ == "" || typ == "Void" {
		return reflectTypeLayout{align: 1}
	}
	if m != nil {
		if _, recursive := seen[typ]; !recursive {
			if underlying, ok := m.underlyingType(typ); ok {
				seen[typ] = struct{}{}
				layout := m.reflectTypeLayoutSeen(underlying, seen)
				delete(seen, typ)
				return layout
			}
		}
	}
	return m.reflectRuntimeTypeLayoutSeen(m.resolvedRuntimeType(typ), seen)
}

func (m *moduleInstance) reflectRuntimeTypeLayoutSeen(typ vmType, seen map[string]struct{}) reflectTypeLayout {
	table := typ.table()
	layouts := types.ReflectionLayouts{Table: table}
	if layout, ok := layouts.Layout(typ.ref()); ok {
		return reflectTypeLayout{align: layout.Align, size: layout.Size, bits: layout.Bits, chanDir: layout.ChanDir}
	}
	if typ.ref().Kind == types.Named && m != nil {
		if owner, name, ok := m.qualifiedTypeModule(typ.String()); ok && owner != m {
			return owner.reflectTypeLayoutSeen(name, seen)
		}
	}
	return reflectTypeLayout{align: reflectWordSize, size: reflectWordSize}
}

func reflectAlignUp(value, alignment uint64) uint64 {
	if alignment <= 1 {
		return value
	}
	rem := value % alignment
	if rem == 0 {
		return value
	}
	return value + alignment - rem
}

func reflectTypeLayoutValues(layout reflectTypeLayout) (int, int, uint64, int, int) {
	align := layout.align
	if align < 1 {
		align = 1
	}
	return align, align, layout.size, layout.bits, layout.chanDir
}
