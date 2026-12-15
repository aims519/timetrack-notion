package sync

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/notion"
	"github.com/aims519/timetrack-notion/internal/store"
)

// A tombstoned entry trashes its page rather than updating it, and one with no page in Notion
// is simply dropped: nothing is created (§6.1). Nothing tombstones an entry in the store yet, so
// deleted_at is set on the entry passed in
func TestSyncPendingEntry_Tombstone(t *testing.T) {
	tests := []struct {
		name         string
		storedPageID string // empty for none
		foundPageID  string // the Local ID lookup's result, empty for none
		wantFinds    int
		wantTrashes  []string
		wantPageID   string // empty for none
	}{
		{name: "not_found", wantFinds: 1},
		{name: "found_by_local_id", foundPageID: "page-found", wantFinds: 1, wantTrashes: []string{"page-found"}, wantPageID: "page-found"},
		// A stored page ID skips the lookup, which can't see trashed rows (§6.2)
		{name: "stored_page_id", storedPageID: "page-1", wantFinds: 0, wantTrashes: []string{"page-1"}, wantPageID: "page-1"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := openSyncStore(t, true)
			e := seedStoppedEntry(t, st, nil, testStart, testEnd)
			deletedAt := testEnd.Add(time.Hour)
			e.DeletedAt = &deletedAt
			if tc.storedPageID != "" {
				e.EntryPageID = &tc.storedPageID
			}
			m := &fakeEntryManager{createdPageID: "page-created"}
			if tc.foundPageID != "" {
				m.foundPages = map[string]notion.Page{e.ID: {ID: tc.foundPageID}}
			}
			c := runClock(0)

			got, err := syncPendingEntry(t.Context(), testEntriesDataSourceID, e, m, c)
			if err != nil {
				t.Fatalf("syncPendingEntry() error = %v, want nil", err)
			}

			if len(m.finds) != tc.wantFinds {
				t.Errorf("FindEntryPage called %d times, want %d", len(m.finds), tc.wantFinds)
			}
			if len(m.creates) != 0 {
				t.Errorf("CreateEntryPage called %d times, want 0", len(m.creates))
			}
			if len(m.updates) != 0 {
				t.Errorf("UpdateEntryPage called %d times, want 0", len(m.updates))
			}
			if !slices.Equal(m.trashes, tc.wantTrashes) {
				t.Errorf("TrashEntryPage page IDs = %v, want %v", m.trashes, tc.wantTrashes)
			}

			if got.Status != "synced" {
				t.Errorf("Status = %q, want %q", got.Status, "synced")
			}
			var gotPageID string
			if got.EntryPageID != nil {
				gotPageID = *got.EntryPageID
			}
			if gotPageID != tc.wantPageID {
				t.Errorf("EntryPageID = %q, want %q", gotPageID, tc.wantPageID)
			}
			if got.SyncedAt == nil || !got.SyncedAt.Equal(c.NowUTC()) {
				t.Errorf("SyncedAt = %v, want %v", got.SyncedAt, c.NowUTC())
			}
			if got.SyncError != nil {
				t.Errorf("SyncError = %q, want nil", *got.SyncError)
			}
		})
	}
}

