// Package sync pushes local time entries to Notion
package sync

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/notion"
	"github.com/aims519/timetrack-notion/internal/store"
)

// syncPendingEntry updates Notion with the details of a pending entry
func syncPendingEntry(ctx context.Context, entriesDataSourceID string, e store.Entry, m notionEntryManager, clock clock) (Result, error) {
	// default title to description, else task name
	var title string
	var description string
	if e.Description != nil {
		title = *e.Description
		description = *e.Description
	} else {
		title = *e.TaskName
	}

	// check if page already exists
	entryPageID := e.EntryPageID
	if e.EntryPageID == nil {
		foundEntryPageID, findErr := findEntryPage(ctx, m, e.ID, entriesDataSourceID)
		if findErr != nil {
			return Result{}, findErr
		}
		entryPageID = foundEntryPageID
	}

	// entries marked as deleted with no Notion page succeed
	if entryPageID == nil && e.DeletedAt != nil {
		syncedAt := clock.NowUTC()
		return syncResultSuccess(e, entryPageID, syncedAt), nil
	}

	var err error
	// blocked entries with a missing time entry row handled here by trying to restore the row if it's trashed, and
	// creating a new entry row if the last one was deleted
	if entryPageID != nil && e.SyncState == string(StatusBlocked) && e.SyncErrorCode != nil && *e.SyncErrorCode == string(ErrorCodeRowMissing) && e.DeletedAt == nil {
		err = restorePage(ctx, m, entriesDataSourceID, *entryPageID, title, description, e)

		// Entry page is gone for good
		if errors.Is(err, errEntryPageDeleted) {
			foundPageID, findErr := findEntryPage(ctx, m, e.ID, entriesDataSourceID)
			if findErr != nil {
				return Result{}, findErr
			}
			entryPageID = foundPageID

			if foundPageID != nil {
				err = updatePage(ctx, m, entriesDataSourceID, *foundPageID, title, description, e)
			} else {
				entryPageID, err = createPage(ctx, m, entriesDataSourceID, title, description, e)
			}
		}
	} else if entryPageID != nil && e.DeletedAt == nil {
		err = updatePage(ctx, m, entriesDataSourceID, *entryPageID, title, description, e)
	} else if entryPageID != nil && e.DeletedAt != nil {
		err = trashPage(ctx, m, entriesDataSourceID, *entryPageID)
	} else {
		entryPageID, err = createPage(ctx, m, entriesDataSourceID, title, description, e)
	}
	if err != nil {
		return Result{}, err
	}

	// success case
	syncedAt := clock.NowUTC()
	return syncResultSuccess(e, entryPageID, syncedAt), nil
}

// findEntryPage attempts to look up a Notion entry page using the Local ID property, and returns the page ID if found
func findEntryPage(ctx context.Context, m notionEntryManager, entryID, entriesDataSourceID string) (*string, error) {
	entryPage, found, err := m.FindEntryPage(ctx, entriesDataSourceID, "Local ID", entryID)
	if err != nil {
		return nil, err
	}
	if found {
		return &entryPage.ID, nil
	}

	return nil, nil
}

// handleSyncError maps an error encountered during a sync operation to Notion to a Result,
// which should then be used to update the entry in the database accordingly
func handleSyncError(e store.Entry, err error) (Result, error) {
	var tooManyReq *notion.TooManyRequestsError
	if errors.As(err, &tooManyReq) {
		// if this error gets here it must have failed its max retry attempts
		// recorded as a failure to try again next run
		return syncResultFailed(e, ErrorCodeRateLimited, tooManyReq.Error()), nil
	}

	if errors.Is(err, context.Canceled) {
		return Result{}, &clierr.Error{Code: clierr.Cancelled, Message: "sync run was cancelled", Cause: err}
	}

	if errors.Is(err, notion.ErrDataSourceUnusable) {
		return Result{}, err
	}

	var cliErr *clierr.Error
	if errors.As(err, &cliErr) {
		if errors.Is(err, errEntryPageDeleted) || errors.Is(err, errEntryPageTrashed) {
			return syncResultBlocked(e, ErrorCodeRowMissing, cliErr.Message), nil
		}

		if errors.Is(err, errTaskNotFound) {
			return syncResultBlocked(e, ErrorCodeTaskNotFound, cliErr.Message), nil
		}

		switch cliErr.Code {
		case clierr.AccessDenied:
			return Result{}, &clierr.Error{Code: clierr.AccessDenied, Message: "notion access denied, token invalid"}
		case clierr.Usage:
			return syncResultBlocked(e, ErrorCodeBadRequest, cliErr.Message), nil
		case clierr.NotFound:
			return syncResultBlocked(e, ErrorCodeTaskNotFound, cliErr.Message), nil
		case clierr.Offline:
			return Result{}, &clierr.Error{Code: clierr.Offline, Message: "notion unresponsive"}
		default:
			return syncResultFailed(e, ErrorCodeServerError, cliErr.Message), nil
		}
	}

	return syncResultFailed(e, ErrorCodeServerError, err.Error()), nil
}

