package cli

import (
	"context"
	"errors"
	"io"

	"github.com/aims519/timetrack-notion/internal/store"
)

// resolveTaskPageIDFromSelector attempts to match the user-provided task selector string to a task page ID via a store lookup
func resolveTaskPageIDFromSelector(ctx context.Context, s *store.Store, taskString string, shortIDMap map[string]string) (*string, error) {
	taskSelector, err := buildTaskSelector(taskString, true, shortIDMap) // include tasks marked as done
	if err != nil {
		return nil, handleTaskErrors(err, shortIDMap, taskString, "")
	}

	taskPageID, err := s.ResolveTask(ctx, taskSelector)
	if err != nil {
		return nil, handleTaskErrors(err, shortIDMap, taskString, "")
	}

	return taskPageID, nil
}

// taskLookupOptions encapsulates all options required when looking up a task's pageID
// by either selector string or picker
type taskLookupOptions struct {
	pick        bool
	allTasks    bool
	selector    string
	commandName string
	canPrompt   bool
}

// resolveTaskPageIDFromSelectorOrPicker either presents the user with a picker form, or tries to match the given task selector to
// a task pageID. If an ambiguous result is returned for the given selector, a picker is presented with the possible candidates
// as options
func resolveTaskPageIDFromSelectorOrPicker(ctx context.Context, s *store.Store, opts taskLookupOptions, shortIDMap map[string]string, stdIn io.Reader, stdErr io.Writer) (*string, error) {
	if opts.pick {
		tasks, err := loadAllTasks(ctx, s, opts.allTasks, shortIDMap, opts.commandName)
		if err != nil {
			return nil, err
		}

		selectedPageID, err := runPickerForm(ctx, tasks, stdIn, stdErr)
		if err != nil {
			return nil, err
		}
		return &selectedPageID, nil
	}

	selector, err := buildTaskSelector(opts.selector, opts.allTasks, shortIDMap)
	if err != nil {
		return nil, err
	}

	// if the task fails to resolve with an ambiguous task error, present the user
	// with a picker to choose between candidates. Only if prompting is allowed
	taskPageID, err := s.ResolveTask(ctx, selector)
	var ambigErr *store.AmbiguousTaskError
	if opts.canPrompt && errors.As(err, &ambigErr) {
		pickedCandidate, err := runPickerForm(ctx,
			mapDbTasks(ambigErr.Candidates, shortIDMap, false, nil).Tasks,
			stdIn,
			stdErr)
		if err != nil {
			return nil, err
		}
		taskPageID = &pickedCandidate
	} else if err != nil {
		return nil, err
	}

	return taskPageID, nil
}
