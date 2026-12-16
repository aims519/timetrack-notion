package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
)

const syncTaskID = "5555555555555555555555555e123456"

// syncAttemptedAt is when the sync under test began. Seeded entries are last updated before it
var syncAttemptedAt = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

// syncStoredEntry holds the columns sync writes, read straight from the entries table
type syncStoredEntry struct {
	entryPageID       sql.NullString
	createAttemptedAt sql.NullString
	syncState         string
	syncError         sql.NullString
	syncErrorCode     sql.NullString
	syncedAt          sql.NullString
}

func readSyncStoredEntry(t *testing.T, st *Store, id string) syncStoredEntry {
	t.Helper()

	var e syncStoredEntry
	err := st.connectionPool.QueryRowContext(t.Context(), `
		SELECT entry_page_id, create_attempted_at, sync_state, sync_error, sync_error_code, synced_at
		FROM entries WHERE id = ?`, id).
		Scan(&e.entryPageID, &e.createAttemptedAt, &e.syncState, &e.syncError, &e.syncErrorCode, &e.syncedAt)
	if err != nil {
		t.Fatalf("read entry %q failed: %v", id, err)
	}

	return e
}

// setEntryPageID stores a page ID for an entry, as an earlier successful sync would have
func setEntryPageID(t *testing.T, st *Store, id, pageID string) {
	t.Helper()

	_, err := st.connectionPool.ExecContext(t.Context(), `UPDATE entries SET entry_page_id = ? WHERE id = ?`, pageID, id)
	if err != nil {
		t.Fatalf("set entry_page_id on %q failed: %v", id, err)
	}
}

// openSyncTestStore opens a store with one cached task, ready for entries attached to it
func openSyncTestStore(t *testing.T) *Store {
	t.Helper()

	st := openTestStore(t, filepath.Join(t.TempDir(), "test.db"))
	insertListTasks(t, st, []listTask{{pageID: syncTaskID, name: "Write tests"}})

	return st
}

func TestEntriesToSync_Selection(t *testing.T) {
	const (
		start = "2026-11-10T09:00:00.000000000Z"
		end   = "2026-11-10T10:00:00.000000000Z"
	)

	tests := []struct {
		name         string
		entry        attachEntry
		retryBlocked bool
		want         bool
	}{
		{name: "pending_stopped_attached", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "pending"}, want: true},
		{name: "failed_retried", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "failed"}, want: true},
		{name: "synced_skipped", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "synced"}, want: false},
		{name: "blocked_skipped", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "blocked"}, want: false},
		{name: "running_waits", entry: attachEntry{start: start, taskID: syncTaskID, syncState: "pending"}, want: false},
		{name: "unattached_waits", entry: attachEntry{start: start, end: end, syncState: "pending"}, want: false},

		// --retry-blocked adds blocked entries and changes nothing else (§6.3)
		{name: "retry_blocked_included", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "blocked"}, retryBlocked: true, want: true},
		{name: "retry_blocked_pending_included", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "pending"}, retryBlocked: true, want: true},
		{name: "retry_blocked_failed_included", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "failed"}, retryBlocked: true, want: true},
		{name: "retry_blocked_synced_skipped", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "synced"}, retryBlocked: true, want: false},
		{name: "retry_blocked_running_waits", entry: attachEntry{start: start, taskID: syncTaskID, syncState: "blocked"}, retryBlocked: true, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := openSyncTestStore(t)
			tc.entry.id = entryA1
			insertAttachEntries(t, st, []attachEntry{tc.entry})

			got, err := st.EntriesToSync(t.Context(), testContextID, tc.retryBlocked)
			if err != nil {
				t.Fatalf("EntriesToSync() error = %v, want nil", err)
			}

			ids := make([]string, 0, len(got))
			for _, e := range got {
				ids = append(ids, e.ID)
			}
			if found := slices.Contains(ids, entryA1); found != tc.want {
				t.Errorf("EntriesToSync() ids = %v, contains %q = %v, want %v", ids, entryA1, found, tc.want)
			}
		})
	}
}

