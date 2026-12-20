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

var editNow = time.Date(2026, 10, 19, 18, 0, 0, 0, time.UTC)

// editedEntry holds the columns read back after an edit, so a test can check what was written
// and that sync's columns were left alone
type editedEntry struct {
	start       string
	end         sql.NullString
	description sql.NullString
	taskPageID  sql.NullString
	entryPageID sql.NullString
	syncState   string
	syncError   sql.NullString
	syncCode    sql.NullString
	updatedAt   string
}

func readEditedEntry(t *testing.T, st *Store, id string) editedEntry {
	t.Helper()

	var e editedEntry
	err := st.connectionPool.QueryRowContext(t.Context(), `
		SELECT start_utc, end_utc, description, task_page_id, entry_page_id, sync_state, sync_error, sync_error_code, updated_at
		FROM entries WHERE id = ?`, id).
		Scan(&e.start, &e.end, &e.description, &e.taskPageID, &e.entryPageID, &e.syncState, &e.syncError, &e.syncCode, &e.updatedAt)
	if err != nil {
		t.Fatalf("read entry %q failed: %v", id, err)
	}

	return e
}

func nullString(s string) sql.NullString {
	return sql.NullString{String: s, Valid: true}
}

func TestEditEntry_UpdatesEntry(t *testing.T) {
	const (
		start = "2026-10-19T09:00:00.000000000Z"
		end   = "2026-10-19T10:00:00.000000000Z"
	)
	newStart := time.Date(2026, 10, 19, 8, 30, 0, 0, time.UTC)
	newEnd := time.Date(2026, 10, 19, 11, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		running   bool // the entry has no end
		syncState string
		syncError any // sync_error and sync_error_code before the edit
		syncCode  any
		edit      func(e *Entry)
		want      editedEntry // sync columns are checked separately
		wantTask  string      // task_page_id afterwards, task_b if empty
	}{
		{
			name:      "description",
			syncState: "pending",
			edit:      func(e *Entry) { e.Description = ptr("reviewing") },
			want:      editedEntry{start: start, end: nullString(end), description: nullString("reviewing")},
		},
		// A cleared description is stored as NULL, not an empty string (§3.2)
		{
			name:      "clear_description",
			syncState: "pending",
			edit:      func(e *Entry) { e.Description = nil },
			want:      editedEntry{start: start, end: nullString(end)},
		},
		{
			name:      "start_and_end",
			syncState: "pending",
			edit: func(e *Entry) {
				e.StartUTC = newStart
				e.EndUTC = &newEnd
			},
			want: editedEntry{start: ToDBString(newStart), end: nullString(ToDBString(newEnd)), description: nullString("writing tests")},
		},
		// A new task replaces the old one, and the returned entry has its name
		{
			name:      "task",
			syncState: "synced",
			edit:      func(e *Entry) { e.TaskPageID = ptr("task_new") },
			want:      editedEntry{start: start, end: nullString(end), description: nullString("writing tests")},
			wantTask:  "task_new",
		},
		// A running entry stays running when only its start changes
		{
			name:      "running_entry_start",
			running:   true,
			syncState: "pending",
			edit:      func(e *Entry) { e.StartUTC = newStart },
			want:      editedEntry{start: ToDBString(newStart), description: nullString("writing tests")},
		},
		// Every change makes the entry pending and clears the last error, including a blocked
		// one (§3.2, §6)
		{
			name:      "synced",
			syncState: "synced",
			edit:      func(e *Entry) { e.Description = ptr("reviewing") },
			want:      editedEntry{start: start, end: nullString(end), description: nullString("reviewing")},
		},
		{
			name:      "failed",
			syncState: "failed",
			syncError: "server error",
			syncCode:  "server_error",
			edit:      func(e *Entry) { e.Description = ptr("reviewing") },
			want:      editedEntry{start: start, end: nullString(end), description: nullString("reviewing")},
		},
		{
			name:      "blocked",
			syncState: "blocked",
			syncError: "task not found in Notion",
			syncCode:  "task_not_found",
			edit:      func(e *Entry) { e.Description = ptr("reviewing") },
			want:      editedEntry{start: start, end: nullString(end), description: nullString("reviewing")},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := openTestStore(t, filepath.Join(t.TempDir(), "test.db"))
			insertListTasks(t, st, []listTask{
				{pageID: "task_b", name: "Task B"},
				{pageID: "task_new", name: "New task"},
			})
			wantTask, wantTaskName := "task_b", "Task B"
			if tc.wantTask != "" {
				wantTask, wantTaskName = tc.wantTask, "New task"
			}

			var storedEnd any = end
			if tc.running {
				storedEnd = nil
			}
			insertAttachEntries(t, st, []attachEntry{{
				id:          entryB,
				start:       start,
				end:         storedEnd,
				description: "writing tests",
				taskID:      "task_b",
				syncState:   tc.syncState,
				syncError:   tc.syncError,
				syncCode:    tc.syncCode,
			}})
			// The entry has been pushed before, so it has a Notion row of its own
			if _, err := st.connectionPool.ExecContext(t.Context(), "UPDATE entries SET entry_page_id = 'page_b' WHERE id = ?", entryB); err != nil {
				t.Fatalf("set entry_page_id failed: %v", err)
			}

			read, err := st.EntryByIDPrefix(t.Context(), testContextID, entryB[:7])
			if err != nil {
				t.Fatalf("EntryByIDPrefix() want nil error, got %v", err)
			}

			edited := read
			tc.edit(&edited)
			edited.UpdatedAt = editNow
			// Sync owns entry_page_id, so a stale value in the entry passed in is never written
			edited.EntryPageID = nil

			got, err := st.EditEntry(t.Context(), testContextID, edited, read.UpdatedAt)
			if err != nil {
				t.Fatalf("EditEntry() want nil error, got %v", err)
			}

			// The returned entry is read back after the update
			if got.ID != entryB {
				t.Errorf("ID want %q, got %q", entryB, got.ID)
			}
			if got.SyncState != "pending" {
				t.Errorf("SyncState want %q, got %q", "pending", got.SyncState)
			}
			if got.TaskName == nil || *got.TaskName != wantTaskName {
				t.Errorf("TaskName want %q, got %v", wantTaskName, got.TaskName)
			}
			if !got.UpdatedAt.Equal(editNow) {
				t.Errorf("UpdatedAt want %v, got %v", editNow, got.UpdatedAt)
			}

			want := tc.want
			want.taskPageID = nullString(wantTask)
			want.entryPageID = nullString("page_b")
			want.syncState = "pending"
			want.updatedAt = ToDBString(editNow)
			if stored := readEditedEntry(t, st, entryB); stored != want {
				t.Errorf("stored entry want %+v, got %+v", want, stored)
			}
		})
	}
}

