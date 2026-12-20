package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/output"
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
		wantTask        *string // nil means the entry's own task, unchanged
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
		{name: "task_on_unattached_entry", entry: unattached(editBase()), args: editArgs{taskPageID: ptr("new_task")}, wantStart: at(9, 0), wantEnd: ptr(at(10, 0)), wantDescription: ptr("writing tests"), wantTask: ptr("new_task")},
		{name: "replace_task", entry: editBase(), args: editArgs{taskPageID: ptr("new_task")}, wantStart: at(9, 0), wantEnd: ptr(at(10, 0)), wantDescription: ptr("writing tests"), wantTask: ptr("new_task")},
		// Clearing the description is fine when the same edit adds a task (§3.2)
		{name: "clear_description_with_new_task", entry: unattached(editBase()), args: editArgs{updateDescription: true, taskPageID: ptr("new_task")}, wantStart: at(9, 0), wantEnd: ptr(at(10, 0)), wantTask: ptr("new_task")},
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
			wantTask := tc.entry.TaskPageID
			if tc.wantTask != nil {
				wantTask = tc.wantTask
			}
			switch {
			case wantTask == nil && got.TaskPageID != nil:
				t.Errorf("TaskPageID want nil, got %q", *got.TaskPageID)
			case wantTask != nil && (got.TaskPageID == nil || *got.TaskPageID != *wantTask):
				t.Errorf("TaskPageID want %q, got %v", *wantTask, got.TaskPageID)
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
		Task        *struct {
			PageID string `json:"page_id"`
		} `json:"task"`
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
			// runTT uses the live Notion URL, so no token may reach the auto refresh
			setNotionToken(t, nil)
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
	// runTT uses the live Notion URL, so no token may reach the auto refresh
	setNotionToken(t, nil)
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
		// --pick needs a terminal and no --no-input; in tests stdout and stderr are buffers, never
		// terminals (§5, §8)
		// --all only widens --task and --pick, so on its own it changes nothing (§3.2)
		{name: "all_only", args: func(id string) []string { return []string{"edit", id, "--all"} }, wantExit: 2, wantCode: clierr.Usage},
		// --pick=false is given but picks nothing, so it changes nothing either; it mustn't
		// rewrite the entry and reset its sync state
		{name: "pick_false", args: func(id string) []string { return []string{"edit", id, "--pick=false"} }, wantExit: 2, wantCode: clierr.Usage},
		{name: "pick_no_terminal", args: func(id string) []string { return []string{"edit", id, "--pick"} }, wantExit: 2, wantCode: clierr.Usage},
		{name: "pick_no_input", args: func(id string) []string { return []string{"edit", id, "--pick", "--no-input"} }, wantExit: 2, wantCode: clierr.Usage},
		// --pick and --task are mutually exclusive (§5)
		{name: "pick_and_task", args: func(id string) []string { return []string{"edit", id, "--pick", "--task", "1"} }, wantExit: 2, wantCode: clierr.Usage},
		{name: "pick_and_task_with_description", args: func(id string) []string {
			return []string{"edit", id, "--task", "1", "--pick", "--description", "reviewing"}
		}, wantExit: 2, wantCode: clierr.Usage},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			t.Setenv("TT_DB", dbPath)
			t.Setenv("TT_TIMEZONE", "UTC")
			// runTT uses the live Notion URL, so no token may reach the auto refresh
			setNotionToken(t, nil)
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

const (
	editOtherTaskID = "7777777777777777777777777f654321"
	editDoneTaskID  = "7777777777777777777777777e333333"
)

// seedEditTasks connects the context and caches two open tasks: attachTaskID with order 1
// (short ID 123456) and editOtherTaskID with order 2, and editDoneTaskID, done, with order 3
func seedEditTasks(t *testing.T, dbPath string) {
	t.Helper()

	seedConnectedContext(t, dbPath)
	edited := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	onStore(t, dbPath, func(st *store.Store) {
		tasks := []store.Task{
			{ContextID: store.DefaultContextID, PageID: attachTaskID, Name: "Write tests", SortOrder: ptr(1.0), LastEditedTime: edited},
			{ContextID: store.DefaultContextID, PageID: editOtherTaskID, Name: "Review", SortOrder: ptr(2.0), LastEditedTime: edited},
			{ContextID: store.DefaultContextID, PageID: editDoneTaskID, Name: "Ship it", SortOrder: ptr(3.0), Done: true, LastEditedTime: edited},
		}
		if _, err := st.RefreshTasks(t.Context(), tasks, edited, true); err != nil {
			t.Fatalf("RefreshTasks(): %v", err)
		}
	})
}

func TestRun_Edit_Task(t *testing.T) {
	tests := []struct {
		name      string
		startTask string // --task for the entry's start, none if empty
		args      []string
		wantTask  string
		wantDesc  *string
	}{
		// Any task selector works, as for attach (§3.1)
		{name: "full_page_id", args: []string{"--task", attachTaskID}, wantTask: attachTaskID, wantDesc: ptr("writing tests")},
		// A full page ID may have dashes, as Notion shows it; the stored ID has none (§5)
		{name: "full_page_id_with_dashes", args: []string{"--task", "55555555-5555-5555-5555-55555e123456"}, wantTask: attachTaskID, wantDesc: ptr("writing tests")},
		{name: "short_id", args: []string{"--task", "123456"}, wantTask: attachTaskID, wantDesc: ptr("writing tests")},
		{name: "order_number", args: []string{"--task", "1"}, wantTask: attachTaskID, wantDesc: ptr("writing tests")},
		{name: "replaces_task", startTask: "1", args: []string{"--task", "2"}, wantTask: editOtherTaskID, wantDesc: ptr("writing tests")},
		// --all adds done tasks to order numbers, as for start (§3.2, §5)
		{name: "done_task_by_order_number_with_all", args: []string{"--task", "3", "--all"}, wantTask: editDoneTaskID, wantDesc: ptr("writing tests")},
		// IDs match the whole cache, done tasks included, without --all (§5)
		{name: "done_task_by_page_id", args: []string{"--task", editDoneTaskID}, wantTask: editDoneTaskID, wantDesc: ptr("writing tests")},
		{name: "done_task_by_page_id_with_dashes", args: []string{"--task", "77777777-7777-7777-7777-77777e333333"}, wantTask: editDoneTaskID, wantDesc: ptr("writing tests")},
		{name: "done_task_by_short_id", args: []string{"--task", "333333"}, wantTask: editDoneTaskID, wantDesc: ptr("writing tests")},
		// The entry has no task, but this edit adds one, so the description can go (§3.2)
		{name: "clear_description_with_new_task", args: []string{"--task", "1", "--description", ""}, wantTask: attachTaskID},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			t.Setenv("TT_DB", dbPath)
			t.Setenv("TT_TIMEZONE", "UTC")
			// runTT uses the live Notion URL, so no token may reach the auto refresh
			setNotionToken(t, nil)
			seedEditTasks(t, dbPath)

			startArgs := []string{"start", "writing tests", "--at", "2026-01-01T09:00:00Z"}
			if tc.startTask != "" {
				startArgs = append(startArgs, "--task", tc.startTask)
			}
			code, stdout, stderr := runTT(t, startArgs...)
			if code != 0 {
				t.Fatalf("start = %d, want 0 (stderr: %q)", code, stderr)
			}
			var started startOutput
			if err := json.Unmarshal(stdout, &started); err != nil {
				t.Fatalf("unable to decode start output %q: %v", stdout, err)
			}

			args := append([]string{"edit", started.Entry.ID}, tc.args...)
			code, stdout, stderr = runTT(t, args...)
			if code != 0 {
				t.Fatalf("Run(%v) = %d, want 0 (stderr: %q)", args, code, stderr)
			}

			var got editOutput
			if err := json.Unmarshal(stdout, &got); err != nil {
				t.Fatalf("unable to decode edit output %q: %v", stdout, err)
			}
			if got.Entry.Task == nil || got.Entry.Task.PageID != tc.wantTask {
				t.Errorf("entry.task.page_id want %q, got %+v", tc.wantTask, got.Entry.Task)
			}
			switch {
			case tc.wantDesc == nil && got.Entry.Description != nil:
				t.Errorf("entry.description want null, got %q", *got.Entry.Description)
			case tc.wantDesc != nil && (got.Entry.Description == nil || *got.Entry.Description != *tc.wantDesc):
				t.Errorf("entry.description want %q, got %v", *tc.wantDesc, got.Entry.Description)
			}
			if got.Entry.SyncState != "pending" {
				t.Errorf("entry.sync_state want %q, got %q", "pending", got.Entry.SyncState)
			}
		})
	}
}