// A blocked row_missing entry with a page restores the row and updates it in one request, as
// --retry-blocked is how the user says the row is back or should be (§6.3). Every other entry
// with a page is updated, and a tombstoned one is trashed rather than restored (§6.1). With no
// page ID there's nothing to restore, so the entry is created like any other
func TestSyncPendingEntry_RestoresRowMissing(t *testing.T) {
	tests := []struct {
		name         string
		state        Status
		code         ErrorCode // empty for none
		storedPageID string    // empty for none
		tombstoned   bool
		wantRestores []string // page IDs
		wantUpdates  []string
		wantTrashes  []string
		wantCreates  int
		wantPageID   string
	}{
		{name: "row_missing", state: StatusBlocked, code: ErrorCodeRowMissing, storedPageID: "page-1", wantRestores: []string{"page-1"}, wantPageID: "page-1"},
		{name: "task_not_found", state: StatusBlocked, code: ErrorCodeTaskNotFound, storedPageID: "page-1", wantUpdates: []string{"page-1"}, wantPageID: "page-1"},
		{name: "bad_request", state: StatusBlocked, code: ErrorCodeBadRequest, storedPageID: "page-1", wantUpdates: []string{"page-1"}, wantPageID: "page-1"},
		// A failed entry keeps its last code, but only a blocked one is restored
		{name: "failed_row_missing", state: StatusFailed, code: ErrorCodeRowMissing, storedPageID: "page-1", wantUpdates: []string{"page-1"}, wantPageID: "page-1"},
		{name: "pending", state: "pending", storedPageID: "page-1", wantUpdates: []string{"page-1"}, wantPageID: "page-1"},
		{name: "row_missing_tombstoned", state: StatusBlocked, code: ErrorCodeRowMissing, storedPageID: "page-1", tombstoned: true, wantTrashes: []string{"page-1"}, wantPageID: "page-1"},
		// The lookup can't see a trashed row, so it finds nothing (§6.2)
		{name: "row_missing_no_page_id", state: StatusBlocked, code: ErrorCodeRowMissing, wantCreates: 1, wantPageID: "page-created"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := openSyncStore(t, true)
			e := seedStoppedEntry(t, st, nil, testStart, testEnd)
			e.SyncState = string(tc.state)
			if tc.code != "" {
				code := string(tc.code)
				e.SyncErrorCode = &code
			}
			if tc.storedPageID != "" {
				e.EntryPageID = &tc.storedPageID
			}
			if tc.tombstoned {
				deletedAt := testEnd.Add(time.Hour)
				e.DeletedAt = &deletedAt
			}
			m := &fakeEntryManager{createdPageID: "page-created"}
			c := runClock(0)

			got, err := syncPendingEntry(t.Context(), testEntriesDataSourceID, e, m, c)
			if err != nil {
				t.Fatalf("syncPendingEntry() error = %v, want nil", err)
			}

			pageIDs := func(calls []entryPageCall) []string {
				var ids []string
				for _, call := range calls {
					ids = append(ids, call.pageID)
				}
				return ids
			}
			if got := pageIDs(m.restores); !slices.Equal(got, tc.wantRestores) {
				t.Errorf("RestoreEntryPage page IDs = %v, want %v", got, tc.wantRestores)
			}
			if got := pageIDs(m.updates); !slices.Equal(got, tc.wantUpdates) {
				t.Errorf("UpdateEntryPage page IDs = %v, want %v", got, tc.wantUpdates)
			}
			if !slices.Equal(m.trashes, tc.wantTrashes) {
				t.Errorf("TrashEntryPage page IDs = %v, want %v", m.trashes, tc.wantTrashes)
			}
			if len(m.creates) != tc.wantCreates {
				t.Errorf("CreateEntryPage called %d times, want %d", len(m.creates), tc.wantCreates)
			}

			// The restore sends the entry's own fields, as an update would
			for _, call := range m.restores {
				want := entryPageCall{pageID: "page-1", dataSourceID: testEntriesDataSourceID, title: testTaskName, localID: e.ID, taskPageID: testTaskID, start: testStart, end: testEnd}
				if call != want {
					t.Errorf("RestoreEntryPage call = %+v, want %+v", call, want)
				}
			}

			if got.Status != StatusSynced {
				t.Errorf("Status = %q, want %q", got.Status, StatusSynced)
			}
			var gotPageID string
			if got.EntryPageID != nil {
				gotPageID = *got.EntryPageID
			}
			if gotPageID != tc.wantPageID {
				t.Errorf("EntryPageID = %q, want %q", gotPageID, tc.wantPageID)
			}
		})
	}
}

