// Command groundstate exits HCP Terraform onto plain Azure primitives.
package main

import (
	"os"

	"github.com/mbeacom/groundstate/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:], os.Stdout, os.Stderr))
}
