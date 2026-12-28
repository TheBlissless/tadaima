// Package assets embeds the tray icons so tadaima.exe is a single self-contained
// binary with no external asset files required at runtime.
package assets

import _ "embed"

//go:embed icon.ico
var IconEnabled []byte

//go:embed icon-disabled.ico
var IconDisabled []byte