// When the restore finds the row deleted for good, the Local ID lookup runs before any create, so
// a row that already has the entry's Local ID is updated rather than duplicated. Either way the
// result has the live row's ID, to replace the dead one. A row that's still in the trash isn't
// gone, so it's left alone and the error blocks the entry again (§6.3)
func TestSyncPendingEntry_RestoreFails(t *testing.T) {
	pageNotFound := &clierr.Error{Code: clierr.NotFound, Message: "object not found in Notion"}
	pageRejected := &clierr.Error{Code: clierr.Usage, Message: "rejected request by Notion"}

	tests := []struct {
		name        string
		restoreErr  error
		retrieveErr error  // what EntryPage fails with for the stored page
		inTrash     bool   // the stored page is in the trash
		foundPageID string // the Local ID lookup's result, empty for none
		findErr     error
		createErr   error
		updateErr   error
		wantFinds   int
		wantCreates int
		wantUpdates []string // page IDs
		wantPageID  string   // when the entry syncs
		wantErr     error    // in the returned error's chain, nil when the entry syncs
	}{
		{name: "deleted_creates", restoreErr: pageNotFound, retrieveErr: pageNotFound, wantFinds: 1, wantCreates: 1, wantPageID: "page-created"},
		{name: "deleted_updates_found_row", restoreErr: pageNotFound, retrieveErr: pageNotFound, foundPageID: "page-found", wantFinds: 1, wantUpdates: []string{"page-found"}, wantPageID: "page-found"},
		// Without the lookup's answer, a create could be a duplicate
		{name: "deleted_lookup_fails", restoreErr: pageNotFound, retrieveErr: pageNotFound, findErr: networkFailure, wantFinds: 1, wantErr: notion.ErrNetworkFailure},
		{name: "deleted_create_fails", restoreErr: pageNotFound, retrieveErr: pageNotFound, createErr: serverError, wantFinds: 1, wantCreates: 1, wantErr: notion.ErrServerError},
		{name: "deleted_update_fails", restoreErr: pageNotFound, retrieveErr: pageNotFound, foundPageID: "page-found", updateErr: serverError, wantFinds: 1, wantUpdates: []string{"page-found"}, wantErr: notion.ErrServerError},
		{name: "still_trashed", restoreErr: pageRejected, inTrash: true, wantErr: errEntryPageTrashed},
		// The restore's 404 was the task, so the row is still there
		{name: "task_gone", restoreErr: pageNotFound, wantErr: errTaskNotFound},
		{name: "server_error", restoreErr: serverError, wantErr: notion.ErrServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := openSyncStore(t, true)
			e := seedStoppedEntry(t, st, nil, testStart, testEnd)
			storedPageID, code := "page-1", string(ErrorCodeRowMissing)
			e.SyncState, e.SyncErrorCode, e.EntryPageID = string(StatusBlocked), &code, &storedPageID

			m := &fakeEntryManager{
				createdPageID: "page-created",
				restoreErr:    map[string]error{e.ID: tc.restoreErr},
				entryPages:    map[string]notion.Page{"page-1": {ID: "page-1", InTrash: tc.inTrash}},
				entryPageErr:  map[string]error{"page-1": tc.retrieveErr},
				findErr:       map[string]error{e.ID: tc.findErr},
				createErr:     map[string]error{e.ID: tc.createErr},
				updateErr:     map[string]error{e.ID: tc.updateErr},
			}
			if tc.foundPageID != "" {
				m.foundPages = map[string]notion.Page{e.ID: {ID: tc.foundPageID}}
			}

			got, err := syncPendingEntry(t.Context(), testEntriesDataSourceID, e, m, runClock(0))

			if len(m.restores) != 1 || m.restores[0].pageID != "page-1" {
				t.Errorf("RestoreEntryPage calls = %+v, want one for page-1", m.restores)
			}
			if len(m.finds) != tc.wantFinds {
				t.Errorf("FindEntryPage called %d times, want %d", len(m.finds), tc.wantFinds)
			}
			if len(m.creates) != tc.wantCreates {
				t.Errorf("CreateEntryPage called %d times, want %d", len(m.creates), tc.wantCreates)
			}
			var updates []string
			for _, call := range m.updates {
				updates = append(updates, call.pageID)
			}
			if !slices.Equal(updates, tc.wantUpdates) {
				t.Errorf("UpdateEntryPage page IDs = %v, want %v", updates, tc.wantUpdates)
			}

			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("syncPendingEntry() error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("syncPendingEntry() error = %v, want nil", err)
			}
			if got.Status != StatusSynced {
				t.Errorf("Status = %q, want %q", got.Status, StatusSynced)
			}
			if got.EntryPageID == nil || *got.EntryPageID != tc.wantPageID {
				t.Errorf("EntryPageID = %v, want %q", got.EntryPageID, tc.wantPageID)
			}
		})
	}
}