// Status acts as an enum for all possible entry statuses
type Status string

const (
	// StatusBlocked indicates a local entry cannot be synced to Notion due to a permanent error that needs to be addressed, e.g. task_not_found, row_missing, bad_request
	StatusBlocked Status = "blocked"

	// StatusFailed indicates that the sync operation for an entry failed due to a temporary Notion error that will be retried next run
	StatusFailed Status = "failed"

	// StatusSynced indicates that a local entry was successfully synced to Notion
	StatusSynced Status = "synced"
)

// Result represents the result of syncing a single local time entry
type Result struct {
	EntryPageID   *string
	Entry         store.Entry
	Status        Status
	SyncedAt      *time.Time
	SyncError     *string
	SyncErrorCode *ErrorCode
}

// ErrorCode acts as an enum for possible sync errors
type ErrorCode string

const (
	// ErrorCodeRateLimited indicates that Notion has rejected a request with a 429 result that persists after retries
	ErrorCodeRateLimited ErrorCode = "rate_limited"

	// ErrorCodeServerError indicates that Notion has returned a 5xx error code
	ErrorCodeServerError ErrorCode = "server_error"

	// ErrorCodeTaskNotFound indicates that the Notion task the local entry is attached to can no longer be found in Notion
	ErrorCodeTaskNotFound ErrorCode = "task_not_found"

	// ErrorCodeRowMissing indicates that a previously created Notion time entry row has been trashed or deleted
	ErrorCodeRowMissing ErrorCode = "row_missing"

	// ErrorCodeBadRequest indicates that Notion has rejected a request as invalid
	ErrorCodeBadRequest ErrorCode = "bad_request"
)

// syncResultSuccess constructs a Result with status of 'synced', with appropriate
// properties set
func syncResultSuccess(entry store.Entry, entryPageID *string, syncedAt time.Time) Result {
	return Result{
		Entry:       entry,
		EntryPageID: entryPageID,
		Status:      StatusSynced,
		SyncedAt:    &syncedAt,
		SyncError:   nil,
	}
}

// syncResultFailed constructs a Result with a status of 'failed', with appropriate
// properties set
func syncResultFailed(entry store.Entry, code ErrorCode, errorMsg string) Result {
	return Result{
		Entry:         entry,
		EntryPageID:   nil,
		Status:        StatusFailed,
		SyncedAt:      nil,
		SyncError:     &errorMsg,
		SyncErrorCode: &code,
	}
}

// syncResultBlocked constructs a Result with a status of 'blocked', with appropriate
// properties set
func syncResultBlocked(entry store.Entry, code ErrorCode, errorMsg string) Result {
	return Result{
		Entry:         entry,
		EntryPageID:   nil,
		Status:        StatusBlocked,
		SyncedAt:      nil,
		SyncError:     &errorMsg,
		SyncErrorCode: &code,
	}
}

// checkDataSource returns an error if the entries data source is missing or trashed in Notion,
// wrapping ErrDataSourceUnusable, or if Notion couldn't be asked
func checkDataSource(ctx context.Context, m notionEntryManager, dataSourceID string) error {
	ds, err := m.GetDataSource(ctx, dataSourceID)
	var cliErr *clierr.Error
	if errors.As(err, &cliErr) && cliErr.Code == clierr.NotFound {
		return &clierr.Error{Code: clierr.NotFound, Message: "saved entries data source not found in Notion, restore or re-share", Cause: notion.ErrDataSourceUnusable}
	}
	if err != nil {
		return err
	}
	if ds.InTrash {
		return &clierr.Error{Code: clierr.NotFound, Message: "saved entries data source trashed in Notion, restore or init", Cause: notion.ErrDataSourceUnusable}
	}

	return nil
}

