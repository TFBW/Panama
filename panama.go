// Package panama holds the files that are for reading in the repository, and part
// of the program as well. The program shows the guide, and hands out the rest.
package panama

import "embed"

//go:embed docs/guide/*.md api/openapi.yaml client/panama.sh examples/*.yaml examples/private-ca.sh
var Files embed.FS
