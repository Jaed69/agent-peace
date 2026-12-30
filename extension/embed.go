// Package extension holds the extension that `install` writes for pi and Gentle Shell.
package extension

import _ "embed"

//go:embed agent-peace.ts
var Source []byte