// Another command changing the entry between edit's read and its write fails the edit, and
// nothing is written (decision 31)
func TestEditEntry_ChangedSinceRead(t *testing.T) {
	const start = "2026-10-19T09:00:00.000000000Z"

	tests := []struct {
		name      string
		change    string // run between the read and the write
		wantEntry bool   // the entry is still there afterwards
	}{
		// tt stop in another terminal: the edit must not set end_utc back to NULL
		{name: "stopped_since_read", change: "UPDATE entries SET end_utc = '2026-10-19T12:00:00.000000000Z', updated_at = '2026-10-19T12:00:00.000000000Z'", wantEntry: true},
		// tt delete of an entry never pushed removes it outright (§3.2)
		{name: "removed_since_read", change: "DELETE FROM entries"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := openTestStore(t, filepath.Join(t.TempDir(), "test.db"))
			insertAttachEntries(t, st, []attachEntry{{id: entryB, start: start, description: "writing tests", syncState: "synced"}})

			read, err := st.EntryByIDPrefix(t.Context(), testContextID, entryB[:7])
			if err != nil {
				t.Fatalf("EntryByIDPrefix() want nil error, got %v", err)
			}

			if _, err := st.connectionPool.ExecContext(t.Context(), tc.change); err != nil {
				t.Fatalf("change failed: %v", err)
			}
			if got := countRows(t, st.connectionPool, "entries"); got != 0 && !tc.wantEntry {
				t.Fatalf("entries want 0 after the change, got %d", got)
			}
			var before editedEntry
			if tc.wantEntry {
				before = readEditedEntry(t, st, entryB)
			}

			edited := read
			edited.Description = ptr("reviewing")
			edited.UpdatedAt = editNow

			_, err = st.EditEntry(t.Context(), testContextID, edited, read.UpdatedAt)
			var errcli *clierr.Error
			if !errors.As(err, &errcli) {
				t.Fatalf("want *clierr.Error, got %T: %v", err, err)
			}
			if errcli.Code != clierr.EntryChanged {
				t.Errorf("Code want %q, got %q: %v", clierr.EntryChanged, errcli.Code, err)
			}

			if !tc.wantEntry {
				if got := countRows(t, st.connectionPool, "entries"); got != 0 {
					t.Errorf("entries want 0, got %d", got)
				}
				return
			}
			if after := readEditedEntry(t, st, entryB); after != before {
				t.Errorf("stored entry want unchanged %+v, got %+v", before, after)
			}
		})
	}
}

