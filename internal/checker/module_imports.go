package checker

import (
	"strings"

	"github.com/lhaig/intent/internal/ast"
)

// ModuleImportPaths maps each source file's qualifiers to the module files
// that provide their exports. Package exports are listed in precedence order.
// Both compiler stages use this binding so they agree on package and file aliases.
func ModuleImportPaths(registry map[string]*ast.Program, sortedPaths []string, packageDirs map[string]string) map[string]map[string][]string {
	byName := make(map[string]string, len(sortedPaths))
	for _, path := range sortedPaths {
		if prog := registry[path]; prog != nil {
			byName[moduleNameFromPath(path)] = path
			if prog.Module != nil && prog.Module.Name != "" {
				byName[prog.Module.Name] = path
			}
		}
	}

	bindings := make(map[string]map[string][]string)
	for _, path := range sortedPaths {
		prog := registry[path]
		if prog == nil || len(prog.Imports) == 0 {
			continue
		}
		imports := make(map[string][]string)
		for _, imp := range prog.Imports {
			if imp.IsPackage {
				name, _, _ := strings.Cut(imp.PackageName, ".")
				targets := appendModulePath(nil, byName[name])
				for _, candidate := range sortedPaths {
					if isFileInPackage(candidate, name, packageDirs) {
						targets = appendModulePath(targets, byName[moduleNameFromPath(candidate)])
					}
				}
				imports[name] = targets
				continue
			}
			name := moduleNameFromPath(imp.Path)
			target := byName[name]
			if target == "" {
				continue
			}
			imports[name] = []string{target}
			if imported := registry[target]; imported.Module != nil && imported.Module.Name != "" {
				imports[imported.Module.Name] = []string{target}
			}
		}
		bindings[path] = imports
	}
	return bindings
}

func appendModulePath(paths []string, path string) []string {
	if path == "" {
		return paths
	}
	for _, existing := range paths {
		if existing == path {
			return paths
		}
	}
	return append(paths, path)
}
