package runtime

import "strings"

func reflectValueLen(module *moduleInstance, value vmValue) int64 {
	switch data := value.payload().(type) {
	case string:
		return int64(len(data))
	case *vmSlice:
		if data == nil {
			return 0
		}
		return int64(data.Len)
	case *vmArray:
		return int64(data.Len)
	case *vmStruct:
		if module != nil {
			if strings.TrimSpace(reflectTypeInfoForValue(module, value).Kind) == "struct" {
				return int64(len(reflectValueStructFieldNames(module, value)))
			}
		}
	case *vmMap:
		if data == nil {
			return 0
		}
		return int64(data.length())
	case *waitableResource:
		if data != nil {
			return int64(data.bufferLen())
		}
	}
	return 0
}

func reflectValueCap(module *moduleInstance, value vmValue) int64 {
	switch data := value.payload().(type) {
	case *vmSlice:
		if data == nil {
			return 0
		}
		return int64(data.Cap)
	case *vmArray:
		if module != nil && module.isArrayType(value.Type) {
			return int64(data.Len)
		}
	case *waitableResource:
		if data != nil {
			return int64(data.Capacity)
		}
	}
	return 0
}

func reflectValueStructFieldNames(module *moduleInstance, value vmValue) []string {
	info := reflectTypeInfoForValue(module, value)
	if len(info.Fields) != 0 {
		out := make([]string, 0, len(info.Fields))
		for _, field := range info.Fields {
			out = append(out, strings.TrimSpace(field.Name))
		}
		return out
	}
	data, ok := value.payload().(*vmStruct)
	if !ok || data == nil || data.schema == nil {
		return nil
	}
	out := make([]string, 0, len(data.schema.fields))
	for _, field := range data.schema.fields {
		out = append(out, field.Name)
	}
	return out
}