// With --retry-blocked, blocked entries are synced in start order with the rest
func TestEntriesToSync_RetryBlocked_StartOrder(t *testing.T) {
	st := openSyncTestStore(t)
	insertAttachEntries(t, st, []attachEntry{
		{id: entryA1, start: "2026-11-10T11:00:00.000000000Z", end: "2026-11-10T12:00:00.000000000Z", taskID: syncTaskID, syncState: "pending"},
		{id: entryA2, start: "2026-11-10T09:00:00.000000000Z", end: "2026-11-10T10:00:00.000000000Z", taskID: syncTaskID, syncState: "blocked"},
		{id: entryB, start: "2026-11-10T10:00:00.000000000Z", end: "2026-11-10T10:30:00.000000000Z", taskID: syncTaskID, syncState: "failed"},
	})

	got, err := st.EntriesToSync(t.Context(), testContextID, true)
	if err != nil {
		t.Fatalf("EntriesToSync() error = %v, want nil", err)
	}

	ids := make([]string, 0, len(got))
	for _, e := range got {
		ids = append(ids, e.ID)
	}
	if want := []string{entryA2, entryB, entryA1}; !slices.Equal(ids, want) {
		t.Errorf("EntriesToSync() ids = %v, want %v", ids, want)
	}
}

func TestEntriesToSync_Fields(t *testing.T) {
	st := openSyncTestStore(t)
	insertAttachEntries(t, st, []attachEntry{{
		id:          entryA1,
		start:       "2026-11-10T09:00:00.000000000Z",
		end:         "2026-11-10T10:30:00.000000000Z",
		description: "pairing on sync",
		taskID:      syncTaskID,
	}})
	setEntryPageID(t, st, entryA1, "page-1")

	got, err := st.EntriesToSync(t.Context(), testContextID, false)
	if err != nil {
		t.Fatalf("EntriesToSync() error = %v, want nil", err)
	}
	if len(got) != 1 {
		t.Fatalf("EntriesToSync() returned %d entries, want 1", len(got))
	}
	e := got[0]

	wantStart := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2026, 11, 10, 10, 30, 0, 0, time.UTC)

	if e.ID != entryA1 {
		t.Errorf("ID = %q, want %q", e.ID, entryA1)
	}
	if e.Description == nil || *e.Description != "pairing on sync" {
		t.Errorf("Description = %v, want %q", e.Description, "pairing on sync")
	}
	if !e.StartUTC.Equal(wantStart) {
		t.Errorf("StartUTC = %v, want %v", e.StartUTC, wantStart)
	}
	if e.EndUTC == nil || !e.EndUTC.Equal(wantEnd) {
		t.Errorf("EndUTC = %v, want %v", e.EndUTC, wantEnd)
	}
	if e.TaskPageID == nil || *e.TaskPageID != syncTaskID {
		t.Errorf("TaskPageID = %v, want %q", e.TaskPageID, syncTaskID)
	}
	if e.TaskName == nil || *e.TaskName != "Write tests" {
		t.Errorf("TaskName = %v, want %q", e.TaskName, "Write tests")
	}
	if e.EntryPageID == nil || *e.EntryPageID != "page-1" {
		t.Errorf("EntryPageID = %v, want %q", e.EntryPageID, "page-1")
	}
	if e.SyncState != "pending" {
		t.Errorf("SyncState = %q, want %q", e.SyncState, "pending")
	}
}

