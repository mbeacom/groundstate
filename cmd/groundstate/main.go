// Command groundstate exits HCP Terraform onto plain Azure primitives.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/mbeacom/groundstate/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.ExecuteContext(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
