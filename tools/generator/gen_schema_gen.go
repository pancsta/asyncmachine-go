package generator

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/dave/jennifer/jen"
)

const pkgGenerator = "github.com/pancsta/asyncmachine-go/tools/generator"

// GenSchemaGenFile generates a gen/gen.go file which renders the static
// (noreflect) schema for name from the states package at importPath.
func GenSchemaGenFile(importPath, name string) string {
	f := jen.NewFile("main")
	f.ImportAlias(importPath, "ss")
	f.ImportName(pkgGenerator, "generator")

	schema := jen.Values(jen.Dict{
		jen.Id("ExportName"): jen.Lit(name),
		jen.Id("States"):     jen.Qual(importPath, name+"States"),
		jen.Id("Schema"):     jen.Qual(importPath, name+"Schema"),
		jen.Id("Groups"):     jen.Qual(importPath, name+"Groups"),
	})

	f.Func().Id("main").Params().Block(
		jen.Err().Op(":=").Qual(pkgGenerator, "WriteSchemaV3").Call(
			jen.Lit(""),
			jen.Qual(pkgGenerator, "GenSchemaV3").Call(
				jen.Index().Qual(pkgGenerator, "SchemaV3").Values(schema),
			),
		),
		jen.If(jen.Err().Op("!=").Nil()).Block(
			jen.Panic(jen.Err()),
		),
	)

	return f.GoString()
}

// PackageImportPath returns the Go import path of dir, based on the nearest
// go.mod file.
func PackageImportPath(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}

	modDir := abs
	var modPath string
	for {
		data, err := os.ReadFile(filepath.Join(modDir, "go.mod"))
		if err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "module ") {
					modPath = strings.TrimSpace(strings.TrimPrefix(line, "module "))
					modPath = strings.Trim(modPath, `"`)
					break
				}
			}
			if modPath == "" {
				return "", fmt.Errorf("%s: no module path in go.mod", modDir)
			}
			break
		}
		parent := filepath.Dir(modDir)
		if parent == modDir {
			return "", fmt.Errorf("%s: go.mod not found", abs)
		}
		modDir = parent
	}

	rel, err := filepath.Rel(modDir, abs)
	if err != nil {
		return "", err
	}
	if rel == "." {
		return modPath, nil
	}

	return path.Join(modPath, filepath.ToSlash(rel)), nil
}
