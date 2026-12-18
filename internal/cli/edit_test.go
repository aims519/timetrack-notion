package cli

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/store"
)

// editBase is the entry the updateEntry tests start from: stopped, 09:00 to 10:00 UTC, with a
// description and a task
func editBase() store.Entry {
	return store.Entry{
		ID:          "aaaaaaa1-0000-0000-0000-000000000001",
		Description: ptr("writing tests"),
		StartUTC:    time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC),
		EndUTC:      ptr(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)),
		TaskPageID:  ptr("task"),
		SyncState:   "synced",
		UpdatedAt:   time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC),
	}
}

func running(e store.Entry) store.Entry {
	e.EndUTC = nil
	return e
}

func unattached(e store.Entry) store.Entry {
	e.TaskPageID = nil
	return e
}

func TestUpdateEntry_Success(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return time.Date(2026, 1, 1, h, m, 0, 0, time.UTC) }

	tests := []struct {
		name            string
		entry           store.Entry
		args            editArgs
		wantStart       time.Time
		wantEnd         *time.Time
		wantDescription *string
	}{
		{name: "start_wall_clock", entry: editBase(), args: editArgs{start: "08:30"}, wantStart: at(8, 30), wantEnd: ptr(at(10, 0)), wantDescription: ptr("writing tests")},
		{name: "start_rfc3339", entry: editBase(), args: editArgs{start: "2026-01-01T08:30:00Z"}, wantStart: at(8, 30), wantEnd: ptr(at(10, 0)), wantDescription: ptr("writing tests")},
		{name: "end", entry: editBase(), args: editArgs{end: "11:00"}, wantStart: at(9, 0), wantEnd: ptr(at(11, 0)), wantDescription: ptr("writing tests")},
		// Start and end are checked against each other after both change, so moving the
		// start past the old end is fine when the end moves too
		{name: "start_and_end_past_old_end", entry: editBase(), args: editArgs{start: "10:30", end: "11:00"}, wantStart: at(10, 30), wantEnd: ptr(at(11, 0)), wantDescription: ptr("writing tests")},
		{name: "running_entry_start", entry: running(editBase()), args: editArgs{start: "08:30"}, wantStart: at(8, 30), wantDescription: ptr("writing tests")},
		{name: "description", entry: editBase(), args: editArgs{description: "reviewing", updateDescription: true}, wantStart: at(9, 0), wantEnd: ptr(at(10, 0)), wantDescription: ptr("reviewing")},
		{name: "description_on_unattached_entry", entry: unattached(editBase()), args: editArgs{description: "reviewing", updateDescription: true}, wantStart: at(9, 0), wantEnd: ptr(at(10, 0)), wantDescription: ptr("reviewing")},
		// Descriptions are at most 2000 characters, counted as characters, not bytes (§3.2)
		{name: "description_at_limit", entry: editBase(), args: editArgs{description: strings.Repeat("x", 2000), updateDescription: true}, wantStart: at(9, 0), wantEnd: ptr(at(10, 0)), wantDescription: ptr(strings.Repeat("x", 2000))},
		{name: "description_at_limit_multibyte", entry: editBase(), args: editArgs{description: strings.Repeat("é", 2000), updateDescription: true}, wantStart: at(9, 0), wantEnd: ptr(at(10, 0)), wantDescription: ptr(strings.Repeat("é", 2000))},
		// --description "" clears it, to nil rather than "", when the entry has a task (§3.2)
		{name: "clear_description_with_task", entry: editBase(), args: editArgs{updateDescription: true}, wantStart: at(9, 0), wantEnd: ptr(at(10, 0))},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := updateEntry(tc.entry, tc.args, now, time.UTC)
			if err != nil {
				t.Fatalf("updateEntry() want nil error, got %v", err)
			}

			if !got.StartUTC.Equal(tc.wantStart) {
				t.Errorf("StartUTC want %v, got %v", tc.wantStart, got.StartUTC)
			}
			switch {
			case tc.wantEnd == nil && got.EndUTC != nil:
				t.Errorf("EndUTC want nil, got %v", *got.EndUTC)
			case tc.wantEnd != nil && (got.EndUTC == nil || !got.EndUTC.Equal(*tc.wantEnd)):
				t.Errorf("EndUTC want %v, got %v", *tc.wantEnd, got.EndUTC)
			}
			switch {
			case tc.wantDescription == nil && got.Description != nil:
				t.Errorf("Description want nil, got %q", *got.Description)
			case tc.wantDescription != nil && (got.Description == nil || *got.Description != *tc.wantDescription):
				t.Errorf("Description want %q, got %v", *tc.wantDescription, got.Description)
			}
			if !got.UpdatedAt.Equal(now) {
				t.Errorf("UpdatedAt want %v, got %v", now, got.UpdatedAt)
			}

			// What edit can't change is carried through for the store
			if got.ID != tc.entry.ID {
				t.Errorf("ID want %q, got %q", tc.entry.ID, got.ID)
			}
			if (got.TaskPageID == nil) != (tc.entry.TaskPageID == nil) {
				t.Errorf("TaskPageID want %v, got %v", tc.entry.TaskPageID, got.TaskPageID)
			}
		})
	}
}

