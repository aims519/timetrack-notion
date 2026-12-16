package store

import (
	"context"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
)

// EntriesToSync returns all entry rows that should be synced to Notion.
// When retryBlocked is true then blocked entries are included in the result and will be processed
// by the sync run as such
func (s *Store) EntriesToSync(ctx context.Context, contextID string, retryBlocked bool) ([]Entry, error) {
	rows, err := s.connectionPool.QueryContext(ctx, `
		SELECT
		entries.id,
		description,
		start_utc,
		end_utc,
		task_page_id,
		tasks.name,
		entry_page_id,
		sync_state,
		sync_error_code,
		updated_at,
		deleted_at
		FROM entries
		JOIN tasks ON entries.task_page_id = tasks.page_id
			AND tasks.context_id = entries.context_id
		WHERE (
			entries.sync_state IN ('pending', 'failed')
			OR (?2 = 1 AND entries.sync_state = 'blocked')
		)
		AND entries.context_id = ?1
		AND entries.end_utc IS NOT NULL
		ORDER BY entries.start_utc
	`, contextID, retryBlocked)
	if err != nil {
		return nil, &clierr.Error{Code: clierr.DatabaseUnusable, Message: "unable to query entries: " + err.Error(), Cause: err, Details: map[string]any{"path": s.dbPath}}
	}
	defer func() { _ = rows.Close() }()

	var results []Entry
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, err
		}
		results = append(results, e)
	}

	if err := rows.Err(); err != nil {
		return nil, &clierr.Error{Code: clierr.DatabaseUnusable, Message: "unable to query entries", Cause: err, Details: map[string]any{"path": s.dbPath}}
	}

	return results, nil
}

// SyncAttempt sets the create_attempted_at value of an entry row
func (s *Store) SyncAttempt(ctx context.Context, entryID string, attemptedAtUTC time.Time) error {
	res, err := s.connectionPool.ExecContext(ctx, `
		UPDATE entries
		SET create_attempted_at = ?2
		WHERE id = ?1
	`, entryID, ToDBString(attemptedAtUTC))
	if err != nil {
		return &clierr.Error{Code: clierr.Internal, Message: "error updating entries row", Cause: err}
	}
	if count, _ := res.RowsAffected(); count != 1 {
		return &clierr.Error{Code: clierr.Usage, Message: "no matching entry found for given ID", Details: map[string]any{"id": entryID}}
	}

	return nil
}

// CompleteSync updates an entry row's sync status following an attempt
func (s *Store) CompleteSync(ctx context.Context, entryID, syncState string, syncError, syncErrorCode, entryPageID *string, lastUpdatedAt time.Time, syncedAt *time.Time) (bool, error) {
	var syncedAtFormatted *string
	if syncedAt != nil {
		syncedAtStr := ToDBString(*syncedAt)
		syncedAtFormatted = &syncedAtStr
	}
	res, err := s.connectionPool.ExecContext(ctx, `
		UPDATE entries
		SET entry_page_id = COALESCE(?1, entry_page_id),
		sync_state = ?2,
		sync_error = ?3,
		sync_error_code = ?4,
		synced_at = ?5
		WHERE id = ?7
		AND (updated_at = ?6) -- entries updated since the sync read it should remain pending
	`, entryPageID, syncState, syncError, syncErrorCode, syncedAtFormatted, ToDBString(lastUpdatedAt), entryID)
	if err != nil {
		return false, &clierr.Error{Code: clierr.Internal, Message: "error updating entries row", Cause: err}
	}
	if count, _ := res.RowsAffected(); count != 1 {
		return false, nil
	}

	return true, nil
}

// ListEntryArgs encapsulates filters and options that can be set when querying a list of time entries
type ListEntryArgs struct {
	StartUTC   time.Time
	EndUTC     *time.Time
	Unattached bool
	Unsynced   bool
	Limit      int
	Wide       bool
}

// ListEntries returns a list of local time entries filtered by their start time
func (s *Store) ListEntries(ctx context.Context, contextID string, args ListEntryArgs) (entries []Entry, truncated bool, err error) {
	var queryLimit int
	if args.Limit == NoLimit {
		queryLimit = -1
	} else {
		queryLimit = args.Limit + 1
	}

	startUTCStr := ToDBString(args.StartUTC)
	var endUTCStr *string
	if args.EndUTC != nil {
		endTime := ToDBString(*args.EndUTC)
		endUTCStr = &endTime
	}
	rows, err := s.connectionPool.QueryContext(ctx, `
		SELECT
		entries.id,
		description,
		start_utc,
		end_utc,
		task_page_id,
		tasks.name,
		entry_page_id,
		sync_state,
		sync_error_code,
		updated_at,
		deleted_at
		FROM entries
		LEFT JOIN tasks ON entries.task_page_id = tasks.page_id
			AND tasks.context_id = entries.context_id
		WHERE entries.start_utc >= ?2
		AND (?6 IS NULL OR entries.start_utc <= ?6)
		AND entries.context_id = ?1
		AND entries.deleted_at IS NULL
		AND (?3 = 0 OR entries.task_page_id IS NULL)
		AND (?4 = 0 OR entries.sync_state <> 'synced')
		ORDER BY entries.start_utc
		LIMIT ?5
	`, contextID, startUTCStr, args.Unattached, args.Unsynced, queryLimit, endUTCStr)
	if err != nil {
		return nil, false, &clierr.Error{Code: clierr.DatabaseUnusable, Message: "unable to query entries: " + err.Error(), Cause: err, Details: map[string]any{"path": s.dbPath}}
	}
	defer func() { _ = rows.Close() }()

	var results []Entry
	for rows.Next() {
		if args.Limit != NoLimit && len(results) == args.Limit {
			truncated = true // more rows exist but omitted
			break
		}

		e, err := scanEntry(rows)
		if err != nil {
			return nil, truncated, err
		}
		results = append(results, e)
	}

	if err := rows.Err(); err != nil {
		return nil, truncated, &clierr.Error{Code: clierr.DatabaseUnusable, Message: "unable to query entries", Cause: err, Details: map[string]any{"path": s.dbPath}}
	}

	return results, truncated, nil
}
