package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/output"
	"github.com/aims519/timetrack-notion/internal/store"
	"github.com/aims519/timetrack-notion/internal/timeparse"
	"github.com/spf13/cobra"
)

// editArgs encapsulate all the options the user can set when running the edit command
type editArgs struct {
	idPrefix          string
	description       string
	updateDescription bool
	start             string
	end               string
	taskSelector      string
	taskPageID        *string
	pickTask          bool
	allTasks          bool
}

// newEditCmd builds and returns the tt edit command with associated flags
func newEditCmd(a *app) *cobra.Command {
	var ea editArgs

	editCmd := &cobra.Command{
		Use:     "edit [entry]",
		Example: "edit 3e928f7 --description \"updated description\"",
		Short:   "edit an existing entry",
		Long:    "an entry is selected using its unique UUID prefix of at least 7 characters",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return &clierr.Error{Code: clierr.Usage, Message: "a single [entry] ID prefix argument is required"}
			} else {
				ea.idPrefix = args[0]
			}

			canPrompt := a.canPrompt(cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
			err := validateEditFlags(cmd, ea, canPrompt)
			if err != nil {
				return err
			}

			shortIDMap, err := buildShortIDMap(cmd.Context(), a.db)
			if err != nil {
				return err
			}

			entry, err := a.db.EntryByIDPrefix(cmd.Context(), store.DefaultContextID, strings.ToLower(ea.idPrefix))
			if err != nil {
				return handleTaskErrors(err, shortIDMap, "", ea.idPrefix)
			}

			// Check if Notion context is connected
			var warnings []output.Warning
			if ea.pickTask || ea.taskSelector != "" {
				err = requireConnectedContext(cmd.Context(), a.db, store.DefaultContextID)
				if err != nil {
					return err
				}

				// Auto refresh tasks if Notion token set
				if token := os.Getenv("NOTION_TOKEN"); token != "" {
					warnings, err = autoRefreshTaskCache(cmd.Context(), a, token)
					if err != nil {
						return err
					}

					// rebuild shortIDMap after task refresh
					shortIDMap, err = buildShortIDMap(cmd.Context(), a.db)
					if err != nil {
						return err
					}
				}

				opts := taskLookupOptions{
					allTasks:    ea.allTasks,
					pick:        ea.pickTask,
					selector:    ea.taskSelector,
					commandName: "edit",
					canPrompt:   canPrompt,
				}
				ea.taskPageID, err = resolveTaskPageIDFromSelectorOrPicker(cmd.Context(), a.db, opts, shortIDMap, cmd.InOrStdin(), cmd.ErrOrStderr())
				if err != nil {
					return handleTaskErrors(err, shortIDMap, ea.taskSelector, "")
				}
			}

			ea.updateDescription = cmd.Flag("description").Changed

			loc, err := timeparse.CurrentLocation()
			if err != nil {
				return err
			}
			nowLocal := time.Now().In(loc)

			updatedEntry, err := updateEntry(entry, ea, nowLocal, loc)
			if err != nil {
				return err
			}

			updatedAtLock := entry.UpdatedAt
			result, err := a.db.EditEntry(cmd.Context(), store.DefaultContextID, updatedEntry, updatedAtLock)
			if err != nil {
				return err
			}

			doc := output.NewEntryDoc(mapDBEntry(result, shortIDMap), warnings)
			return output.Write(cmd.OutOrStdout(), cmd.ErrOrStderr(), *a.format, doc, loc)
		},
	}

	editCmd.Flags().StringVar(&ea.description, "description", "", "update the description of the given entry, tasks that are unattached cannot have a nil description")
	editCmd.Flags().StringVar(&ea.start, "start", "", "update the start time of the given entry, can be today in HH:MM format or RFC3339 (YYYY-MM-DDTHH:mm:ss)")
	editCmd.Flags().StringVar(&ea.end, "end", "", "update the end time of a stopped entry, can be today in HH:MM format or RFC3339 (YYYY-MM-DDTHH:mm:ss)")
	editCmd.Flags().StringVar(&ea.taskSelector, "task", "", "sets the attached task of the entry, select using order number, short ID, or full page ID")
	editCmd.Flags().BoolVar(&ea.pickTask, "pick", false, "open a picker to choose a task")
	editCmd.Flags().BoolVar(&ea.allTasks, "all", false, "include tasks already marked 'done'")

	return editCmd
}

