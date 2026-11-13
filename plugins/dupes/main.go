// Command dupes is the duplicate-finder plugin. Build it with
// scripts/build.sh (go build -buildmode=plugin); main is never called.
package main

import (
	"memories/pkg/pluginapi"
	"memories/plugins/dupes/finder"
)

// Module is what the core looks up after plugin.Open.
var Module pluginapi.Module = finder.New()

func main() {}
