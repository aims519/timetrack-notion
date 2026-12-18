package cli

import (
	"context"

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