// validateEditFlags validates the provided flags and returns an error in the case of any conflicts
// or missing information
func validateEditFlags(cmd *cobra.Command, ea editArgs, canPrompt bool) error {
	// check at least one flag has been provided
	if !cmd.Flag("description").Changed && !cmd.Flag("start").Changed && !cmd.Flag("end").Changed && !cmd.Flag("task").Changed && !ea.pickTask {
		return &clierr.Error{Code: clierr.Usage, Message: "at least one change must be provided when editing an entry (--description, --task/--pick, --start, --end)"}
	}

	if len(ea.idPrefix) < 7 {
		return &clierr.Error{Code: clierr.Usage, Message: "entry ID prefix cannot be empty and must be at least 7 characters long"}
	}

	if ea.taskSelector != "" && ea.pickTask {
		return &clierr.Error{Code: clierr.Usage, Message: "either --task or --pick can be set, not both"}
	}

	if ea.pickTask && !canPrompt {
		return &clierr.Error{Code: clierr.Usage, Message: "--pick is not allowed when prompts are disabled (no terminal or --no-input)"}
	}

	if cmd.Flag("task").Changed && ea.taskSelector == "" {
		return &clierr.Error{Code: clierr.Usage, Message: "a selector must be provided with the --task flag"}
	}

	if cmd.Flag("start").Changed && ea.start == "" {
		return &clierr.Error{Code: clierr.Usage, Message: "a value for --start must be provided"}
	}

	if cmd.Flag("end").Changed && ea.end == "" {
		return &clierr.Error{Code: clierr.Usage, Message: "a value for --end must be provided"}
	}

	return nil
}

// updateEntry applies the provided values to a store Entry, and returns a validation error
// if any are not allowed
func updateEntry(e store.Entry, updates editArgs, nowLocal time.Time, loc *time.Location) (store.Entry, error) {
	result := e

	// start
	if updates.start != "" {
		start, err := timeparse.Parse(updates.start, nowLocal, loc)
		if err != nil {
			return store.Entry{}, err
		}

		result.StartUTC = start
	}

	// end time can only be updated for a stopped entry
	if updates.end != "" && e.EndUTC == nil {
		return store.Entry{}, &clierr.Error{Code: clierr.Usage, Message: "end time cannot be set on a running entry"}
	}
	if updates.end != "" && e.EndUTC != nil {
		end, err := timeparse.Parse(updates.end, nowLocal, loc)
		if err != nil {
			return store.Entry{}, err
		}

		result.EndUTC = &end
	}

	if result.EndUTC != nil && result.StartUTC.After(*result.EndUTC) {
		return store.Entry{}, &clierr.Error{Code: clierr.InvalidTime, Message: "entry end time cannot be before the start time", Details: map[string]any{"input": updates.end}}
	}

	if result.EndUTC != nil && result.StartUTC.Equal(*result.EndUTC) {
		return store.Entry{}, &clierr.Error{Code: clierr.InvalidTime, Message: "entry end time cannot be equal to its start time", Details: map[string]any{"input": result.StartUTC}}
	}

	if updates.taskPageID != nil {
		result.TaskPageID = updates.taskPageID
	}

	// description can only be updated to nil if the entry has a task attached
	if updates.updateDescription && updates.description == "" && result.TaskPageID == nil {
		return store.Entry{}, &clierr.Error{Code: clierr.Usage, Message: "entry has no task attached, cannot set its description to NULL"}
	} else if updates.description == "" && updates.updateDescription {
		result.Description = nil
	} else if updates.updateDescription {
		if count := len([]rune(updates.description)); count > store.MaxAllowedEntryDescriptionLength {
			return store.Entry{}, &clierr.Error{Code: clierr.Usage, Message: fmt.Sprintf("entry descriptions can only be up to %v characters long", store.MaxAllowedEntryDescriptionLength)}
		}
		result.Description = &updates.description
	}

	result.UpdatedAt = nowLocal.UTC()
	return result, nil
}