// Only the named context's entries are returned, each once, even when another context caches a
// task with the same page ID
func TestEntriesToSync_OtherContext(t *testing.T) {
	st := openSyncTestStore(t)
	insertOtherContext(t, st)
	insertListTasks(t, st, []listTask{{contextID: otherContextID, pageID: syncTaskID, name: "Write tests elsewhere"}})
	insertAttachEntries(t, st, []attachEntry{
		{id: entryA1, start: "2026-11-10T09:00:00.000000000Z", end: "2026-11-10T10:00:00.000000000Z", taskID: syncTaskID},
	})
	_, err := st.connectionPool.ExecContext(t.Context(), `
		INSERT INTO entries (id, context_id, start_utc, end_utc, task_page_id, sync_state, updated_at)
		VALUES (?, ?, ?, ?, ?, 'pending', ?)`,
		entryB, otherContextID, "2026-11-10T11:00:00.000000000Z", "2026-11-10T12:00:00.000000000Z", syncTaskID, "2026-11-10T12:00:00.000000000Z")
	if err != nil {
		t.Fatalf("insert entry in other context failed: %v", err)
	}

	got, err := st.EntriesToSync(t.Context(), testContextID, false)
	if err != nil {
		t.Fatalf("EntriesToSync() error = %v, want nil", err)
	}

	if len(got) != 1 || got[0].ID != entryA1 {
		ids := make([]string, 0, len(got))
		for _, e := range got {
			ids = append(ids, e.ID)
		}
		t.Fatalf("EntriesToSync() ids = %v, want [%s]", ids, entryA1)
	}
	if got[0].TaskName == nil || *got[0].TaskName != "Write tests" {
		t.Errorf("TaskName = %v, want the task from the entry's own context", got[0].TaskName)
	}
}

func TestEntriesToSync_NoneReturnsEmpty(t *testing.T) {
	st := openSyncTestStore(t)

	got, err := st.EntriesToSync(t.Context(), testContextID, false)
	if err != nil {
		t.Fatalf("EntriesToSync() error = %v, want nil", err)
	}
	if len(got) != 0 {
		t.Errorf("EntriesToSync() = %v, want none", got)
	}
}

func TestSyncAttempt_SetsCreateAttemptedAt(t *testing.T) {
	st := openSyncTestStore(t)
	insertAttachEntries(t, st, []attachEntry{
		{id: entryA1, start: "2026-11-10T09:00:00.000000000Z", end: "2026-11-10T10:00:00.000000000Z", taskID: syncTaskID},
		{id: entryB, start: "2026-11-10T11:00:00.000000000Z", end: "2026-11-10T11:30:00.000000000Z", taskID: syncTaskID},
	})

	if err := st.SyncAttempt(t.Context(), entryA1, syncAttemptedAt); err != nil {
		t.Fatalf("SyncAttempt() error = %v, want nil", err)
	}

	got := readSyncStoredEntry(t, st, entryA1)
	if want := ToDBString(syncAttemptedAt); got.createAttemptedAt.String != want {
		t.Errorf("create_attempted_at = %v, want %q", got.createAttemptedAt, want)
	}

	// Only the named entry is touched
	if other := readSyncStoredEntry(t, st, entryB); other.createAttemptedAt.Valid {
		t.Errorf("other entry create_attempted_at = %q, want null", other.createAttemptedAt.String)
	}
}

func TestSyncAttempt_UnknownEntry(t *testing.T) {
	st := openSyncTestStore(t)

	err := st.SyncAttempt(t.Context(), entryA1, syncAttemptedAt)

	var cliErr *clierr.Error
	if !errors.As(err, &cliErr) {
		t.Fatalf("SyncAttempt() error = %v, want *clierr.Error", err)
	}
	if cliErr.Code != clierr.Usage {
		t.Errorf("error code = %q, want %q", cliErr.Code, clierr.Usage)
	}
}