// Notion rejects trashing an already-trashed page with a 400, so a trash that gets a 400
// retrieves the page: trashed is success, otherwise the 400 stands and the entry is blocked
// (§6.1, question 19). A failed retrieve can't tell whether the page is trashed, so its error is
// returned instead of the 400: an offline retrieve stops the run with the entry still pending,
// rather than blocking it for good (§6.3)
func TestTrashPage(t *testing.T) {
	badRequest := &clierr.Error{Code: clierr.Usage, Message: "rejected request by Notion"}

	tests := []struct {
		name          string
		trashErr      error
		retrieved     notion.Page // what EntryPage returns after a 400
		retrieveErr   error       // what EntryPage fails with after a 400
		wantRetrieves int
		wantCode      clierr.ErrorCode // empty when the trash counts as success
	}{
		{name: "trashed", wantRetrieves: 0},
		{name: "already_trashed", trashErr: badRequest, retrieved: notion.Page{ID: "page-1", InTrash: true}, wantRetrieves: 1},
		{name: "bad_request_not_trashed", trashErr: badRequest, retrieved: notion.Page{ID: "page-1"}, wantRetrieves: 1, wantCode: clierr.Usage},
		{
			name:          "retrieve_offline",
			trashErr:      badRequest,
			retrieveErr:   &clierr.Error{Code: clierr.Offline, Message: "unable to communicate with Notion"},
			wantRetrieves: 1,
			wantCode:      clierr.Offline,
		},
		{
			name:          "retrieve_server_error",
			trashErr:      badRequest,
			retrieveErr:   serverError,
			wantRetrieves: 1,
			wantCode:      clierr.Internal,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := &fakeEntryManager{
				trashErr:     map[string]error{"page-1": tc.trashErr},
				entryPages:   map[string]notion.Page{"page-1": tc.retrieved},
				entryPageErr: map[string]error{"page-1": tc.retrieveErr},
			}

			err := trashPage(t.Context(), m, testEntriesDataSourceID, "page-1")

			if len(m.trashes) != 1 || m.trashes[0] != "page-1" {
				t.Errorf("TrashEntryPage page IDs = %v, want [page-1]", m.trashes)
			}
			if len(m.retrieves) != tc.wantRetrieves {
				t.Errorf("EntryPage called %d times, want %d", len(m.retrieves), tc.wantRetrieves)
			}
			for _, id := range m.retrieves {
				if id != "page-1" {
					t.Errorf("EntryPage page ID = %q, want %q", id, "page-1")
				}
			}

			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("trashPage() = %v, want nil", err)
				}
				return
			}
			checkCode(t, err, tc.wantCode)
		})
	}
}

// A 404 on a trash could be the data source or the entry's own page, so the data source is
// checked again. If it's unusable the error wraps ErrDataSourceUnusable and the run stops;
// if it's fine the 404 stands, so only that entry is blocked (§6.3)
func TestTrashPage_NotFound_RechecksDataSource(t *testing.T) {
	pageNotFound := &clierr.Error{Code: clierr.NotFound, Message: "object not found in Notion"}

	tests := []struct {
		name         string
		checkErr     error
		checkInTrash bool
		wantCode     clierr.ErrorCode
		wantUnusable bool // the run stops rather than blocking the entry
	}{
		{name: "data_source_gone", checkErr: pageNotFound, wantCode: clierr.NotFound, wantUnusable: true},
		{name: "data_source_trashed", checkInTrash: true, wantCode: clierr.NotFound, wantUnusable: true},
		{name: "data_source_fine", wantCode: clierr.NotFound},
		{name: "check_offline", checkErr: &clierr.Error{Code: clierr.Offline, Message: "unable to communicate with Notion"}, wantCode: clierr.Offline},
		{name: "check_access_denied", checkErr: &clierr.Error{Code: clierr.AccessDenied, Message: "invalid Notion API key"}, wantCode: clierr.AccessDenied},
		{name: "check_server_error", checkErr: serverError, wantCode: clierr.Internal},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// trashPage is called directly, so its re-check is the fake's first GetDataSource
			m := &fakeEntryManager{
				trashErr:          map[string]error{"page-1": pageNotFound},
				dataSourceErr:     tc.checkErr,
				dataSourceInTrash: tc.checkInTrash,
			}

			err := trashPage(t.Context(), m, testEntriesDataSourceID, "page-1")

			if len(m.trashes) != 1 || m.trashes[0] != "page-1" {
				t.Errorf("TrashEntryPage page IDs = %v, want [page-1]", m.trashes)
			}
			if len(m.dataSources) != 1 || m.dataSources[0] != testEntriesDataSourceID {
				t.Errorf("GetDataSource IDs = %v, want [%s]", m.dataSources, testEntriesDataSourceID)
			}
			// Only a 400 retrieves the page
			if len(m.retrieves) != 0 {
				t.Errorf("EntryPage called %d times, want 0", len(m.retrieves))
			}

			checkCode(t, err, tc.wantCode)
			if got := errors.Is(err, notion.ErrDataSourceUnusable); got != tc.wantUnusable {
				t.Errorf("errors.Is(err, ErrDataSourceUnusable) = %v, want %v", got, tc.wantUnusable)
			}
		})
	}
}

