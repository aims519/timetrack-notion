package cli

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/notion"
	"github.com/aims519/timetrack-notion/internal/output"
	"github.com/aims519/timetrack-notion/internal/sync"
	"github.com/aims519/timetrack-notion/internal/timeparse"
	"github.com/spf13/cobra"
)

// newSyncCmd builds and returns a new instance of the sync command
func newSyncCmd(a *app) *cobra.Command {
	var retryBlocked bool
	syncCmd := &cobra.Command{
		Use:   "sync",
		Short: "sync local tracked entries with Notion",
		RunE: func(cmd *cobra.Command, args []string) error {
			loc, err := timeparse.CurrentLocation()
			if err != nil {
				return err
			}
			// Allow CTRL+C to send a cancellation during a sync run
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			lockFilePath := syncLockFilePath(a.dbFilePath)

			token := os.Getenv("NOTION_TOKEN")

			if token == "" {
				return &clierr.Error{Code: clierr.NoToken, Message: "notion API token not found, make sure NOTION_TOKEN is set"}
			}
			notionClient := notion.NewClient(a.notionBaseURL, token, a.notionHTTPClient)

			retrySettings := sync.DefaultRetrySettings(rand.NewPCG(rand.Uint64(), rand.Uint64()))
			runSettings := sync.RunSettings{RetryBlocked: retryBlocked}
			results, err := sync.Run(ctx, a.db, notionClient, &syncClock{}, lockFilePath, retrySettings, runSettings)

			nonCancel := context.WithoutCancel(ctx)

			// offline error should include pending and synced entry counts in error details
			var cliErr *clierr.Error
			if errors.As(err, &cliErr) && cliErr.Code == clierr.Offline {

				// error reading summary shouldn't hide the offline error, but counts are omitted
				summary, summaryErr := a.db.CountSummary(nonCancel)
				if summaryErr != nil {
					return &clierr.Error{Code: cliErr.Code, Message: cliErr.Message, Cause: errors.Join(err, summaryErr)}
				}

				var syncedCount int
				for _, r := range results {
					if r.Status == sync.StatusSynced {
						syncedCount++
					}
				}

				return &clierr.Error{Code: cliErr.Code, Message: cliErr.Message, Details: map[string]any{"pending": summary.Pending, "synced": syncedCount}, Cause: err}
			}

			if err != nil {
				return err
			}

			// block cancellation to avoid incomplete output
			summary, err := a.db.CountSummary(nonCancel)
			if err != nil {
				return err
			}

			mapped, err := mapSyncResults(results)
			if err != nil {
				return err
			}
			doc := output.NewSyncDoc(mapped, summary.Waiting, summary.Blocked, nil)
			err = output.Write(cmd.OutOrStdout(), cmd.ErrOrStderr(), *a.format, doc, loc)

			if err != nil {
				return err
			}

			// return partial sync error here if applicable
			if doc.Summary.Failed > 0 || doc.Summary.Blocked > 0 {
				return &clierr.Error{Code: clierr.SyncPartial, Message: "some entries failed or were blocked in this run"}
			}

			return nil
		},
	}

	syncCmd.Flags().BoolVar(&retryBlocked, "retry-blocked", false, "retry sync for entries previously marked as blocked")

	return syncCmd
}

// syncLockFilePath returns the sync lock file path for a given database file.
// Lock files always live next to their associated database file.
//
//	example:
//	dbPath := /some/path/tt.db
//	lockPath := /some/path/tt.db.lock
func syncLockFilePath(dbPath string) string {
	return dbPath + ".lock"
}

// syncClock gives sync the real time, in UTC
type syncClock struct{}

// NowUTC returns the current time in UTC
func (c *syncClock) NowUTC() time.Time {
	return time.Now().UTC()
}

// Sleep starts a timer and waits for it to complete, interrupting if the given
// context is cancelled
func (c *syncClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
