package store

import (
	"context"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/google/uuid"
)

// EditEntry updates an existing entry in the store with the values of the provided entry.
// The updatedAtLock time is to prevent entries being edited that have been changed since the entry was retrieved from the store
func (s *Store) EditEntry(ctx context.Context, contextID string, entry Entry, updatedAtLock time.Time) (Entry, error) {
	tx, err := s.connectionPool.BeginTx(ctx, nil)
	if err != nil {
		return Entry{}, &clierr.Error{Code: clierr.DatabaseUnusable, Message: "can't begin transaction", Cause: err, Details: map[string]any{"path": s.dbPath}}
	}
	defer func() { _ = tx.Rollback() }()

	startUTCStr := ToDBString(entry.StartUTC)
	var endUTCStr *string
	if entry.EndUTC != nil {
		timeStr := ToDBString(*entry.EndUTC)
		endUTCStr = &timeStr
	}

	updatedAtStr := ToDBString(entry.UpdatedAt)
	updatedAtLockStr := ToDBString(updatedAtLock)

	result, err := tx.ExecContext(ctx, `
	UPDATE entries
	SET description = ?3,
	start_utc = ?4,
	end_utc = ?5,
	updated_at = ?7,
	sync_state = 'pending',
	sync_error = NULL,
	sync_error_code = NULL,
	task_page_id = ?8
	WHERE entries.context_id = ?1
	AND id = ?2
	AND entries.updated_at = ?6;
	`, contextID, entry.ID, entry.Description, startUTCStr, endUTCStr, updatedAtLockStr, updatedAtStr, entry.TaskPageID)
	if err != nil {
		return Entry{}, &clierr.Error{Code: clierr.Internal, Message: "error editing entry", Cause: err}
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return Entry{}, &clierr.Error{Code: clierr.Internal, Message: "error editing entry", Cause: err}
	}

	if rows != 1 {
		return Entry{}, &clierr.Error{Code: clierr.EntryChanged, Message: "entry not found or has been updated since triggering the edit"}
	}

	entryUUID, err := uuid.Parse(entry.ID)
	if err != nil {
		return Entry{}, err
	}

	updatedEntry, err := scanEntryRow(ctx, tx, entryUUID)
	if err != nil {
		return Entry{}, err
	}

	err = tx.Commit()
	if err != nil {
		return Entry{}, &clierr.Error{Code: clierr.Internal, Message: "error committing transaction", Cause: err}
	}

	return updatedEntry, nil
}
