package cli

import (
	"errors"
	"flag"
	"os"

	"mapmygo/internal/info"
)

func runInfo(args []string) error {
	fs := flag.NewFlagSet("info", flag.ContinueOnError)
	all := fs.Bool("all", false, "read the whole file for full details (element counts, layers, features); slow on large files")
	fs.BoolVar(all, "a", false, "read the whole file for full details (element counts, layers, features); slow on large files")
	setUsage(fs, "Usage: mapmygo info [flags] file", "Info flags:", "all")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: mapmygo info [flags] file")
	}
	return info.Run(os.Stdout, positional[0], *all)
}