// createPage creates a Notion page for an entry and returns its ID. A 404 could mean the data
// source is gone, so it's checked again: if the check fails, that error is returned instead
// of the 404
func createPage(ctx context.Context, m notionEntryManager, entriesDataSourceID string, title, description string, e store.Entry) (*string, error) {
	createdPage, err := m.CreateEntryPage(ctx, entriesDataSourceID, title, description, e.ID, *e.TaskPageID, e.StartUTC, *e.EndUTC)

	var cliErr *clierr.Error
	if errors.As(err, &cliErr) && cliErr.Code == clierr.NotFound {
		if err := checkDataSource(ctx, m, entriesDataSourceID); err != nil {
			return nil, err
		}
	}

	if err != nil {
		return nil, err
	}

	return &createdPage.ID, nil
}

// errTaskNotFound is returned in the specific case when an entry's task relation is not found
var errTaskNotFound = errors.New("related task could not be found")

// errEntryPageDeleted is returned in the specific case when an entry's corresponding Notion page has been deleted and cannot be restored
var errEntryPageDeleted = errors.New("entry page deleted")

// errEntryPageTrashed is returned in the specific case when an entry's corresponding Notion page has been trashed and can be restored
var errEntryPageTrashed = errors.New("entry page trashed")

// updatePage updates an entry's existing Notion page with the provided entry details
func updatePage(ctx context.Context, m notionEntryManager, entriesDataSourceID string, entryPageID string, title, description string, e store.Entry) error {
	_, err := m.UpdateEntryPage(ctx, entryPageID, entriesDataSourceID, title, description, e.ID, *e.TaskPageID, e.StartUTC, *e.EndUTC)

	var cliErr *clierr.Error
	if errors.As(err, &cliErr) {
		return classifyWriteError(ctx, m, entriesDataSourceID, *cliErr, entryPageID)
	}

	return err
}

// restorePage updates an Entry page in Notion while also restoring it from the trash
func restorePage(ctx context.Context, m notionEntryManager, entriesDataSourceID string, entryPageID string, title, description string, e store.Entry) error {
	_, err := m.RestoreEntryPage(ctx, entryPageID, entriesDataSourceID, title, description, e.ID, *e.TaskPageID, e.StartUTC, *e.EndUTC)

	var cliErr *clierr.Error
	if errors.As(err, &cliErr) {
		return classifyWriteError(ctx, m, entriesDataSourceID, *cliErr, entryPageID)
	}

	return err
}

// classifyWriteError handles error cases from Notion where either the entry page is not found, or a generic usage problem
// and returns an error with appropriate detail
func classifyWriteError(ctx context.Context, m notionEntryManager, entriesDataSourceID string, cliErr clierr.Error, entryPageID string) error {
	if cliErr.Code == clierr.NotFound {
		if err := checkDataSource(ctx, m, entriesDataSourceID); err != nil {
			return err
		}

		var entryPageErr *clierr.Error
		_, pageErr := m.EntryPage(ctx, entryPageID, entriesDataSourceID)
		if errors.As(pageErr, &entryPageErr) && entryPageErr.Code == clierr.NotFound {
			// entry page not found => row_missing
			return &clierr.Error{Code: clierr.NotFound, Message: "entry page deleted in Notion", Cause: errEntryPageDeleted}
		}
		if pageErr != nil {
			return pageErr
		}
		// entry page must exist => task_not_found is the only possible reason
		return &clierr.Error{Code: clierr.NotFound, Message: "task not found in Notion", Cause: errTaskNotFound}
	}

	if cliErr.Code == clierr.Usage {
		page, pageErr := m.EntryPage(ctx, entryPageID, entriesDataSourceID)
		var entryPageErr *clierr.Error
		if errors.As(pageErr, &entryPageErr) && entryPageErr.Code == clierr.NotFound {
			// entry page not found => row_missing
			return &clierr.Error{Code: clierr.NotFound, Message: "entry page deleted in Notion", Cause: errEntryPageDeleted}
		}
		if pageErr != nil {
			return pageErr
		}
		if page.InTrash {
			return &clierr.Error{Code: clierr.NotFound, Message: "entry page trashed in Notion", Cause: errEntryPageTrashed}
		}
	}

	return &cliErr
}