func TestUpdateEntry_Error(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		entry    store.Entry
		args     editArgs
		wantCode clierr.ErrorCode
	}{
		{name: "invalid_start", entry: editBase(), args: editArgs{start: "nine"}, wantCode: clierr.InvalidTime},
		{name: "invalid_end", entry: editBase(), args: editArgs{end: "ten"}, wantCode: clierr.InvalidTime},
		{name: "start_in_future", entry: editBase(), args: editArgs{start: "13:00"}, wantCode: clierr.InvalidTime},
		{name: "end_in_future", entry: editBase(), args: editArgs{end: "13:00"}, wantCode: clierr.InvalidTime},
		// An end must follow its start, else invalid_time (§3)
		{name: "end_before_start", entry: editBase(), args: editArgs{end: "08:00"}, wantCode: clierr.InvalidTime},
		{name: "end_at_start", entry: editBase(), args: editArgs{end: "09:00"}, wantCode: clierr.InvalidTime},
		{name: "start_after_end", entry: editBase(), args: editArgs{start: "10:30"}, wantCode: clierr.InvalidTime},
		{name: "start_at_end", entry: editBase(), args: editArgs{start: "10:00"}, wantCode: clierr.InvalidTime},
		// --end can't be set on a running entry; that's stop --at (§3.2)
		{name: "end_on_running_entry", entry: running(editBase()), args: editArgs{end: "11:00"}, wantCode: clierr.Usage},
		{name: "description_too_long", entry: editBase(), args: editArgs{description: strings.Repeat("x", 2001), updateDescription: true}, wantCode: clierr.Usage},
		{name: "description_too_long_multibyte", entry: editBase(), args: editArgs{description: strings.Repeat("é", 2001), updateDescription: true}, wantCode: clierr.Usage},
		// An entry needs a description, a task, or both (§3.2)
		{name: "clear_description_without_task", entry: unattached(editBase()), args: editArgs{updateDescription: true}, wantCode: clierr.Usage},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := updateEntry(tc.entry, tc.args, now, time.UTC)
			var cliErr *clierr.Error
			if !errors.As(err, &cliErr) {
				t.Fatalf("got %v, want clierr.Error", err)
			}

			if cliErr.Code != tc.wantCode {
				t.Errorf("got %q, want %q", cliErr.Code, tc.wantCode)
			}
		})
	}
}

// editOutput is the part of the edit command's JSON output the Run tests check
type editOutput struct {
	Entry struct {
		ID          string  `json:"id"`
		Description *string `json:"description"`
		Start       string  `json:"start"`
		End         *string `json:"end"`
		SyncState   string  `json:"sync_state"`
	} `json:"entry"`
	Warnings []any `json:"warnings"`
}

