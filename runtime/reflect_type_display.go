package runtime

import (
	"path"

	"github.com/d7z-team/mini-go/compiler/types"
)

func reflectSourceType(module *moduleInstance, typ vmType) string {
	return types.GoTypeString(typ.table(), typ.ref(), func(modulePath string) string {
		if modulePath == "" {
			return ""
		}
		if module != nil {
			if module.modulePath() == modulePath && module.executable != nil {
				return module.executable.Artifact.Module.Package
			}
			if module.registry != nil {
				if owner, ok := module.registry.module(modulePath); ok && owner.executable != nil {
					return owner.executable.Artifact.Module.Package
				}
			}
		}
		return path.Base(modulePath)
	}, false)
}
