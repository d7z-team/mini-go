package semantic

import "github.com/d7z-team/mini-go/compiler/types"

var predeclaredTypes = []struct {
	name string
	typ  types.TypeRef
}{
	{"any", types.AnyType()},
	{"bool", types.Builtin(types.PrimitiveBool)},
	{"string", types.Builtin(types.PrimitiveString)},
	{"int", types.Builtin(types.PrimitiveInt)},
	{"int8", types.Builtin(types.PrimitiveInt8)},
	{"int16", types.Builtin(types.PrimitiveInt16)},
	{"int32", types.Builtin(types.PrimitiveInt32)},
	{"int64", types.Builtin(types.PrimitiveInt64)},
	{"uint", types.Builtin(types.PrimitiveUint)},
	{"uint8", types.Builtin(types.PrimitiveUint8)},
	{"uint16", types.Builtin(types.PrimitiveUint16)},
	{"uint32", types.Builtin(types.PrimitiveUint32)},
	{"uint64", types.Builtin(types.PrimitiveUint64)},
	{"uintptr", types.Builtin(types.PrimitiveUintptr)},
	{"float32", types.Builtin(types.PrimitiveFloat32)},
	{"float64", types.Builtin(types.PrimitiveFloat64)},
	{"complex64", types.Builtin(types.PrimitiveComplex64)},
	{"complex128", types.Builtin(types.PrimitiveComplex128)},
	{"byte", types.Builtin(types.PrimitiveUint8)},
	{"rune", types.Builtin(types.PrimitiveInt32)},
	{"error", types.Builtin(types.PrimitiveError)},
}

var predeclaredTypeNames = func() map[string]string {
	names := make(map[string]string, len(predeclaredTypes))
	for _, entry := range predeclaredTypes {
		names[entry.name] = types.Format(entry.typ)
	}
	return names
}()

// PredeclaredTypeName returns the canonical spelling of a predeclared value type.
// Callers resolve shadowing before falling back to the universe.
func PredeclaredTypeName(name string) (string, bool) {
	canonical, ok := predeclaredTypeNames[name]
	return canonical, ok
}

var predeclaredBuiltinNames = []string{
	"append", "cap", "clear", "close", "complex", "copy", "delete", "imag",
	"len", "make", "max", "min", "new", "panic", "print", "println", "real", "recover",
}

var predeclaredBuiltins = func() map[string]struct{} {
	result := make(map[string]struct{}, len(predeclaredBuiltinNames))
	for _, name := range predeclaredBuiltinNames {
		result[name] = struct{}{}
	}
	return result
}()

// IsPredeclaredBuiltin reports whether name denotes a predeclared Go builtin.
func IsPredeclaredBuiltin(name string) bool {
	_, ok := predeclaredBuiltins[name]
	return ok
}