func TestRun_Edit_TaskErrors(t *testing.T) {
	tests := []struct {
		name         string
		connected    bool // seed the context and tasks; otherwise it's local-only
		sharedOrder  bool // also cache a second task with order 1
		task         string
		wantExit     int
		wantCode     clierr.ErrorCode
		wantSelector string // details.selector, if the error has one
	}{
		// --task needs a connected context (§4)
		{name: "local_only", task: "1", wantExit: 5, wantCode: clierr.NotInitialised},
		// The selector is reported as typed (§8)
		{name: "not_found", connected: true, task: "99", wantExit: 3, wantCode: clierr.NotFound, wantSelector: "99"},
		// Without --all, order numbers cover only open tasks (§5)
		{name: "done_task_without_all", connected: true, task: "3", wantExit: 3, wantCode: clierr.NotFound, wantSelector: "3"},
		{name: "ambiguous_order", connected: true, sharedOrder: true, task: "1", wantExit: 3, wantCode: clierr.AmbiguousSelector, wantSelector: "1"},
		// An empty selector changes nothing, so it's refused like an empty --start or --end
		{name: "empty_task", connected: true, task: "", wantExit: 2, wantCode: clierr.Usage},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			t.Setenv("TT_DB", dbPath)
			t.Setenv("TT_TIMEZONE", "UTC")
			// runTT uses the live Notion URL, so no token may reach the auto refresh
			setNotionToken(t, nil)
			if tc.connected {
				seedEditTasks(t, dbPath)
			}
			if tc.sharedOrder {
				edited := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
				onStore(t, dbPath, func(st *store.Store) {
					tasks := []store.Task{
						{ContextID: store.DefaultContextID, PageID: attachTaskID, Name: "Write tests", SortOrder: ptr(1.0), LastEditedTime: edited},
						{ContextID: store.DefaultContextID, PageID: editOtherTaskID, Name: "Review", SortOrder: ptr(1.0), LastEditedTime: edited},
					}
					if _, err := st.RefreshTasks(t.Context(), tasks, edited, true); err != nil {
						t.Fatalf("RefreshTasks(): %v", err)
					}
				})
			}
			id := startStoppedEntry(t, "writing tests")
			var before time.Time
			onStore(t, dbPath, func(st *store.Store) {
				e, err := st.EntryByIDPrefix(t.Context(), store.DefaultContextID, id)
				if err != nil {
					t.Fatalf("EntryByIDPrefix(): %v", err)
				}
				before = e.UpdatedAt
			})

			args := []string{"edit", id, "--task", tc.task}
			code, stdout, stderr := runTT(t, args...)
			if code != tc.wantExit {
				t.Errorf("Run(%v) = %d, want %d (stderr: %q)", args, code, tc.wantExit, stderr)
			}
			if len(stdout) != 0 {
				t.Errorf("Run(%v) wrote to stdout on failure: %q", args, stdout)
			}

			var doc struct {
				Error struct {
					Code    string `json:"code"`
					Details struct {
						Selector   string `json:"selector"`
						Candidates []any  `json:"candidates"`
					} `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(stderr, &doc); err != nil {
				t.Fatalf("unable to decode error document %q: %v", stderr, err)
			}
			if doc.Error.Code != string(tc.wantCode) {
				t.Errorf("error code want %q, got %q", tc.wantCode, doc.Error.Code)
			}
			if doc.Error.Details.Selector != tc.wantSelector {
				t.Errorf("error.details.selector want %q, got %q", tc.wantSelector, doc.Error.Details.Selector)
			}
			if tc.wantCode == clierr.AmbiguousSelector && len(doc.Error.Details.Candidates) != 2 {
				t.Errorf("error.details.candidates want 2, got %d", len(doc.Error.Details.Candidates))
			}

			// Nothing was written: the entry still has no task
			onStore(t, dbPath, func(st *store.Store) {
				e, err := st.EntryByIDPrefix(t.Context(), store.DefaultContextID, id)
				if err != nil {
					t.Fatalf("EntryByIDPrefix(): %v", err)
				}
				if e.TaskPageID != nil {
					t.Errorf("task want unchanged (none), got %q", *e.TaskPageID)
				}
				if !e.UpdatedAt.Equal(before) {
					t.Errorf("updated_at want unchanged %v, got %v", before, e.UpdatedAt)
				}
			})
		})
	}
}

const editFreshTaskID = "9999999999999999999999999f000001"

// The Notion queries an incremental task refresh makes, for the data sources seedConnectedContext
// stores
const (
	editProjectsQueryPath = "/data_sources/projects-ds/query"
	editTasksQueryPath    = "/data_sources/tasks-ds/query"
)

// The task cache seeded by seedEditTasks is weeks old, so --task refreshes it before resolving
// the selector (§5). A task fetched by the refresh can be chosen at once, and a failed refresh
// falls back to the cache with a task_cache_stale warning
func TestRun_Edit_TaskRefresh(t *testing.T) {
	emptyQuery := notionResponse{http.StatusOK, `{"object": "list", "results": [], "next_cursor": null, "has_more": false}`}
	freshTaskQuery := notionResponse{http.StatusOK, `{"object": "list", "results": [{
		"object": "page",
		"id": "99999999-9999-9999-9999-99999f000001",
		"created_time": "2026-12-01T09:00:00.000Z",
		"last_edited_time": "2026-12-01T09:00:00.000Z",
		"in_trash": false,
		"properties": {"Task": {"id": "title", "type": "title", "title": [{"type": "text", "plain_text": "Fresh task"}]}}
	}], "next_cursor": null, "has_more": false}`}
	badRequest := notionResponse{http.StatusBadRequest, `{"object": "error", "status": 400, "code": "validation_error", "message": "bad request"}`}

	tests := []struct {
		name         string
		responses    map[string]notionResponse
		task         string
		wantTask     string
		wantTaskName string
		wantWarning  bool // a task_cache_stale warning
	}{
		// Created in Notion after the last refresh, so only the refresh knows it. A full ID
		// matches only if the short ID map is built after the refresh
		{
			name:         "task_fetched_by_refresh",
			responses:    map[string]notionResponse{editProjectsQueryPath: emptyQuery, editTasksQueryPath: freshTaskQuery},
			task:         editFreshTaskID,
			wantTask:     editFreshTaskID,
			wantTaskName: "Fresh task",
		},
		// The edit still succeeds from the cache, and says the cache may be stale
		{
			name:         "refresh_fails",
			responses:    map[string]notionResponse{editProjectsQueryPath: badRequest, editTasksQueryPath: badRequest},
			task:         "1",
			wantTask:     attachTaskID,
			wantTaskName: "Write tests",
			wantWarning:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			t.Setenv("TT_DB", dbPath)
			t.Setenv("TT_TIMEZONE", "UTC")
			setNotionToken(t, nil)
			seedEditTasks(t, dbPath)
			id := startStoppedEntry(t, "writing tests")

			server, requested := fakeNotion(t, tc.responses)
			args := []string{"edit", id, "--task", tc.task}
			code, stdout, stderr := runAgainstNotion(t, dbPath, server.URL, server.Client(), args...)
			if code != 0 {
				t.Fatalf("Run(%v) = %d, want 0 (stderr: %q)", args, code, stderr)
			}

			var got struct {
				Entry struct {
					Task *struct {
						PageID string `json:"page_id"`
						Name   string `json:"name"`
					} `json:"task"`
				} `json:"entry"`
				Warnings []struct {
					Code string `json:"code"`
				} `json:"warnings"`
			}
			if err := json.Unmarshal(stdout, &got); err != nil {
				t.Fatalf("unable to decode edit output %q: %v", stdout, err)
			}
			if got.Entry.Task == nil || got.Entry.Task.PageID != tc.wantTask || got.Entry.Task.Name != tc.wantTaskName {
				t.Errorf("entry.task want %q (%q), got %+v", tc.wantTask, tc.wantTaskName, got.Entry.Task)
			}

			var codes []string
			for _, w := range got.Warnings {
				codes = append(codes, w.Code)
			}
			var wantCodes []string
			if tc.wantWarning {
				wantCodes = []string{string(output.TaskCacheStale)}
			}
			if !slices.Equal(codes, wantCodes) {
				t.Errorf("warning codes want %v, got %v", wantCodes, codes)
			}

			// The refresh ran: it's what reached the fake Notion
			if requestCount(requested(), editProjectsQueryPath) == 0 {
				t.Errorf("requests %v, want a projects query from the refresh", requested())
			}
		})
	}
}