// startStoppedEntry logs a stopped entry from 09:00 to 10:00 UTC on 1 Jan and returns its ID
func startStoppedEntry(t *testing.T, description string) string {
	t.Helper()

	code, stdout, stderr := runTT(t, "start", description, "--at", "2026-01-01T09:00:00Z")
	if code != 0 {
		t.Fatalf("start = %d, want 0 (stderr: %q)", code, stderr)
	}
	var started startOutput
	if err := json.Unmarshal(stdout, &started); err != nil {
		t.Fatalf("unable to decode start output %q: %v", stdout, err)
	}
	if code, _, stderr := runTT(t, "stop", "--at", "2026-01-01T10:00:00Z"); code != 0 {
		t.Fatalf("stop = %d, want 0 (stderr: %q)", code, stderr)
	}

	return started.Entry.ID
}

func TestRun_Edit(t *testing.T) {
	// An entry prefix is matched ignoring case (§3.2)
	tests := []struct {
		name   string
		prefix func(id string) string
	}{
		{name: "lower_case_prefix", prefix: func(id string) string { return id[:7] }},
		{name: "upper_case_prefix", prefix: func(id string) string { return strings.ToUpper(id[:7]) }},
		{name: "full_id", prefix: func(id string) string { return id }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TT_DB", filepath.Join(t.TempDir(), "test.db"))
			t.Setenv("TT_TIMEZONE", "UTC")
			id := startStoppedEntry(t, "writing tests")

			code, stdout, stderr := runTT(t, "edit", tc.prefix(id),
				"--description", "reviewing",
				"--start", "2026-01-01T09:15:00Z",
				"--end", "2026-01-01T10:30:00Z")
			if code != 0 {
				t.Fatalf("edit = %d, want 0 (stderr: %q)", code, stderr)
			}

			var got editOutput
			if err := json.Unmarshal(stdout, &got); err != nil {
				t.Fatalf("unable to decode edit output %q: %v", stdout, err)
			}
			if got.Entry.ID != id {
				t.Errorf("entry.id want %q, got %q", id, got.Entry.ID)
			}
			if got.Entry.Description == nil || *got.Entry.Description != "reviewing" {
				t.Errorf("entry.description want %q, got %v", "reviewing", got.Entry.Description)
			}
			if got.Entry.Start != "2026-01-01T09:15:00Z" {
				t.Errorf("entry.start want %q, got %q", "2026-01-01T09:15:00Z", got.Entry.Start)
			}
			if got.Entry.End == nil || *got.Entry.End != "2026-01-01T10:30:00Z" {
				t.Errorf("entry.end want %q, got %v", "2026-01-01T10:30:00Z", got.Entry.End)
			}
			if got.Entry.SyncState != "pending" {
				t.Errorf("entry.sync_state want %q, got %q", "pending", got.Entry.SyncState)
			}
			if got.Warnings == nil {
				t.Errorf("warnings want an array, got null")
			}
		})
	}
}

// A description of exactly 2000 characters is stored whole, even when it's more than 2000
// bytes: the database's limit counts characters too
func TestRun_Edit_DescriptionAtLimit(t *testing.T) {
	t.Setenv("TT_DB", filepath.Join(t.TempDir(), "test.db"))
	t.Setenv("TT_TIMEZONE", "UTC")
	id := startStoppedEntry(t, "writing tests")
	description := strings.Repeat("é", 2000)

	code, stdout, stderr := runTT(t, "edit", id, "--description", description)
	if code != 0 {
		t.Fatalf("edit = %d, want 0 (stderr: %q)", code, stderr)
	}

	var got editOutput
	if err := json.Unmarshal(stdout, &got); err != nil {
		t.Fatalf("unable to decode edit output: %v", err)
	}
	if got.Entry.Description == nil || *got.Entry.Description != description {
		t.Errorf("entry.description want %d characters, got %v", 2000, got.Entry.Description)
	}
}