func TestCompleteSync(t *testing.T) {
	syncedAt := syncAttemptedAt.Add(2 * time.Second)

	// updated_at as the sync read it. Every case but the edited one stores this too
	const readUpdatedAt = "2026-11-10T10:00:00.000000000Z"

	tests := []struct {
		name            string
		storedPageID    *string // entry_page_id before the sync
		storedUpdatedAt string  // updated_at when the result is written, if not readUpdatedAt
		storedSyncError *string // sync_error and sync_error_code before the sync, as an earlier run left them
		storedSyncCode  *string
		state           string
		syncError       *string
		syncErrorCode   *string
		pageID          *string
		syncedAt        *time.Time
		wantApplied     bool
		wantState       string
		wantPageID      *string
		wantSyncError   *string
		wantSyncCode    *string
		wantSyncedAt    *time.Time
	}{
		{
			name:        "synced_records_page",
			state:       "synced",
			pageID:      ptr("page-1"),
			syncedAt:    &syncedAt,
			wantApplied: true,
			wantState:   "synced",
			wantPageID:  ptr("page-1"),
			// sync_error is cleared on success
			wantSyncedAt: &syncedAt,
		},
		{
			name:          "failed_records_error",
			state:         "failed",
			syncError:     ptr("server error"),
			syncErrorCode: ptr("server_error"),
			wantApplied:   true,
			wantState:     "failed",
			wantSyncError: ptr("server error"),
			wantSyncCode:  ptr("server_error"),
		},
		{
			name:          "blocked_records_error",
			state:         "blocked",
			syncError:     ptr("rejected request by Notion"),
			syncErrorCode: ptr("bad_request"),
			wantApplied:   true,
			wantState:     "blocked",
			wantSyncError: ptr("rejected request by Notion"),
			wantSyncCode:  ptr("bad_request"),
		},
		{
			// The code --retry-blocked looks for to restore the row rather than retry (§6.3)
			name:          "blocked_records_row_missing",
			storedPageID:  ptr("page-1"),
			state:         "blocked",
			syncError:     ptr("entry page trashed in Notion"),
			syncErrorCode: ptr("row_missing"),
			wantApplied:   true,
			wantState:     "blocked",
			wantPageID:    ptr("page-1"),
			wantSyncError: ptr("entry page trashed in Notion"),
			wantSyncCode:  ptr("row_missing"),
		},
		{
			// A sync after an entry was blocked, as once it's re-attached, clears the old error and
			// its code, so a synced entry never carries a stale one
			name:            "synced_clears_stored_error",
			storedSyncError: ptr("task not found in Notion"),
			storedSyncCode:  ptr("task_not_found"),
			state:           "synced",
			pageID:          ptr("page-1"),
			syncedAt:        &syncedAt,
			wantApplied:     true,
			wantState:       "synced",
			wantPageID:      ptr("page-1"),
			wantSyncedAt:    &syncedAt,
		},
		{
			// A later error replaces both the message and the code
			name:            "blocked_replaces_stored_error",
			storedSyncError: ptr("server error"),
			storedSyncCode:  ptr("server_error"),
			state:           "blocked",
			syncError:       ptr("task not found in Notion"),
			syncErrorCode:   ptr("task_not_found"),
			wantApplied:     true,
			wantState:       "blocked",
			wantSyncError:   ptr("task not found in Notion"),
			wantSyncCode:    ptr("task_not_found"),
		},
		{
			// A failed update must not lose the page an earlier sync created (§4, §6.3)
			name:          "failed_keeps_stored_page",
			storedPageID:  ptr("page-1"),
			state:         "failed",
			syncError:     ptr("server error"),
			syncErrorCode: ptr("server_error"),
			wantApplied:   true,
			wantState:     "failed",
			wantPageID:    ptr("page-1"),
			wantSyncError: ptr("server error"),
			wantSyncCode:  ptr("server_error"),
		},
		{
			// A row gone for good is created again, and the new page replaces the old one (§6.3)
			name:         "synced_replaces_stored_page",
			storedPageID: ptr("page-old"),
			state:        "synced",
			pageID:       ptr("page-new"),
			syncedAt:     &syncedAt,
			wantApplied:  true,
			wantState:    "synced",
			wantPageID:   ptr("page-new"),
			wantSyncedAt: &syncedAt,
		},
		{
			// Edited after the sync read it, so nothing is written and it stays pending for the
			// next run (§6.3)
			name:            "edited_after_read_stays_pending",
			storedUpdatedAt: "2026-11-10T10:00:00.000000001Z",
			state:           "synced",
			pageID:          ptr("page-1"),
			syncedAt:        &syncedAt,
			wantApplied:     false,
			wantState:       "pending",
		},
		{
			// Only an unchanged updated_at counts, so an edit stamped earlier than the read, as
			// after the clock steps back, still leaves the entry pending
			name:            "edited_with_earlier_clock_stays_pending",
			storedUpdatedAt: "2026-11-10T09:59:00.000000000Z",
			state:           "synced",
			pageID:          ptr("page-1"),
			syncedAt:        &syncedAt,
			wantApplied:     false,
			wantState:       "pending",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := openSyncTestStore(t)
			insertAttachEntries(t, st, []attachEntry{
				{id: entryA1, start: "2026-11-10T09:00:00.000000000Z", end: "2026-11-10T10:00:00.000000000Z", taskID: syncTaskID},
			})
			storedUpdatedAt := tc.storedUpdatedAt
			if storedUpdatedAt == "" {
				storedUpdatedAt = readUpdatedAt
			}
			_, err := st.connectionPool.ExecContext(t.Context(), `UPDATE entries SET updated_at = ?, entry_page_id = ?, sync_error = ?, sync_error_code = ? WHERE id = ?`,
				storedUpdatedAt, tc.storedPageID, tc.storedSyncError, tc.storedSyncCode, entryA1)
			if err != nil {
				t.Fatalf("seed entry failed: %v", err)
			}

			lastUpdatedAt, err := FromDBString(readUpdatedAt)
			if err != nil {
				t.Fatalf("FromDBString(%q): %v", readUpdatedAt, err)
			}

			applied, err := st.CompleteSync(t.Context(), entryA1, tc.state, tc.syncError, tc.syncErrorCode, tc.pageID, lastUpdatedAt, tc.syncedAt)
			if err != nil {
				t.Fatalf("CompleteSync() error = %v, want nil", err)
			}
			if applied != tc.wantApplied {
				t.Errorf("CompleteSync() applied = %v, want %v", applied, tc.wantApplied)
			}

			got := readSyncStoredEntry(t, st, entryA1)
			if got.syncState != tc.wantState {
				t.Errorf("sync_state = %q, want %q", got.syncState, tc.wantState)
			}
			checkNullString(t, "entry_page_id", got.entryPageID, tc.wantPageID)
			checkNullString(t, "sync_error", got.syncError, tc.wantSyncError)
			checkNullString(t, "sync_error_code", got.syncErrorCode, tc.wantSyncCode)

			var wantSyncedAt *string
			if tc.wantSyncedAt != nil {
				wantSyncedAt = ptr(ToDBString(*tc.wantSyncedAt))
			}
			checkNullString(t, "synced_at", got.syncedAt, wantSyncedAt)
		})
	}
}

