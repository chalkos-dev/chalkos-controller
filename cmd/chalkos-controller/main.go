// Command chalkos-controller will run the controller that manages chalkos fleets. Its design is
// not decided yet, so for now it prints its version.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is the release, which the Nix build sets with -X main.version.
var version = "dev"

func main() {
	run(os.Stdout)
}

func run(w io.Writer) {
	fmt.Fprintf(w, "chalkos-controller %s\n", version)
}