// trashPage updates the in_trash property of the corresponding Notion page to true.
// A 404 could mean the data source is gone, so the data source is checked again: if the check
// fails, that error is returned instead of the 404. If a 400 is returned, this could be because the page is
// already trashed, and if so no error is returned as the sync can be marked successful
func trashPage(ctx context.Context, m notionEntryManager, entriesDataSourceID string, entryPageID string) error {
	_, err := m.TrashEntryPage(ctx, entryPageID, entriesDataSourceID)

	var cliErr *clierr.Error
	if errors.As(err, &cliErr) {
		if cliErr.Code == clierr.NotFound {
			if err := checkDataSource(ctx, m, entriesDataSourceID); err != nil {
				return err
			}
		}
		if cliErr.Code == clierr.Usage {
			page, lookupErr := m.EntryPage(ctx, entryPageID, entriesDataSourceID)
			// return lookup error if one should occur, since we can't tell if the page is trashed or not
			if lookupErr != nil {
				return lookupErr
			}
			if page.InTrash {
				return nil
			}

			// return original usage error
			return err
		}
	}

	return err
}

// RetrySettings encapsulates all settings required to handle automatic retries
// of sync-related requests to Notion
type RetrySettings struct {
	maxAttempts        int
	maxNetworkFailures int
	base               time.Duration
	cap                time.Duration
	rnd                *rand.Rand
}

// DefaultRetrySettings builds RetrySettings with default values,
// using the provided rand.Source for jitter
func DefaultRetrySettings(source rand.Source) RetrySettings {
	return RetrySettings{
		maxAttempts:        5,
		maxNetworkFailures: 3,
		base:               1 * time.Second,
		cap:                30 * time.Second,
		rnd:                rand.New(source),
	}
}

// RunSettings encapsulates settings passed to a sync run
type RunSettings struct {
	RetryBlocked bool
}

// withRetry wraps calls to Notion that should be retried in the event of a 429 or 5xx response.
// If the network failure count reaches the max allowed, latest error is returned without a retry
func withRetry[T any](ctx context.Context, clock clock, settings RetrySettings, networkFailures *int, op func() (T, error)) (T, error) {
	var res T
	var err error
	for i := 1; i <= settings.maxAttempts; i++ {
		res, err = op()

		if errors.Is(err, context.Canceled) {
			return res, &clierr.Error{Code: clierr.Cancelled, Message: "operation was cancelled", Cause: err}
		}

		// bump network failure count to ensure correct count is recorded before any early returns
		if errors.Is(err, notion.ErrNetworkFailure) && networkFailures != nil {
			*networkFailures++
		}

		if i == settings.maxAttempts {
			return res, err
		}

		var wait time.Duration
		var tooManyReq *notion.TooManyRequestsError
		switch {
		case errors.As(err, &tooManyReq):
			if tooManyReq.RetryAfterSeconds != nil {
				wait = time.Duration(*tooManyReq.RetryAfterSeconds) * time.Second
			} else {
				// No retry specified, fall back to our own wait time + jitter
				wait = backOffWait(settings.base, settings.cap, i, settings.rnd)
			}
		case errors.Is(err, notion.ErrServerError):
			wait = backOffWait(settings.base, settings.cap, i, settings.rnd)
		case errors.Is(err, notion.ErrNetworkFailure):
			if networkFailures != nil && *networkFailures >= settings.maxNetworkFailures {
				return res, err
			}

			wait = backOffWait(settings.base, settings.cap, i, settings.rnd)
		default:
			// no retry needed
			return res, err
		}

		sleepErr := clock.Sleep(ctx, wait)
		if errors.Is(sleepErr, context.Canceled) {
			return res, &clierr.Error{Code: clierr.Cancelled, Message: "retry wait operation was cancelled", Cause: sleepErr}
		}
		if sleepErr != nil {
			return res, sleepErr
		}
	}

	return res, err
}

// backOffWait is a helper that returns a wait time for sync retries
func backOffWait(mainWait, maxWait time.Duration, attempt int, rnd *rand.Rand) time.Duration {
	bound := min(maxWait, mainWait<<(attempt-1))
	wait := time.Duration(rnd.Int64N(int64(bound)))

	return wait
}
