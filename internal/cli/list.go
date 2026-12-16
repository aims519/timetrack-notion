package cli

import (
	"fmt"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/output"
	"github.com/aims519/timetrack-notion/internal/store"
	"github.com/aims519/timetrack-notion/internal/timeparse"
	"github.com/spf13/cobra"
)

type entryListArgs struct {
	unattached bool
	unsynced   bool
	limit      int
}

// newEntryListCmd builds and returns the tt list command with associated flags
func newEntryListCmd(a *app) *cobra.Command {
	var ela entryListArgs

	listCmd := &cobra.Command{
		Use:     "list",
		Example: "",
		Short:   "list time entries",
		Long:    "entries are listed for the current day by default, in chronological order based on when they were started",
		RunE: func(cmd *cobra.Command, args []string) error {
			// No args expected
			if len(args) > 0 {
				return &clierr.Error{Code: clierr.Usage, Message: fmt.Sprintf("unknown argument received: %q", args[0])}
			}

			if cmd.Flag("limit").Changed && ela.limit < 1 {
				return &clierr.Error{Code: clierr.Usage, Message: "--limit must be at least 1"}
			}

			loc, err := timeparse.CurrentLocation()
			if err != nil {
				return err
			}

			nowLocal := time.Now().UTC().In(loc)
			year, month, day := nowLocal.Date()
			todayStartUTC := time.Date(year, month, day, 0, 0, 0, 0, loc).UTC()

			listArgs := store.ListEntryArgs{
				StartUTC:   todayStartUTC,
				Unattached: ela.unattached,
				Unsynced:   ela.unsynced,
				Limit:      ela.limit,
			}
			entries, truncated, err := a.db.ListEntries(cmd.Context(), store.DefaultContextID, listArgs)
			if err != nil {
				return err
			}

			shortIDMap, err := buildShortIDMap(cmd.Context(), a.db)
			if err != nil {
				return err
			}

			var mappedEntries []output.Entry
			for _, e := range entries {
				mappedEntries = append(mappedEntries, mapDBEntry(e, shortIDMap))
			}

			doc := output.NewListDoc(mappedEntries, 0, truncated, nil)

			return output.Write(cmd.OutOrStdout(), cmd.ErrOrStderr(), *a.format, doc, loc)
		},
	}

	listCmd.Flags().BoolVar(&ela.unattached, "unattached", false, "filter only entries that are not attached to a task")
	listCmd.Flags().BoolVar(&ela.unsynced, "unsynced", false, "filter only entries that have not been successfully synced to Notion")
	listCmd.Flags().IntVar(&ela.limit, "limit", store.NoLimit, "optionally limit the number of results")

	return listCmd
}