func TestRun_Edit_Errors(t *testing.T) {
	tests := []struct {
		name     string
		args     func(id string) []string
		wantExit int
		wantCode clierr.ErrorCode
	}{
		{name: "no_entry", args: func(string) []string { return []string{"edit"} }, wantExit: 2, wantCode: clierr.Usage},
		// One entry at a time; Cobra's own argument errors would come out as internal
		{name: "two_entries", args: func(id string) []string { return []string{"edit", id, id, "--description", "reviewing"} }, wantExit: 2, wantCode: clierr.Usage},
		// Nothing to change (§3.2)
		{name: "no_flags", args: func(id string) []string { return []string{"edit", id} }, wantExit: 2, wantCode: clierr.Usage},
		// An empty time changes nothing, so it's refused rather than ignored, even alongside
		// a real change
		{name: "empty_start", args: func(id string) []string { return []string{"edit", id, "--start", ""} }, wantExit: 2, wantCode: clierr.Usage},
		{name: "empty_end", args: func(id string) []string { return []string{"edit", id, "--end", ""} }, wantExit: 2, wantCode: clierr.Usage},
		{name: "empty_start_with_description", args: func(id string) []string { return []string{"edit", id, "--start", "", "--description", "reviewing"} }, wantExit: 2, wantCode: clierr.Usage},
		{name: "empty_end_with_start", args: func(id string) []string { return []string{"edit", id, "--start", "2026-01-01T09:15:00Z", "--end", ""} }, wantExit: 2, wantCode: clierr.Usage},
		{name: "short_prefix", args: func(id string) []string { return []string{"edit", id[:6]} }, wantExit: 2, wantCode: clierr.Usage},
		// Not hex, so it can't match a generated ID
		{name: "unknown_prefix", args: func(string) []string { return []string{"edit", "zzzzzzz", "--description", "reviewing"} }, wantExit: 3, wantCode: clierr.NotFound},
		{name: "end_before_start", args: func(id string) []string { return []string{"edit", id, "--end", "2026-01-01T08:00:00Z"} }, wantExit: 2, wantCode: clierr.InvalidTime},
		// Refused before the database's own limit, which would come out as internal
		{name: "description_too_long", args: func(id string) []string { return []string{"edit", id, "--description", strings.Repeat("x", 2001)} }, wantExit: 2, wantCode: clierr.Usage},
		// The entry has no task, so clearing its description would leave it with neither (§3.2)
		{name: "clear_description_without_task", args: func(id string) []string { return []string{"edit", id, "--description", ""} }, wantExit: 2, wantCode: clierr.Usage},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			t.Setenv("TT_DB", dbPath)
			t.Setenv("TT_TIMEZONE", "UTC")
			id := startStoppedEntry(t, "writing tests")
			var before time.Time
			onStore(t, dbPath, func(st *store.Store) {
				e, err := st.EntryByIDPrefix(t.Context(), store.DefaultContextID, id)
				if err != nil {
					t.Fatalf("EntryByIDPrefix(): %v", err)
				}
				before = e.UpdatedAt
			})

			args := tc.args(id)
			code, stdout, stderr := runTT(t, args...)
			if code != tc.wantExit {
				t.Errorf("Run(%v) = %d, want %d (stderr: %q)", args, code, tc.wantExit, stderr)
			}

			// A failed command must write nothing to stdout
			if len(stdout) != 0 {
				t.Errorf("Run(%v) wrote to stdout on failure: %q", args, stdout)
			}

			var doc struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(stderr, &doc); err != nil {
				t.Fatalf("unable to decode error document %q: %v", stderr, err)
			}
			if doc.Error.Code != string(tc.wantCode) {
				t.Errorf("error code want %q, got %q", tc.wantCode, doc.Error.Code)
			}

			// Nothing was written: the entry is as start and stop left it
			onStore(t, dbPath, func(st *store.Store) {
				e, err := st.EntryByIDPrefix(t.Context(), store.DefaultContextID, id)
				if err != nil {
					t.Fatalf("EntryByIDPrefix(): %v", err)
				}
				if e.Description == nil || *e.Description != "writing tests" {
					t.Errorf("description want unchanged %q, got %v", "writing tests", e.Description)
				}
				if e.EndUTC == nil || !e.EndUTC.Equal(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)) {
					t.Errorf("end want unchanged 10:00, got %v", e.EndUTC)
				}
				// A write bumps updated_at even when no field changes
				if !e.UpdatedAt.Equal(before) {
					t.Errorf("updated_at want unchanged %v, got %v", before, e.UpdatedAt)
				}
			})
		})
	}
}
