package main

import (
	"errors"
	"flag"
	"log/slog"
	"os"

	"mapmygo/internal/cli"
)

func main() {
	if err := cli.Run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		// Incorrect use and Ctrl-C have been dealt with already: no error is logged.
		var exit *cli.ExitError
		if errors.As(err, &exit) {
			os.Exit(exit.Code)
		}
		slog.Error("mapmygo failed", "err", err)
		os.Exit(1)
	}
}
