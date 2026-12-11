package states

import _ "embed"

var (
	// TagRepl tags states which are safe to invoke via REPL.
	TagRepl = "repl"
	// TagArgs tags states which aceepts arguments.
	TagArgs = "args"
)

//go:embed global/states_utils.go
var UtilsFile string