// A 404 on an update could be the data source, the entry's own page or its task. Once the data
// source check passes, the page is retrieved: a 404 means the row is gone for good (row_missing),
// a success means the 404 was the task (task_not_found). A 400 could be a trashed row, so the
// page is retrieved without a data source check: trashed or a 404 is row_missing, otherwise the
// 400 stands (bad_request). Any other retrieve error is returned as it is, so a 5xx or an offline
// retrieve is retried or stops the run rather than blocking (§6.1). A task in Notion's trash
// isn't an error: Notion accepts the update and keeps the relation, so only a task deleted for
// good is task_not_found (§6.3, question 29). A restore of a row_missing entry sends the same
// update with in_trash false, so its errors are handled the same way
func TestUpdateAndRestorePage_Errors(t *testing.T) {
	pageNotFound := &clierr.Error{Code: clierr.NotFound, Message: "object not found in Notion"}
	pageRejected := &clierr.Error{Code: clierr.Usage, Message: "rejected request by Notion"}

	tests := []struct {
		name            string
		updateErr       error
		checkErr        error // the data source re-check after a 404
		inTrash         bool  // the retrieved page is in the trash
		retrieveErr     error // what EntryPage fails with
		wantChecks      int
		wantRetrieves   int
		wantCode        clierr.ErrorCode // empty when the update succeeds
		wantMessage     string           // the outermost clierr message, when set
		wantDeleted     bool             // the row is gone for good
		wantTrashed     bool
		wantTaskMissing bool
		wantUnusable    bool
	}{
		// Also what a trashed task returns: a 200, with no retrieve to look for the task (question 29)
		{name: "updated", wantChecks: 0, wantRetrieves: 0},

		// 404 on update
		{name: "row_gone", updateErr: pageNotFound, retrieveErr: pageNotFound, wantChecks: 1, wantRetrieves: 1, wantCode: clierr.NotFound, wantMessage: "entry page deleted in Notion", wantDeleted: true},
		{name: "task_gone", updateErr: pageNotFound, wantChecks: 1, wantRetrieves: 1, wantCode: clierr.NotFound, wantMessage: "task not found in Notion", wantTaskMissing: true},
		{name: "data_source_gone", updateErr: pageNotFound, checkErr: pageNotFound, wantChecks: 1, wantRetrieves: 0, wantCode: clierr.NotFound, wantUnusable: true},
		{name: "retrieve_server_error", updateErr: pageNotFound, retrieveErr: serverError, wantChecks: 1, wantRetrieves: 1, wantCode: clierr.Internal},
		{name: "retrieve_offline", updateErr: pageNotFound, retrieveErr: networkFailure, wantChecks: 1, wantRetrieves: 1, wantCode: clierr.Offline},
		{name: "retrieve_rate_limited", updateErr: pageNotFound, retrieveErr: rateLimited(2), wantChecks: 1, wantRetrieves: 1, wantCode: clierr.Offline},

		// 400 on update: no data source check
		{name: "rejected_trashed", updateErr: pageRejected, inTrash: true, wantChecks: 0, wantRetrieves: 1, wantCode: clierr.NotFound, wantMessage: "entry page trashed in Notion", wantTrashed: true},
		// The row was trashed when updated, then deleted for good before the retrieve
		{name: "rejected_row_gone", updateErr: pageRejected, retrieveErr: pageNotFound, wantChecks: 0, wantRetrieves: 1, wantCode: clierr.NotFound, wantMessage: "entry page deleted in Notion", wantDeleted: true},
		{name: "rejected_not_trashed", updateErr: pageRejected, wantChecks: 0, wantRetrieves: 1, wantCode: clierr.Usage, wantMessage: "rejected request by Notion"},
		{name: "rejected_retrieve_server_error", updateErr: pageRejected, retrieveErr: serverError, wantChecks: 0, wantRetrieves: 1, wantCode: clierr.Internal},
		{name: "rejected_retrieve_offline", updateErr: pageRejected, retrieveErr: networkFailure, wantChecks: 0, wantRetrieves: 1, wantCode: clierr.Offline},
		{name: "rejected_retrieve_rate_limited", updateErr: pageRejected, retrieveErr: rateLimited(2), wantChecks: 0, wantRetrieves: 1, wantCode: clierr.Offline},
	}

	writes := []struct {
		name  string
		write func(ctx context.Context, m notionEntryManager, entriesDataSourceID, entryPageID, title, description string, e store.Entry) error
		sent  func(m *fakeEntryManager) []entryPageCall // the calls that should have the request
		other func(m *fakeEntryManager) []entryPageCall // the calls that should be empty
	}{
		{
			name:  "update",
			write: updatePage,
			sent:  func(m *fakeEntryManager) []entryPageCall { return m.updates },
			other: func(m *fakeEntryManager) []entryPageCall { return m.restores },
		},
		{
			name:  "restore",
			write: restorePage,
			sent:  func(m *fakeEntryManager) []entryPageCall { return m.restores },
			other: func(m *fakeEntryManager) []entryPageCall { return m.updates },
		},
	}

	for _, w := range writes {
		for _, tc := range tests {
			t.Run(w.name+"/"+tc.name, func(t *testing.T) {
				taskPageID := testTaskID
				end := testEnd
				e := store.Entry{ID: "entry-1", StartUTC: testStart, EndUTC: &end, TaskPageID: &taskPageID}

				// The write is called directly, so its re-check is the fake's first GetDataSource.
				// Update and restore fail alike, and only the one under test should be sent
				m := &fakeEntryManager{
					updateErr:     map[string]error{e.ID: tc.updateErr},
					restoreErr:    map[string]error{e.ID: tc.updateErr},
					dataSourceErr: tc.checkErr,
					entryPages:    map[string]notion.Page{"page-1": {ID: "page-1", InTrash: tc.inTrash}},
					entryPageErr:  map[string]error{"page-1": tc.retrieveErr},
				}

				err := w.write(t.Context(), m, testEntriesDataSourceID, "page-1", "title", "description", e)

				if sent := w.sent(m); len(sent) != 1 || sent[0].pageID != "page-1" {
					t.Errorf("%s calls = %+v, want one for page-1", w.name, sent)
				}
				if other := w.other(m); len(other) != 0 {
					t.Errorf("other write calls = %+v, want none", other)
				}
				if len(m.dataSources) != tc.wantChecks {
					t.Errorf("GetDataSource called %d times, want %d", len(m.dataSources), tc.wantChecks)
				}
				if len(m.retrieves) != tc.wantRetrieves {
					t.Errorf("EntryPage called %d times, want %d", len(m.retrieves), tc.wantRetrieves)
				}
				for _, id := range m.retrieves {
					if id != "page-1" {
						t.Errorf("EntryPage page ID = %q, want %q", id, "page-1")
					}
				}

				if tc.wantCode == "" {
					if err != nil {
						t.Fatalf("%s = %v, want nil", w.name, err)
					}
					return
				}
				checkCode(t, err, tc.wantCode)
				if tc.retrieveErr != nil && !tc.wantDeleted && !errors.Is(err, tc.retrieveErr) {
					t.Errorf("%s = %v, want retrieve error %v preserved", w.name, err, tc.retrieveErr)
				}
				if tc.wantMessage != "" {
					checkMessage(t, err, tc.wantMessage)
				}
				if got := errors.Is(err, errEntryPageDeleted); got != tc.wantDeleted {
					t.Errorf("errors.Is(err, errEntryPageDeleted) = %v, want %v", got, tc.wantDeleted)
				}
				if got := errors.Is(err, errEntryPageTrashed); got != tc.wantTrashed {
					t.Errorf("errors.Is(err, errEntryPageTrashed) = %v, want %v", got, tc.wantTrashed)
				}
				if got := errors.Is(err, errTaskNotFound); got != tc.wantTaskMissing {
					t.Errorf("errors.Is(err, errTaskNotFound) = %v, want %v", got, tc.wantTaskMissing)
				}
				if got := errors.Is(err, notion.ErrDataSourceUnusable); got != tc.wantUnusable {
					t.Errorf("errors.Is(err, ErrDataSourceUnusable) = %v, want %v", got, tc.wantUnusable)
				}
			})
		}
	}
}