func TestCompleteSync_UnknownEntry(t *testing.T) {
	st := openSyncTestStore(t)

	applied, err := st.CompleteSync(t.Context(), entryA1, "synced", nil, nil, ptr("page-1"), syncAttemptedAt, &syncAttemptedAt)
	if err != nil {
		t.Fatalf("CompleteSync() error = %v, want nil", err)
	}
	if applied {
		t.Errorf("CompleteSync() applied = true, want false")
	}
}

// checkNullString fails the test unless got holds want, a nil want meaning NULL
func checkNullString(t *testing.T, column string, got sql.NullString, want *string) {
	t.Helper()

	switch {
	case want == nil && got.Valid:
		t.Errorf("%s = %q, want null", column, got.String)
	case want != nil && !got.Valid:
		t.Errorf("%s = null, want %q", column, *want)
	case want != nil && got.String != *want:
		t.Errorf("%s = %q, want %q", column, got.String, *want)
	}
}

// listStart is the start time the ListEntries tests list from
var listStart = time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)

func TestListEntries_Selection(t *testing.T) {
	const (
		start   = "2026-11-10T09:00:00.000000000Z"
		end     = "2026-11-10T10:00:00.000000000Z"
		deleted = "2026-11-10T11:00:00.000000000Z"
	)

	tests := []struct {
		name  string
		entry attachEntry
		want  bool
	}{
		{name: "attached", entry: attachEntry{start: start, end: end, taskID: syncTaskID}, want: true},
		{name: "unattached", entry: attachEntry{start: start, end: end}, want: true},
		{name: "task_not_cached", entry: attachEntry{start: start, end: end, taskID: "not-in-the-cache"}, want: true},
		{name: "running_attached", entry: attachEntry{start: start, taskID: syncTaskID}, want: true},
		{name: "running_unattached", entry: attachEntry{start: start}, want: true},
		{name: "synced", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "synced"}, want: true},
		{name: "blocked", entry: attachEntry{start: start, end: end, taskID: syncTaskID, syncState: "blocked"}, want: true},
		{name: "deleted", entry: attachEntry{start: start, end: end, taskID: syncTaskID, deletedAt: deleted}, want: false},
		{name: "deleted_unattached", entry: attachEntry{start: start, end: end, deletedAt: deleted}, want: false},

		// An entry belongs to the day it started, whenever it ended (§3.2)
		{name: "starts_on_boundary", entry: attachEntry{start: "2026-11-10T00:00:00.000000000Z", end: end}, want: true},
		{name: "starts_just_before", entry: attachEntry{start: "2026-11-09T23:59:59.999000000Z", end: end}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := openSyncTestStore(t)
			tc.entry.id = entryA1
			insertAttachEntries(t, st, []attachEntry{tc.entry})

			got, _, err := st.ListEntries(t.Context(), testContextID, ListEntryArgs{StartUTC: listStart})
			if err != nil {
				t.Fatalf("ListEntries() error = %v, want nil", err)
			}

			var want []string
			if tc.want {
				want = []string{entryA1}
			}
			if ids := entryIDs(got); !slices.Equal(ids, want) {
				t.Errorf("ListEntries() ids = %v, want %v", ids, want)
			}
		})
	}
}

