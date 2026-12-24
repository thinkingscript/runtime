package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/spf13/cobra"
	"github.com/thinkingscript/cli/internal/config"
	"github.com/thinkingscript/cli/internal/trace"
)

var logList bool

var logCmd = &cobra.Command{
	Use:   "log <thought> [n]",
	Short: "Print the transcript of a thought's run",
	Long: `Print what a run of a thought did, as JSON lines: its input, each step
memory.js and the agent took, and its output. With no number it prints the
latest run; 2 is the run before that, and so on.

The output is meant for other programs:

  thought log weather | jq -r 'select(.event=="stdout").text'
  think --resume "$(thought log weather | think critique.md)" weather.md NYC`,
	Args:         cobra.RangeArgs(1, 2),
	RunE:         runLog,
	SilenceUsage: true,
}

func init() {
	logCmd.Flags().BoolVarP(&logList, "list", "l", false, "List the recorded runs instead of printing one")
}

func runLog(cmd *cobra.Command, args []string) error {
	// A bare name is a thought that has run here, installed or not.
	dir := filepath.Join(config.HomeDir(), "thoughts", args[0], "runs")
	if _, err := os.Stat(dir); err != nil {
		resolved, err := ResolveThought(args[0], "log")
		if err != nil {
			return err
		}
		dir = filepath.Join(config.ThoughtDir(resolved.Path), "runs")
	}
	runs := trace.List(dir)
	if len(runs) == 0 {
		return errors.New("no runs recorded for " + args[0])
	}

	if logList {
		for i := len(runs) - 1; i >= 0; i-- {
			fmt.Println(runs[i])
		}
		return nil
	}

	n := 1
	if len(args) == 2 {
		var err error
		n, err = strconv.Atoi(args[1])
		if err != nil || n < 1 {
			return fmt.Errorf("%q is not a run number: 1 is the latest run, 2 the one before", args[1])
		}
	}
	if n > len(runs) {
		return fmt.Errorf("only %d runs are recorded for %s", len(runs), args[0])
	}
	f, err := os.Open(runs[len(runs)-n])
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(os.Stdout, f)
	return err
}