func TestEntryByIDPrefix(t *testing.T) {
	const (
		early  = "2026-10-19T09:00:00.000000000Z"
		middle = "2026-10-19T10:00:00.000000000Z"
		late   = "2026-10-19T11:00:00.000000000Z"
	)

	st := openTestStore(t, filepath.Join(t.TempDir(), "test.db"))
	insertListTasks(t, st, []listTask{{pageID: "task_b", name: "Task B"}})
	insertAttachEntries(t, st, []attachEntry{
		{id: entryA1, start: early, end: middle, description: "first"},
		{id: entryA2, start: middle, end: late, description: "second"},
		{id: entryB, start: late, description: "running", taskID: "task_b"},
		{id: entryC, start: early, end: middle, description: "deleted", deletedAt: late},
	})

	t.Run("unique_prefix", func(t *testing.T) {
		got, err := st.EntryByIDPrefix(t.Context(), testContextID, "bbbbbbb")
		if err != nil {
			t.Fatalf("EntryByIDPrefix() want nil error, got %v", err)
		}
		if got.ID != entryB {
			t.Errorf("ID want %q, got %q", entryB, got.ID)
		}
		if got.Description == nil || *got.Description != "running" {
			t.Errorf("Description want %q, got %v", "running", got.Description)
		}
		if got.EndUTC != nil {
			t.Errorf("EndUTC want nil, got %v", got.EndUTC)
		}
		if got.TaskName == nil || *got.TaskName != "Task B" {
			t.Errorf("TaskName want %q, got %v", "Task B", got.TaskName)
		}
		// The edit's lock compares updated_at as stored, so it must survive the round trip
		if ToDBString(got.UpdatedAt) != late {
			t.Errorf("UpdatedAt want %s, got %s", late, ToDBString(got.UpdatedAt))
		}
	})

	t.Run("full_id", func(t *testing.T) {
		got, err := st.EntryByIDPrefix(t.Context(), testContextID, entryA1)
		if err != nil {
			t.Fatalf("EntryByIDPrefix() want nil error, got %v", err)
		}
		if got.ID != entryA1 {
			t.Errorf("ID want %q, got %q", entryA1, got.ID)
		}
	})

	notFound := []struct {
		name   string
		prefix string
	}{
		{name: "no_match", prefix: "fffffff"},
		// Deleted entries never match (§3.2)
		{name: "deleted_entry", prefix: "ccccccc"},
	}
	for _, tc := range notFound {
		t.Run(tc.name, func(t *testing.T) {
			_, err := st.EntryByIDPrefix(t.Context(), testContextID, tc.prefix)
			details := checkAttachError(t, err, clierr.NotFound)
			if details["selector"] != tc.prefix {
				t.Errorf("selector want %q, got %v", tc.prefix, details["selector"])
			}
		})
	}

	t.Run("ambiguous_prefix", func(t *testing.T) {
		_, err := st.EntryByIDPrefix(t.Context(), testContextID, "aaaaaaa")
		var ambig *AmbiguousEntryError
		if !errors.As(err, &ambig) {
			t.Fatalf("want *AmbiguousEntryError, got %T: %v", err, err)
		}
		var got []string
		for _, c := range ambig.Candidates {
			got = append(got, c.ID)
		}
		slices.Sort(got)
		if want := []string{entryA1, entryA2}; !slices.Equal(got, want) {
			t.Errorf("candidates want %v, got %v", want, got)
		}
	})
}
