package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/charmbracelet/huh"
)

// ExitError asks main to exit with Code without printing anything more: what the
// user needed to see (the help text, say) has already been shown.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

const (
	exitUsage       = 2
	exitInterrupted = 130
)

// usageError is a mistake in how the program was used: a missing or surplus
// argument, a bad flag value, a file of the wrong kind. It is never logged as a
// failure. Run answers it by printing the help of the command that was used, with
// msg above it when there is something to say beyond "that is not how to use it".
type usageError struct {
	fs  *flag.FlagSet // the command's flags; nil for the top-level help
	msg string
}

func (e *usageError) Error() string { return e.msg }

// usageErr reports incorrect use of the command that owns fs. An empty message
// shows the help alone.
func usageErr(fs *flag.FlagSet, format string, args ...any) error {
	return &usageError{fs: fs, msg: fmt.Sprintf(format, args...)}
}

// errUsageShown means the flag package already printed what was wrong with the
// flags, and the command's help after it.
var errUsageShown = errors.New("usage shown")

// show prints the reason (if any) and the help.
func (e *usageError) show() {
	if e.msg != "" {
		fmt.Fprintln(os.Stdout, e.msg)
		fmt.Fprintln(os.Stdout)
	}
	if e.fs == nil {
		fmt.Fprintln(os.Stdout, usageText)
		return
	}
	e.fs.SetOutput(os.Stdout)
	e.fs.Usage()
}

// finish turns the errors that are not failures into a quiet exit: incorrect
// use shows help, and Ctrl-C in the interactive menu just stops. Anything else is
// returned for main to report.
func finish(err error) error {
	var ue *usageError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ue):
		ue.show()
		return &ExitError{Code: exitUsage}
	case errors.Is(err, errUsageShown):
		return &ExitError{Code: exitUsage}
	case errors.Is(err, huh.ErrUserAborted):
		return &ExitError{Code: exitInterrupted}
	}
	return err
}