func TestHandleSyncError(t *testing.T) {
	pageNotFound := &clierr.Error{Code: clierr.NotFound, Message: "object not found in Notion"}

	tests := []struct {
		name          string
		err           error
		wantState     Status           // when the run carries on
		wantErrorCode ErrorCode        // the entry's own code when the run carries on (§8)
		wantMessage   string           // the entry's message, when set
		wantCode      clierr.ErrorCode // when the run stops
	}{
		// Only reaches handleSyncError once its retries are spent, so it's recorded for next run
		{name: "rate_limited", err: rateLimited(30), wantState: "failed", wantErrorCode: ErrorCodeRateLimited},
		{name: "cancelled", err: fmt.Errorf("waiting to retry: %w", context.Canceled), wantCode: clierr.Cancelled},
		{name: "access_denied", err: &clierr.Error{Code: clierr.AccessDenied, Message: "invalid Notion API key"}, wantCode: clierr.AccessDenied},
		{name: "data_source_not_found", err: dataSourceNotFound, wantCode: clierr.NotFound},
		{name: "data_source_query_rejected", err: dataSourceRejected, wantCode: clierr.Usage},
		{name: "bad_request", err: &clierr.Error{Code: clierr.Usage, Message: "rejected request by Notion"}, wantState: "blocked", wantErrorCode: ErrorCodeBadRequest, wantMessage: "rejected request by Notion"},
		// A 404 on a create can only be the task, as the row doesn't exist yet
		{name: "not_found", err: pageNotFound, wantState: "blocked", wantErrorCode: ErrorCodeTaskNotFound, wantMessage: "object not found in Notion"},
		// updatePage returns its own error with a sentinel as the cause once the retrieve has told
		// the cases apart. Every one has the NotFound code, so this checks the sentinels win over
		// the code, and that the message is updatePage's alone, without the sentinel's text
		{name: "row_deleted", err: &clierr.Error{Code: clierr.NotFound, Message: "entry page deleted in Notion", Cause: errEntryPageDeleted}, wantState: "blocked", wantErrorCode: ErrorCodeRowMissing, wantMessage: "entry page deleted in Notion"},
		{name: "row_trashed", err: &clierr.Error{Code: clierr.NotFound, Message: "entry page trashed in Notion", Cause: errEntryPageTrashed}, wantState: "blocked", wantErrorCode: ErrorCodeRowMissing, wantMessage: "entry page trashed in Notion"},
		{name: "task_not_found", err: &clierr.Error{Code: clierr.NotFound, Message: "task not found in Notion", Cause: errTaskNotFound}, wantState: "blocked", wantErrorCode: ErrorCodeTaskNotFound, wantMessage: "task not found in Notion"},
		{name: "server_error", err: serverError, wantState: "failed", wantErrorCode: ErrorCodeServerError},
		// The current fallback for an error nothing else recognises
		{name: "plain_error", err: errors.New("boom"), wantState: "failed", wantErrorCode: ErrorCodeServerError},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := handleSyncError(store.Entry{}, tc.err)

			if tc.wantCode != "" {
				checkCode(t, err, tc.wantCode)
				return
			}

			if err != nil {
				t.Fatalf("handleSyncError() error = %v, want nil", err)
			}
			if got.Status != tc.wantState {
				t.Errorf("Status = %q, want %q", got.Status, tc.wantState)
			}
			if got.SyncErrorCode == nil || *got.SyncErrorCode != tc.wantErrorCode {
				t.Errorf("SyncErrorCode = %v, want %q", got.SyncErrorCode, tc.wantErrorCode)
			}
			if got.SyncError == nil || *got.SyncError == "" {
				t.Errorf("SyncError = %v, want a message", got.SyncError)
			} else if tc.wantMessage != "" && *got.SyncError != tc.wantMessage {
				t.Errorf("SyncError = %q, want %q", *got.SyncError, tc.wantMessage)
			}
			if got.SyncedAt != nil {
				t.Errorf("SyncedAt = %v, want nil", *got.SyncedAt)
			}
		})
	}
}
