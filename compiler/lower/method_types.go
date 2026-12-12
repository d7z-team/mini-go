package lower

import (
	"strings"

	"github.com/d7z-team/mini-go/compiler/ast"
	"github.com/d7z-team/mini-go/compiler/types"
)

func (l *lowerer) methodReceiverType(typ ast.TypeExpr) string {
	if l.semantic != nil {
		if info, ok := l.semantic.Types[typ.NodeID]; ok && info.Type.Valid() {
			// Named aliases use the defining type's method symbols. Resolve
			// aliases below pointer receivers before formatting the key.
			if receiver := l.semantic.Relations.ResolveAlias(info.Type); receiver.Kind == types.Pointer {
				if element, ok := l.semantic.Relations.View(receiver).Elem(); ok {
					return "Ptr<" + l.localMethodReceiverType(l.formatSemanticType(element)) + ">"
				}
			}
			if formatted := l.formatSemanticType(info.Type); formatted != "" {
				return l.localMethodReceiverType(formatted)
			}
		}
	}
	return l.resolveSourceType(typ)
}

func (l *lowerer) localMethodReceiverType(receiver string) string {
	modulePrefix := strings.TrimSpace(l.modulePath) + "."
	localized, ok := types.RewriteCanonicalText(receiver, func(name string) (string, bool) {
		name = strings.TrimSpace(name)
		if modulePrefix != "." && strings.HasPrefix(name, modulePrefix) {
			localName := strings.TrimPrefix(name, modulePrefix)
			if _, declared := l.typeDecls[localName]; declared {
				return localName, true
			}
		}
		return name, true
	})
	if ok {
		return localized
	}
	return receiver
}
