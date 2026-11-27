// Command chainctl: see package glassbox/lib/chain/chainctl.
package main

import (
	"os"

	"glassbox/lib/chain/chainctl"
)

func main() { os.Exit(chainctl.Main()) }
