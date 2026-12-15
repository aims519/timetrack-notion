package sync

import (
	"context"
	"errors"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/notion"
	"github.com/aims519/timetrack-notion/internal/store"
	"github.com/gofrs/flock"
)

// clock is an interface to allow testability of code that requires
// the current time
type clock interface {
	NowUTC() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// notionEntryManager is an interface that allows for testability of sync package functions
// without requiring a real Notion client
type notionEntryManager interface {
	GetDataSource(ctx context.Context, dataSourceID string) (notion.DataSource, error)
	EntryPage(ctx context.Context, pageID, dataSourceID string) (notion.Page, error)
	FindEntryPage(ctx context.Context, entriesDataSourceID, localIDKey, localIDValue string) (notion.Page, bool, error)
	CreateEntryPage(ctx context.Context, dataSourceID, title, description, localID, taskPageID string, start, end time.Time) (notion.Page, error)
	UpdateEntryPage(ctx context.Context, pageID, dataSourceID, title, description, localID, taskPageID string, start, end time.Time) (notion.Page, error)
	RestoreEntryPage(ctx context.Context, pageID, dataSourceID, title, description, localID, taskPageID string, start, end time.Time) (notion.Page, error)
	TrashEntryPage(ctx context.Context, pageID, dataSourceID string) (notion.Page, error)
}

// Run executes all pending sync operations from the database. Will fail with sync_busy
// if another process holds the lock
func Run(ctx context.Context, s *store.Store, m notionEntryManager, clock clock, lockPath string, retrySettings RetrySettings, runSettings RunSettings) ([]Result, error) {
	fileLock := flock.New(lockPath)

	success, err := fileLock.TryLock()
	if err != nil {
		return nil, &clierr.Error{Code: clierr.Internal, Message: "unable to acquire sync lock", Cause: err, Details: map[string]any{"lock_path": lockPath}}
	}
	if !success {
		return nil, &clierr.Error{Code: clierr.SyncBusy, Message: "another sync operation is in progress"}
	}

	defer func() { _ = fileLock.Unlock() }()
	attemptedAtUTC := clock.NowUTC()

	// Fetch pending entries from Notion
	notionContext, err := s.NotionContext(ctx, store.DefaultContextID)
	if err != nil {
		return nil, err
	}
	if notionContext.EntriesDataSourceID == nil {
		return nil, &clierr.Error{Code: clierr.NotInitialised, Message: "Notion context not fully initialised, run 'tt init'"}
	}

	pending, err := s.EntriesToSync(ctx, store.DefaultContextID, runSettings.RetryBlocked)
	if err != nil {
		return nil, err
	}
	if len(pending) == 0 {
		return nil, nil
	}

	// track consecutive network failures, abort the run if threshold is met
	networkErrorCount := 0

	// Check data source exists, abort if not (after retries)
	// Abort on first network failure in this case
	firstRequestSettings := retrySettings
	firstRequestSettings.maxNetworkFailures = 1
	_, err = withRetry(ctx, clock, firstRequestSettings, &networkErrorCount, func() (any, error) {
		return nil, checkDataSource(ctx, m, *notionContext.EntriesDataSourceID)
	})
	if err != nil {
		return nil, err
	}

	// Process each pending entry. ctxNoCancel where requests need to be allowed to complete
	ctxNoCancel := context.WithoutCancel(ctx)
	results := []Result{}
	for _, p := range pending {
		// cancellation takes effect here, between entries
		if err := ctx.Err(); errors.Is(err, context.Canceled) {
			return results, cancelled(err)
		}

		// set create_attempted_at, outside of retry logic
		err := s.SyncAttempt(ctxNoCancel, p.ID, attemptedAtUTC)
		if err != nil {
			return results, err
		}

		result, err := withRetry(ctx, clock, retrySettings, &networkErrorCount, func() (Result, error) {
			return syncPendingEntry(ctxNoCancel, *notionContext.EntriesDataSourceID, p, m, clock)
		})
		if err != nil && networkErrorCount >= retrySettings.maxNetworkFailures {
			return results, err
		}
		if err != nil {
			result, err = handleSyncError(p, err)
		}

		if err != nil {
			return results, err
		}

		// reset network failure counter following success
		networkErrorCount = 0

		// update db entry with synced_at, sync_error, sync_state
		var syncErrorCode *string
		if result.SyncErrorCode != nil {
			code := string(*result.SyncErrorCode)
			syncErrorCode = &code
		}
		updated, err := s.CompleteSync(ctxNoCancel, p.ID, string(result.Status), result.SyncError, syncErrorCode, result.EntryPageID, p.UpdatedAt, result.SyncedAt)
		if err != nil {
			return results, err
		}

		// record outcome only if state update written
		if updated {
			results = append(results, result)
		}
	}

	// covers cancellation sent during successful processing of last pending entry
	if err := ctx.Err(); errors.Is(err, context.Canceled) {
		return results, cancelled(err)
	}

	return results, nil
}

// cancelled is a helper that returns a cancelled error since it's needed in several places
func cancelled(err error) error {
	return &clierr.Error{Code: clierr.Cancelled, Message: "sync run cancelled", Cause: err}
}
