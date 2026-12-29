// Package nasos only carries CHANGELOG.md, which every program can show.
package nasos

import _ "embed"

//go:embed CHANGELOG.md
var Changelog string
