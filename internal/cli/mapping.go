package cli

import (
	"context"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/output"
	"github.com/aims519/timetrack-notion/internal/store"
	"github.com/aims519/timetrack-notion/internal/sync"
	"github.com/aims519/timetrack-notion/internal/taskcache"
	"github.com/aims519/timetrack-notion/internal/timeparse"
)

const staleTimerThreshold = 12 * time.Hour

// mapNullableDBEntry is a wrapper to handle cases where a result from
// the DB may be nil
func mapNullableDBEntry(e *store.Entry, shortIDMap map[string]string) *output.Entry {
	if e == nil {
		return nil
	}

	result := mapDBEntry(*e, shortIDMap)
	return &result
}

// mapDBEntry maps the properties of an Entry returned from
// the store into an output.Entry
func mapDBEntry(e store.Entry, shortIDMap map[string]string) output.Entry {
	mapped := output.Entry{
		ID:          e.ID,
		Start:       output.NewUTCTime(e.StartUTC),
		Description: e.Description,
		SyncState:   e.SyncState,
		SyncError:   e.SyncError,
	}

	if e.EndUTC != nil {
		t := output.NewUTCTime(*e.EndUTC)
		mapped.End = &t
	}

	if e.TaskPageID != nil && e.TaskName != nil {
		mapped.Task = &output.TaskRef{PageID: *e.TaskPageID, Name: *e.TaskName}
		if short, found := shortIDMap[*e.TaskPageID]; found {
			mapped.Task.ShortID = short
		}
	}

	mapped.Minutes = elapsedMinutes(e.StartUTC, e.EndUTC)
	mapped.Seconds = elapsedSeconds(e.StartUTC, e.EndUTC)

	return mapped
}

func elapsedMinutes(start time.Time, end *time.Time) *int {
	if end == nil {
		return nil
	}

	result := timeparse.EntryMinutes(start, *end)
	return &result
}

func elapsedSeconds(start time.Time, end *time.Time) *int {
	if end == nil {
		return nil
	}

	diff := end.Sub(start).Round(time.Second).Seconds()
	result := int(diff)
	return &result
}

// mapDBStatus maps a status retrieved from the store into an output format
func mapDBStatus(s store.Status, nowUTC time.Time, shortIDMap map[string]string) output.StatusDoc {
	runningEntry := mapNullableDBEntry(s.Running, shortIDMap)
	var runningElapsedSeconds int
	if runningEntry != nil {
		runningElapsedSeconds = *elapsedSeconds(s.Running.StartUTC, &nowUTC)
	}

	// Sum total minutes for today's entries. A running entry started today counts up until now.
	totalTodayMinutes := 0
	for _, e := range s.TodayEntries {
		if e.EndUTC != nil {
			totalTodayMinutes += timeparse.EntryMinutes(e.StartUTC, *e.EndUTC)
		} else {
			totalTodayMinutes += timeparse.EntryMinutes(e.StartUTC, nowUTC)
		}
	}

	todayCounts := output.TodayCounts{
		Entries: len(s.TodayEntries),
		Minutes: totalTodayMinutes,
	}

	countsSummary := output.CountsSummary{
		Pending: s.CountSummary.Pending,
		Waiting: s.CountSummary.Waiting,
		Blocked: s.CountSummary.Blocked,
	}

	warnings := runningEntryWarnings(s.Running, nowUTC)

	result := output.NewStatusDoc(runningEntry,
		runningElapsedSeconds,
		todayCounts,
		countsSummary,
		s.Connected,
		warnings,
	)
	return result
}

// runningEntryWarnings returns a warning if the entry has been running
// for > 12h
func runningEntryWarnings(e *store.Entry, nowUTC time.Time) []output.Warning {
	if e == nil {
		return []output.Warning{}
	}

	if duration := nowUTC.Sub(e.StartUTC); duration > staleTimerThreshold {
		return []output.Warning{{Code: output.StaleTimer, Message: "timer has been running for over 12 hours"}}
	}

	return []output.Warning{}
}

func mapDbTasks(inputs []store.Task, shortIDMap map[string]string, truncated bool, w []output.Warning) output.TaskListDoc {
	tasks := make([]output.TaskItem, len(inputs))
	for i, obj := range inputs {
		var shortID string
		if val, found := shortIDMap[obj.PageID]; found {
			shortID = val
		} else {
			shortID = obj.PageID
		}

		var projectRef *output.ProjectRef
		if obj.ProjectPageID != nil && obj.ProjectName != nil {
			projectRef = &output.ProjectRef{
				PageID: *obj.ProjectPageID,
				Name:   *obj.ProjectName,
			}
		}

		tasks[i] = output.TaskItem{
			PageID:  obj.PageID,
			ShortID: shortID,
			Name:    obj.Name,
			Project: projectRef,
			Order:   obj.SortOrder,
			Done:    obj.Done,
		}
	}

	return output.NewTaskListDoc(tasks, truncated, w)
}

// buildShortIDMap returns a map of all task IDs to short IDs, used for constructing the
// Entry output in several commands
func buildShortIDMap(ctx context.Context, s *store.Store) (map[string]string, error) {
	allTaskIDs, err := s.AllTaskIDs(ctx)
	if err != nil {
		return nil, err
	}

	return taskcache.ShortIDs(allTaskIDs)
}

// mapSyncResults maps a slice of sync.Result items to a slice of output.SyncResult items
// for output reporting
func mapSyncResults(results []sync.Result) ([]output.SyncResult, error) {
	mapped := []output.SyncResult{}
	for _, r := range results {
		out, err := mapSyncResult(r)
		if err != nil {
			return nil, err
		}
		mapped = append(mapped, out)
	}

	return mapped, nil
}

// mapSyncResult maps a result from the sync package into an
// output.SyncResult
func mapSyncResult(r sync.Result) (output.SyncResult, error) {
	var code sync.ErrorCode
	var msg string
	if r.SyncErrorCode != nil {
		code = *r.SyncErrorCode
	}

	if r.SyncError != nil {
		msg = *r.SyncError
	}

	switch r.Status {
	case sync.StatusFailed:
		return output.NewFailedResult(r.Entry.ID, formatEntryLabel(r.Entry), output.SyncErrorCode(code), msg), nil
	case sync.StatusBlocked:
		return output.NewBlockedResult(r.Entry.ID, formatEntryLabel(r.Entry), output.SyncErrorCode(code), msg), nil
	case sync.StatusSynced:
		return output.NewSyncedResult(r.Entry.ID, formatEntryLabel(r.Entry), elapsedMinutes(r.Entry.StartUTC, r.Entry.EndUTC)), nil
	default:
		return output.SyncResult{}, &clierr.Error{Code: clierr.Internal, Message: "unknown sync result status can't be mapped", Details: map[string]any{"sync_status": r.Status}}
	}
}

func formatEntryLabel(e store.Entry) string {
	var label string
	if e.Description != nil {
		label = *e.Description
	} else if e.TaskName != nil {
		label = *e.TaskName
	} else {
		label = "(no description)"
	}

	return label
}
