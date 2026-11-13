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
		slog.Error("mapmygo failed", "err", err)
		os.Exit(1)
	}
}
