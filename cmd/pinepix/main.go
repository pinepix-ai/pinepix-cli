package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/pinepix-ai/pinepix-cli/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app, err := cli.NewDefaultApp()
	if err != nil {
		os.Exit(1)
	}
	os.Exit(app.Execute(ctx, os.Args[1:]))
}
