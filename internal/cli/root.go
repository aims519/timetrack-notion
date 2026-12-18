package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/notion"
	"github.com/aims519/timetrack-notion/internal/output"
	"github.com/aims519/timetrack-notion/internal/store"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
)

// newRootCmd returns the root cobra command for the application
func newRootCmd(a *app) *cobra.Command {
	rootCmd := &cobra.Command{
		Use:           "tt",
		Short:         "Local-first time tracker that syncs time entries to Notion",
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			dbPath, err := dbFilePath()
			if err != nil {
				return err
			}

			db, err := store.Open(cmd.Context(), dbPath)
			if err != nil {
				return err
			}
			a.db = db
			a.dbFilePath = dbPath

			return nil
		},
	}

	rootCmd.PersistentFlags().Var(a.format, "output", "output format: table or json")
	rootCmd.PersistentFlags().BoolVar(&a.noInput, "no-input", false, "never prompt")

	rootCmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return &clierr.Error{Code: clierr.Usage, Message: err.Error(), Cause: err}
	})

	rootCmd.AddCommand(newStartCmd(a))
	rootCmd.AddCommand(newStopCmd(a))
	rootCmd.AddCommand(newStatusCmd(a))
	rootCmd.AddCommand(newTaskCmd(a))
	rootCmd.AddCommand(newInitCmd(a))
	rootCmd.AddCommand(newAttachCmd(a))
	rootCmd.AddCommand(newSyncCmd(a))
	rootCmd.AddCommand(newEntryListCmd(a))
	rootCmd.AddCommand(newEditCmd(a))

	return rootCmd
}

// canPrompt decides if commands should be allowed to prompt the user for input. This
// is true if stdIn, stdOut, stdErr are terminals and the --no-input flag has not
// been set
func (a *app) canPrompt(in io.Reader, out, err io.Writer) bool {
	type descriptor interface {
		Fd() uintptr
	}

	var inTerminal, outTerminal, errTerminal bool

	if outD, ok := out.(descriptor); ok {
		outTerminal = term.IsTerminal(outD.Fd())
	}

	if inD, ok := in.(descriptor); ok {
		inTerminal = term.IsTerminal(inD.Fd())
	}

	if errOut, ok := err.(descriptor); ok {
		errTerminal = term.IsTerminal(errOut.Fd())
	}

	return !a.noInput && inTerminal && outTerminal && errTerminal
}

// run is a testable, internal version of the Run function. Tests pass in a custom app pointer,
// where the Run function builds it
func run(ctx context.Context, a *app, args []string, stdout, stderr io.Writer) int {
	root := newRootCmd(a)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	err := root.ExecuteContext(ctx)

	var closeErr error
	// Close store if open
	if a.db != nil {
		closeErr = a.db.Close()
	}

	// partial sync should return exit code without printing error. Sync output already written by this point
	var cliErr *clierr.Error
	partialSync := false
	if errors.As(err, &cliErr) && cliErr.Code == clierr.SyncPartial {
		partialSync = true
		err = nil
	}

	if err != nil {
		printError(stderr, *a.format, err)
		return exitCode(err)
	}

	if closeErr != nil {
		printError(stderr, *a.format, closeErr)
		return exitCode(closeErr)
	}

	if partialSync {
		return 1
	}

	return 0 // success
}

// Run builds the root command with args and executes it, writing output to stdout or stderr
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	format := output.Table                              // default
	httpClient := http.Client{Timeout: 5 * time.Second} // 5 seconds per request
	a := app{format: &format, notionBaseURL: notion.BaseURL, notionHTTPClient: &httpClient, syncClock: &realClock{}}

	return run(ctx, &a, args, stdout, stderr)
}

// dbFilePathPerOS returns the file path for the tt SQLite database. This
// can be a custom path set using the TT_DB environment variable, otherwise
// a default directory is used
func dbFilePathPerOS(goos string) (string, error) {
	// Check for TT_DB override
	val, exists := os.LookupEnv("TT_DB")
	if exists && val == "" {
		return "", &clierr.Error{Code: clierr.DatabaseUnusable, Message: "TT_DB set with an empty value, remove it or set to an actual filepath", Details: map[string]any{"path": val}}
	} else if exists {
		return val, nil
	}

	// target data directory
	ttDir, err := ttDefaultDirectoryPerOS(goos)
	if err != nil {
		return "", err
	}

	return filepath.Join(ttDir, "tt.db"), nil
}

// ttDefaultDirectoryPerOS returns the default directory that tt data files are stored in, e.g.
// sync lock files and SQLite database files. The base directory is selected based on the user's
// operating system
func ttDefaultDirectoryPerOS(goos string) (string, error) {
	var ttDir string
	var home string

	// Check for XDG_DATA_HOME
	home = os.Getenv("XDG_DATA_HOME")
	if filepath.IsAbs(home) {
		ttDir = filepath.Join(home, "tt")

		err := os.MkdirAll(ttDir, 0o700) // user read+write+execute
		if err != nil {
			return "", &clierr.Error{Code: clierr.DatabaseUnusable, Message: "unable to create default data directory", Cause: err, Details: map[string]any{"path": ttDir}}
		}

		return ttDir, nil
	}

	// Fallback per OS
	if goos == "windows" {
		home = os.Getenv("LOCALAPPDATA")
		ttDir = filepath.Join(home, "tt")
		if !filepath.IsAbs(home) {
			return "", &clierr.Error{Code: clierr.DatabaseUnusable, Message: "LOCALAPPDATA is not set to an absolute path", Details: map[string]any{"path": ttDir}}
		}
	} else {
		homeDir, err := os.UserHomeDir()
		ttDir = filepath.Join(homeDir, ".local", "share", "tt")
		if err != nil || !filepath.IsAbs(homeDir) {
			return "", &clierr.Error{Code: clierr.DatabaseUnusable, Message: "unable to get user's home directory as an absolute path", Cause: err, Details: map[string]any{"path": ttDir}}
		}
	}

	err := os.MkdirAll(ttDir, 0o700) // user read+write+execute
	if err != nil {
		return "", &clierr.Error{Code: clierr.DatabaseUnusable, Message: "unable to create default data directory", Cause: err, Details: map[string]any{"path": ttDir}}
	}

	return ttDir, nil
}

// dbFilePath checks for an environmental override, otherwise returns the default database name in the
// application's data directory
func dbFilePath() (string, error) {
	return dbFilePathPerOS(runtime.GOOS)
}