// --unattached and --unsynced each narrow the list to only those entries, and together list the
// entries that are both (§3.2)
func TestListEntries_Filters(t *testing.T) {
	st := openSyncTestStore(t)
	insertAttachEntries(t, st, []attachEntry{
		{id: "synced", start: "2026-11-10T09:00:00.000000000Z", end: "2026-11-10T09:30:00.000000000Z", taskID: syncTaskID, syncState: "synced"},
		{id: "pending", start: "2026-11-10T10:00:00.000000000Z", end: "2026-11-10T10:30:00.000000000Z", taskID: syncTaskID, syncState: "pending"},
		{id: "failed", start: "2026-11-10T11:00:00.000000000Z", end: "2026-11-10T11:30:00.000000000Z", taskID: syncTaskID, syncState: "failed"},
		{id: "blocked", start: "2026-11-10T12:00:00.000000000Z", end: "2026-11-10T12:30:00.000000000Z", taskID: syncTaskID, syncState: "blocked"},
		// Its task has left the cache, so it has no task name but is still attached
		{id: "task_gone", start: "2026-11-10T13:00:00.000000000Z", end: "2026-11-10T13:30:00.000000000Z", taskID: "not-in-the-cache", syncState: "synced"},
		{id: "unattached", start: "2026-11-10T14:00:00.000000000Z", end: "2026-11-10T14:30:00.000000000Z"},
		{id: "running", start: "2026-11-10T15:00:00.000000000Z"},

		// Both match the filters, but a filter must not bring back what the plain list leaves out
		{id: "deleted", start: "2026-11-10T08:00:00.000000000Z", end: "2026-11-10T08:30:00.000000000Z", deletedAt: "2026-11-10T16:00:00.000000000Z"},
		{id: "day_before", start: "2026-11-09T09:00:00.000000000Z", end: "2026-11-09T09:30:00.000000000Z"},
	})

	tests := []struct {
		name string
		args ListEntryArgs
		want []string
	}{
		{name: "no_filters", want: []string{"synced", "pending", "failed", "blocked", "task_gone", "unattached", "running"}},
		{name: "unattached", args: ListEntryArgs{Unattached: true}, want: []string{"unattached", "running"}},
		{name: "unsynced", args: ListEntryArgs{Unsynced: true}, want: []string{"pending", "failed", "blocked", "unattached", "running"}},
		{name: "both", args: ListEntryArgs{Unattached: true, Unsynced: true}, want: []string{"unattached", "running"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.args.StartUTC = listStart

			got, _, err := st.ListEntries(t.Context(), testContextID, tc.args)
			if err != nil {
				t.Fatalf("ListEntries() error = %v, want nil", err)
			}

			if ids := entryIDs(got); !slices.Equal(ids, tc.want) {
				t.Errorf("ListEntries() ids = %v, want %v", ids, tc.want)
			}
		})
	}
}

