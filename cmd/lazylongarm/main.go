package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/daviddwlee84/lazylongarm/internal/cli"
	"github.com/daviddwlee84/lazylongarm/internal/mount"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var code int
	if len(os.Args) == 2 && os.Args[1] == "_finder-session" {
		code = mount.Supervise(ctx)
	} else {
		code = cli.Execute(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	}
	stop()
	os.Exit(code)
}
