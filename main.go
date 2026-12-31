package main

import (
	// The timezone of a digest must be known even where the system has no database of them,
	// such as on Windows.
	_ "time/tzdata"

	"github.com/updatecli/udash/cmd"
)

func main() {
	cmd.Execute()
}
