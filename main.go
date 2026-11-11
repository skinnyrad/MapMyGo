package main

import (
	"log/slog"
	"os"

	"mapmygo/internal/cli"
)

func main() {
	if err := cli.Run(os.Args[1:]); err != nil {
		slog.Error("mapmygo failed", "err", err)
		os.Exit(1)
	}
}
