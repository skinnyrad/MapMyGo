package cli

import (
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/huh"
)

// runCapture runs the CLI and returns what it printed to stdout and its error.
func runCapture(t *testing.T, args ...string) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := Run(args)
	w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	return string(out), runErr
}

// Incorrect use prints the help of the command that was used, and the error
// returned is one main exits on quietly: it never reaches the error log.
func TestIncorrectUseShowsCommandHelp(t *testing.T) {
	cases := []struct {
		args []string
		want string // a line of the help that must appear
	}{
		{[]string{"serve"}, "Usage: mapmygo serve"},
		{[]string{"serve", "a.mbtiles", "b.mbtiles"}, "Usage: mapmygo serve"},
		{[]string{"serve", "--no-such-flag"}, "Usage: mapmygo serve"},
		{[]string{"serve", "--port"}, "Usage: mapmygo serve"},
		{[]string{"create"}, "Usage: mapmygo create"},
		{[]string{"create", "--no-such-flag"}, "Usage: mapmygo create"},
		{[]string{"add"}, "Usage: mapmygo add"},
		{[]string{"add", "only-one-file"}, "Usage: mapmygo add"},
		{[]string{"modify"}, "Usage: mapmygo modify"},
		{[]string{"info"}, "Usage: mapmygo info"},
		{[]string{"info", "a", "b"}, "Usage: mapmygo info"},
		{[]string{"serve", "missing.mbtiles"}, "Usage: mapmygo serve"},
		{[]string{"missing.mbtiles"}, "Usage: mapmygo serve"},
		{[]string{"create", "-c", "a.yaml", "-l", "b.yaml", "x.pbf"}, "Usage: mapmygo create"},
		{[]string{"no-such-command"}, "Usage: mapmygo <command>"},
	}
	for _, c := range cases {
		out, err := runCapture(t, c.args...)
		var exit *ExitError
		if !errors.As(err, &exit) || exit.Code != exitUsage {
			t.Errorf("%v: err = %v, want exit code %d", c.args, err, exitUsage)
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%v: help not shown; got %q", c.args, out)
		}
		if strings.Contains(out, "ERROR") {
			t.Errorf("%v: printed an error line: %q", c.args, out)
		}
	}
}

func TestHelpAndVersionAreNotErrors(t *testing.T) {
	for _, args := range [][]string{{}, {"help"}, {"-h"}, {"serve", "-h"}, {"create", "--help"}, {"-v"}, {"serve", "--version"}} {
		out, err := runCapture(t, args...)
		if err != nil && !errors.Is(err, flag.ErrHelp) {
			t.Errorf("%v: err = %v, want none", args, err)
		}
		if out == "" {
			t.Errorf("%v: printed nothing", args)
		}
	}
}

// Ctrl-C in the interactive menu stops quietly with the conventional code.
func TestMenuInterruptIsQuiet(t *testing.T) {
	err := finish(huh.ErrUserAborted)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != exitInterrupted {
		t.Errorf("err = %v, want exit code %d", err, exitInterrupted)
	}
	// The same when it comes wrapped by a caller.
	err = finish(errors.Join(errors.New("menu"), huh.ErrUserAborted))
	if !errors.As(err, &exit) {
		t.Errorf("wrapped abort was not handled: %v", err)
	}
}

func TestOtherErrorsStillReachMain(t *testing.T) {
	boom := errors.New("disk full")
	if got := finish(boom); got != boom {
		t.Errorf("finish changed a real failure: %v", got)
	}
	if finish(nil) != nil {
		t.Error("finish(nil) is not nil")
	}
}
