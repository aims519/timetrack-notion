package cli

import (
	"context"
	"errors"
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
	since      string
	until      string
	week       bool
	wide       bool
	task       string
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

			if cmd.Flag("task").Changed && ela.task == "" {
				return &clierr.Error{Code: clierr.Usage, Message: "--task selector value cannot be empty"}
			}

			loc, err := timeparse.CurrentLocation()
			if err != nil {
				return err
			}

			nowUTC := time.Now().UTC()
			nowLocal := nowUTC.In(loc)
			startUTC, endUTC, err := validateEntryListArgs(ela, nowLocal, loc)
			if err != nil {
				return err
			}

			// task filter
			shortIDMap, err := buildShortIDMap(cmd.Context(), a.db)
			if err != nil {
				return err
			}

			var taskPageID *string
			if ela.task != "" {
				err = requireConnectedContext(cmd.Context(), a.db, store.DefaultContextID)
				if err != nil {
					return err
				}

				taskPageID, err = resolveListTaskFilterPageID(cmd.Context(), a.db, ela, shortIDMap)
				if err != nil {
					return err
				}
			}

			// Query database
			listArgs := store.ListEntryArgs{
				StartUTC:   startUTC,
				EndUTC:     endUTC,
				Unattached: ela.unattached,
				Unsynced:   ela.unsynced,
				TaskPageID: taskPageID,
			}
			entries, err := a.db.ListEntries(cmd.Context(), store.DefaultContextID, listArgs)
			if err != nil {
				return err
			}

			// Calculate the total_minutes here and then apply any --limit
			var totalMinutes int
			for _, e := range entries {
				// end should be now if the entry is not stopped
				end := nowUTC
				if e.EndUTC != nil {
					end = *e.EndUTC
				}

				totalMinutes += timeparse.EntryMinutes(e.StartUTC, end)
			}

			var truncated bool
			if ela.limit != store.NoLimit && len(entries) > ela.limit {
				truncated = true // more rows exist but omitted
				entries = entries[:ela.limit]
			}

			var mappedEntries []output.Entry
			for _, e := range entries {
				mappedEntries = append(mappedEntries, mapDBEntry(e, shortIDMap))
			}

			doc := output.NewListDoc(mappedEntries, totalMinutes, truncated, ela.wide, nil)

			return output.Write(cmd.OutOrStdout(), cmd.ErrOrStderr(), *a.format, doc, loc)
		},
	}

	listCmd.Flags().BoolVar(&ela.unattached, "unattached", false, "filter only entries that are not attached to a task")
	listCmd.Flags().BoolVar(&ela.unsynced, "unsynced", false, "filter only entries that have not been successfully synced to Notion")
	listCmd.Flags().IntVar(&ela.limit, "limit", store.NoLimit, "optionally limit the number of results")
	listCmd.Flags().StringVar(&ela.since, "since", "", "returns entries with a start time >= YYYY-MM-DD")
	listCmd.Flags().StringVar(&ela.until, "until", "", "returns entries with a start time <= YYYY-MM-DD")
	listCmd.Flags().BoolVar(&ela.wide, "wide", false, fmt.Sprintf(`show entry descriptions in full, otherwise they are cut to %v characters`, output.MaxEntryDescriptionLength))
	listCmd.Flags().BoolVar(&ela.week, "week", false, "returns entries started during the current week (MON-SUN)")
	listCmd.Flags().StringVar(&ela.task, "task", "", "returns entries that are attached to the provided task, select using order number, short ID ")

	return listCmd
}

// validateEntryListArgs checks for invalid combinations of flags, required flags that are missing,
// or flags with malformed values. Returns the UTC start and end times to be used in the store query.
func validateEntryListArgs(ela entryListArgs, now time.Time, loc *time.Location) (startUTC time.Time, endUTC *time.Time, err error) {
	if ela.week && (ela.since != "" || ela.until != "") {
		return time.Time{}, nil, &clierr.Error{Code: clierr.Usage, Message: "--week cannot be used at the same time as --since/until"}
	}

	// calculate start of current week
	if ela.week {
		startOfWeek := now
		for startOfWeek.Weekday() != time.Monday {
			startOfWeek = startOfWeek.AddDate(0, 0, -1)
		}

		year, month, day := startOfWeek.Date()
		startOfWeek = time.Date(year, month, day, 0, 0, 0, 0, loc)

		return startOfWeek.UTC(), nil, nil
	}

	if ela.since != "" {
		startUTC, err = timeparse.ParseDate(ela.since, loc, false)
		if err != nil {
			return startUTC, nil, err
		}
	} else {
		// default to start of today if not since date provided
		year, month, day := now.Date()
		startUTC = time.Date(year, month, day, 0, 0, 0, 0, loc).UTC()
	}

	if ela.until != "" {
		endTime, err := timeparse.ParseDate(ela.until, loc, true)
		if err != nil {
			return startUTC, nil, err
		}

		endUTC = &endTime

		if endUTC.Before(startUTC) {
			return startUTC, nil, &clierr.Error{Code: clierr.Usage, Message: "--until time cannot be before the start time (--since or start of current day)"}
		}
	}

	return startUTC, endUTC, nil
}

// resolveListTaskFilterPageID attempts to match the user-provided task selector string to a task page ID via a store lookup
func resolveListTaskFilterPageID(ctx context.Context, s *store.Store, ela entryListArgs, shortIDMap map[string]string) (*string, error) {
	taskSelector, err := buildTaskSelector(ela.task, true, shortIDMap) // include tasks marked as done
	if err != nil {
		return nil, handleListTaskFilterError(err, shortIDMap, ela.task)
	}

	taskPageID, err := s.ResolveTask(ctx, taskSelector)
	if err != nil {
		return nil, handleListTaskFilterError(err, shortIDMap, ela.task)
	}

	return taskPageID, nil
}

// handleTaskErrors takes errors returned from commands that attach tasks to entries, and provides the appropriate context
// for the final CLI error
func handleListTaskFilterError(err error, shortIDMap map[string]string, taskSelector string) error {
	var ambiguousTaskErr *store.AmbiguousTaskError
	if errors.As(err, &ambiguousTaskErr) {
		listDoc := mapDbTasks(ambiguousTaskErr.Candidates, shortIDMap, false, nil)
		return &clierr.Error{Code: clierr.AmbiguousSelector, Message: "unable to find unique task", Details: map[string]any{"selector": taskSelector, "candidates": listDoc.Tasks}}
	}

	if errors.Is(err, store.ErrTaskNotFound) {
		return &clierr.Error{Code: clierr.NotFound, Message: store.ErrTaskNotFound.Error(), Details: map[string]any{"selector": taskSelector}}
	}

	return err
}
