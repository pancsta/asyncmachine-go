// Package am embeds docs used by `am-gen skills`.
package am

import "embed"

// Docs holds the embedded documentation, examples, and package READMEs.
//
//go:embed docs/editors/SKILL.md docs/editors/schema.go docs/editors/states.md
//go:embed docs/editors/mini.md docs/editors/README.md
//go:embed docs/cookbook.md docs/manual.md docs/wasm.md docs/ai.md
//go:embed docs/getting-started.md
//go:embed examples/basic/basic.go examples/mach_template/mach_template.go
//go:embed pkg/graph/README.md pkg/helpers/README.md pkg/history/README.md
//go:embed pkg/integrations/README.md pkg/machine/README.md pkg/x/workerpool/README.md
//go:embed pkg/rpc/README.md pkg/states/README.md pkg/telemetry/README.md
//go:embed tools/cmd/*/README.md
var Docs embed.FS