// The limit keeps the earliest entries, and truncated says whether any more matched (§8)
func TestListEntries_Limit(t *testing.T) {
	st := openSyncTestStore(t)
	insertAttachEntries(t, st, []attachEntry{
		{id: "third", start: "2026-11-10T11:00:00.000000000Z", end: "2026-11-10T11:30:00.000000000Z", taskID: syncTaskID, syncState: "pending"},
		{id: "first", start: "2026-11-10T09:00:00.000000000Z", end: "2026-11-10T09:30:00.000000000Z", taskID: syncTaskID, syncState: "synced"},
		{id: "second", start: "2026-11-10T10:00:00.000000000Z", end: "2026-11-10T10:30:00.000000000Z"},

		// Never listed, so these must not use up the limit or count as truncated
		{id: "deleted", start: "2026-11-10T08:00:00.000000000Z", end: "2026-11-10T08:30:00.000000000Z", deletedAt: "2026-11-10T16:00:00.000000000Z"},
		{id: "day_before", start: "2026-11-09T09:00:00.000000000Z", end: "2026-11-09T09:30:00.000000000Z"},
	})

	tests := []struct {
		name          string
		args          ListEntryArgs
		want          []string
		wantTruncated bool
	}{
		{"no_limit", ListEntryArgs{Limit: NoLimit}, []string{"first", "second", "third"}, false},
		{"one", ListEntryArgs{Limit: 1}, []string{"first"}, true},
		{"one_fewer_than_matching", ListEntryArgs{Limit: 2}, []string{"first", "second"}, true},
		{"same_as_matching", ListEntryArgs{Limit: 3}, []string{"first", "second", "third"}, false},
		{"more_than_matching", ListEntryArgs{Limit: 50}, []string{"first", "second", "third"}, false},

		// With a filter, only the entries it matches count towards the limit
		{"unsynced_truncated", ListEntryArgs{Unsynced: true, Limit: 1}, []string{"second"}, true},
		{"unsynced_same_as_matching", ListEntryArgs{Unsynced: true, Limit: 2}, []string{"second", "third"}, false},
		{"unattached_same_as_matching", ListEntryArgs{Unattached: true, Limit: 1}, []string{"second"}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.args.StartUTC = listStart

			got, truncated, err := st.ListEntries(t.Context(), testContextID, tc.args)
			if err != nil {
				t.Fatalf("ListEntries() error = %v, want nil", err)
			}

			if ids := entryIDs(got); !slices.Equal(ids, tc.want) {
				t.Errorf("ListEntries() ids = %v, want %v", ids, tc.want)
			}
			if truncated != tc.wantTruncated {
				t.Errorf("ListEntries() truncated = %v, want %v", truncated, tc.wantTruncated)
			}
		})
	}
}

// Both ends of the range are included, and it's when an entry started that counts, not when it
// ended (§3.2)
func TestListEntries_Range(t *testing.T) {
	st := openSyncTestStore(t)
	insertAttachEntries(t, st, []attachEntry{
		{id: "first", start: "2026-11-10T09:00:00.000000000Z", end: "2026-11-10T09:30:00.000000000Z", taskID: syncTaskID, syncState: "synced"},
		// Still going when the second entry starts, and for days after
		{id: "long", start: "2026-11-10T10:00:00.000000000Z", end: "2026-11-13T10:00:00.000000000Z"},
		{id: "second", start: "2026-11-11T09:00:00.000000000Z", end: "2026-11-11T09:30:00.000000000Z", taskID: syncTaskID, syncState: "pending"},
		{id: "running", start: "2026-11-12T09:00:00.000000000Z"},
	})

	secondStart := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)

	tests := []struct {
		name          string
		args          ListEntryArgs
		want          []string
		wantTruncated bool
	}{
		{"no_end", ListEntryArgs{StartUTC: listStart}, []string{"first", "long", "second", "running"}, false},
		{"end_on_a_start", ListEntryArgs{StartUTC: listStart, EndUTC: &secondStart}, []string{"first", "long", "second"}, false},
		{"end_just_before_a_start", ListEntryArgs{StartUTC: listStart, EndUTC: ptr(secondStart.Add(-time.Millisecond))}, []string{"first", "long"}, false},
		{"start_and_end_equal", ListEntryArgs{StartUTC: secondStart, EndUTC: &secondStart}, []string{"second"}, false},
		// The long entry covers this whole range but started before it
		{"nothing_started", ListEntryArgs{StartUTC: secondStart.Add(time.Hour), EndUTC: ptr(secondStart.Add(2 * time.Hour))}, nil, false},
		{"with_filters", ListEntryArgs{StartUTC: listStart, EndUTC: &secondStart, Unsynced: true}, []string{"long", "second"}, false},

		// Entries after the end don't match, so they never make the list truncated
		{"with_limit", ListEntryArgs{StartUTC: listStart, EndUTC: &secondStart, Limit: 3}, []string{"first", "long", "second"}, false},
		{"with_limit_truncated", ListEntryArgs{StartUTC: listStart, EndUTC: &secondStart, Limit: 2}, []string{"first", "long"}, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, truncated, err := st.ListEntries(t.Context(), testContextID, tc.args)
			if err != nil {
				t.Fatalf("ListEntries() error = %v, want nil", err)
			}

			if ids := entryIDs(got); !slices.Equal(ids, tc.want) {
				t.Errorf("ListEntries() ids = %v, want %v", ids, tc.want)
			}
			if truncated != tc.wantTruncated {
				t.Errorf("ListEntries() truncated = %v, want %v", truncated, tc.wantTruncated)
			}
		})
	}
}

