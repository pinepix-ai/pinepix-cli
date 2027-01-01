package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/pinepix-ai/pinepix-cli/internal/cli"
	"github.com/pinepix-ai/pinepix-cli/internal/exitcode"
	"github.com/pinepix-ai/pinepix-cli/internal/output"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	app, err := cli.NewDefaultApp()
	if err != nil {
		initErr := exitcode.Wrap(exitcode.GeneralError, "INIT_ERROR", "failed initializing CLI", err)
		w := &output.Writer{
			Out:    os.Stdout,
			ErrOut: os.Stderr,
			Format: output.FormatJSON,
		}
		_ = w.WriteError(initErr, &output.Meta{Command: "pinepix"})
		return exitcode.CodeOf(initErr)
	}
	return app.Execute(ctx, os.Args[1:])
}
