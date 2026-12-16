package cli

import (
	"time"

	"github.com/aims519/timetrack-notion/internal/output"
	"github.com/aims519/timetrack-notion/internal/store"
	"github.com/aims519/timetrack-notion/internal/timeparse"
	"github.com/spf13/cobra"
)

type entryListArgs struct {
	unattached bool
	unsynced   bool
}

// newEntryListCmd builds and returns the tt list command with associated flags
func newEntryListCmd(a *app) *cobra.Command {
	var ela entryListArgs

	listCmd := &cobra.Command{
		Use:     "list",
		Example: "",
		Short:   "list time entries",
		Long:    "entries are listed for the current day by default, in chronological order based on when they were started",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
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
			}
			entries, err := a.db.ListEntries(cmd.Context(), store.DefaultContextID, listArgs)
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

			doc := output.NewListDoc(mappedEntries, 0, false, nil)

			return output.Write(cmd.OutOrStdout(), cmd.ErrOrStderr(), *a.format, doc, loc)
		},
	}

	listCmd.Flags().BoolVar(&ela.unattached, "unattached", false, "filter only entries that are not attached to a task")
	listCmd.Flags().BoolVar(&ela.unsynced, "unsynced", false, "filter only entries that have not been successfully synced to Notion")

	return listCmd
}