// Entries are listed in the order they started, not the order they were added (§8)
func TestListEntries_StartOrder(t *testing.T) {
	st := openSyncTestStore(t)
	insertAttachEntries(t, st, []attachEntry{
		{id: entryA1, start: "2026-11-10T11:00:00.000000000Z"},
		{id: entryB, start: "2026-11-10T09:00:00.000000000Z", end: "2026-11-10T09:30:00.000000000Z", taskID: syncTaskID},
		{id: entryA2, start: "2026-11-10T10:00:00.000000000Z", end: "2026-11-10T10:30:00.000000000Z"},
	})

	got, _, err := st.ListEntries(t.Context(), testContextID, ListEntryArgs{StartUTC: listStart})
	if err != nil {
		t.Fatalf("ListEntries() error = %v, want nil", err)
	}

	if ids, want := entryIDs(got), []string{entryB, entryA2, entryA1}; !slices.Equal(ids, want) {
		t.Errorf("ListEntries() ids = %v, want %v", ids, want)
	}
}

// Only the named context's entries are returned, each once, even when another context caches a
// task with the same page ID
func TestListEntries_OtherContext(t *testing.T) {
	st := openSyncTestStore(t)
	insertOtherContext(t, st)
	insertListTasks(t, st, []listTask{{contextID: otherContextID, pageID: syncTaskID, name: "Write tests elsewhere"}})
	insertAttachEntries(t, st, []attachEntry{
		{id: entryA1, start: "2026-11-10T09:00:00.000000000Z", end: "2026-11-10T10:00:00.000000000Z", taskID: syncTaskID},
	})
	_, err := st.connectionPool.ExecContext(t.Context(), `
		INSERT INTO entries (id, context_id, start_utc, end_utc, task_page_id, sync_state, updated_at)
		VALUES (?, ?, ?, ?, ?, 'pending', ?)`,
		entryB, otherContextID, "2026-11-10T11:00:00.000000000Z", "2026-11-10T12:00:00.000000000Z", syncTaskID, "2026-11-10T12:00:00.000000000Z")
	if err != nil {
		t.Fatalf("insert entry in other context failed: %v", err)
	}

	got, _, err := st.ListEntries(t.Context(), testContextID, ListEntryArgs{StartUTC: listStart})
	if err != nil {
		t.Fatalf("ListEntries() error = %v, want nil", err)
	}

	if ids, want := entryIDs(got), []string{entryA1}; !slices.Equal(ids, want) {
		t.Fatalf("ListEntries() ids = %v, want %v", ids, want)
	}
	if got[0].TaskName == nil || *got[0].TaskName != "Write tests" {
		t.Errorf("TaskName = %v, want the task from the entry's own context", got[0].TaskName)
	}
}

func entryIDs(entries []Entry) []string {
	var ids []string
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	return ids
}
