package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/aims519/timetrack-notion/internal/store"
)

// listOutput is the part of the list command's JSON output the Run tests check
type listOutput struct {
	Entries []struct {
		ID          string         `json:"id"`
		End         *string        `json:"end"`
		Minutes     *int           `json:"minutes"`
		Description *string        `json:"description"`
		Task        *taskRefOutput `json:"task"`
		SyncState   string         `json:"sync_state"`
		SyncError   *string        `json:"sync_error"`
	} `json:"entries"`
	TotalMinutes int  `json:"total_minutes"`
	Truncated    bool `json:"truncated"`
}

func runList(t *testing.T, flags ...string) listOutput {
	t.Helper()

	code, stdout, stderr := runTT(t, append([]string{"list"}, flags...)...)
	if code != 0 {
		t.Fatalf("list %v = %d, want 0 (stderr: %q)", flags, code, stderr)
	}

	var got listOutput
	if err := json.Unmarshal(stdout, &got); err != nil {
		t.Fatalf("unable to decode list output %q: %v", stdout, err)
	}
	return got
}

func TestRun_List_EmptyDatabase(t *testing.T) {
	t.Setenv("TT_DB", filepath.Join(t.TempDir(), "test.db"))
	t.Setenv("TT_TIMEZONE", "UTC")

	// A JSON null would leave Entries nil
	if got := runList(t); got.Entries == nil || len(got.Entries) != 0 || got.TotalMinutes != 0 {
		t.Errorf("want an empty entries array and 0 minutes, got %+v", got)
	}
}

// Today runs from midnight in the user's zone, not midnight UTC (§2). The zone is 14 hours ahead,
// so the two midnights never coincide: whatever time the test runs, using the UTC one either
// adds the entry from yesterday or loses the ones from today
func TestRun_List_TodayInLocalZone(t *testing.T) {
	const zone = "Pacific/Kiritimati"

	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatalf("LoadLocation(%q): %v", zone, err)
	}

	dbPath := filepath.Join(t.TempDir(), "test.db")
	t.Setenv("TT_DB", dbPath)
	t.Setenv("TT_TIMEZONE", zone)
	seedAttachTask(t, dbPath)

	year, month, day := time.Now().In(loc).Date()
	midnight := time.Date(year, month, day, 0, 0, 0, 0, loc)

	// Yesterday's entry ends as today begins. The first of today's starts at that moment and is
	// attached; the second has no task and is left running
	steps := [][]string{
		{"start", "yesterday", "--at", midnight.Add(-time.Minute).Format(time.RFC3339)},
		{"stop", "--at", midnight.Format(time.RFC3339)},
		{"start", "attached", "--task", attachTaskID, "--at", midnight.Format(time.RFC3339)},
		{"stop"},
		{"start", "running"},
	}
	for _, args := range steps {
		if code, _, stderr := runTT(t, args...); code != 0 {
			t.Fatalf("%v = %d, want 0 (stderr: %q)", args, code, stderr)
		}
	}

	got := runList(t)

	if y, m, d := time.Now().In(loc).Date(); y != year || m != month || d != day {
		t.Skip("the day changed while the test ran")
	}

	if len(got.Entries) != 2 {
		t.Fatalf("entries want the 2 started today, got %d: %+v", len(got.Entries), got.Entries)
	}

	attached, running := got.Entries[0], got.Entries[1]
	if attached.Description == nil || *attached.Description != "attached" {
		t.Errorf("entries[0].description want %q, got %v", "attached", attached.Description)
	}
	if want := (taskRefOutput{PageID: attachTaskID, ShortID: "123456", Name: "Write tests"}); attached.Task == nil || *attached.Task != want {
		t.Errorf("entries[0].task want %+v, got %+v", want, attached.Task)
	}
	if attached.End == nil {
		t.Errorf("entries[0].end want a time, got null")
	}

	if running.Description == nil || *running.Description != "running" {
		t.Errorf("entries[1].description want %q, got %v", "running", running.Description)
	}
	if running.Task != nil {
		t.Errorf("entries[1].task want null, got %+v", *running.Task)
	}
	if running.End != nil {
		t.Errorf("entries[1].end want null, got %q", *running.End)
	}
}

// The week runs from midnight on Monday in the user's zone (§3.1), which as above never coincides
// with midnight UTC. Which Monday it is for a given day is covered by TestValidateEntryListArgs_Success
func TestRun_List_WeekInLocalZone(t *testing.T) {
	const zone = "Pacific/Kiritimati"

	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatalf("LoadLocation(%q): %v", zone, err)
	}

	t.Setenv("TT_DB", filepath.Join(t.TempDir(), "test.db"))
	t.Setenv("TT_TIMEZONE", zone)

	currentMonday := func() time.Time {
		now := time.Now().In(loc)
		daysSinceMonday := (int(now.Weekday()) + 6) % 7
		return time.Date(now.Year(), now.Month(), now.Day()-daysSinceMonday, 0, 0, 0, 0, loc)
	}
	monday := currentMonday()

	// Last week's entry ends as this week begins, and the first of this week's starts at that moment
	steps := [][]string{
		{"start", "last week", "--at", monday.Add(-time.Minute).Format(time.RFC3339)},
		{"stop", "--at", monday.Format(time.RFC3339)},
		{"start", "monday midnight", "--at", monday.Format(time.RFC3339)},
		{"stop"},
		{"start", "running"},
	}
	for _, args := range steps {
		if code, _, stderr := runTT(t, args...); code != 0 {
			t.Fatalf("%v = %d, want 0 (stderr: %q)", args, code, stderr)
		}
	}

	got := runList(t, "--week")

	if !currentMonday().Equal(monday) {
		t.Skip("the week changed while the test ran")
	}

	var descriptions []string
	for _, e := range got.Entries {
		if e.Description == nil {
			t.Fatalf("entry %s has no description", e.ID)
		}
		descriptions = append(descriptions, *e.Description)
	}
	if want := []string{"monday midnight", "running"}; !slices.Equal(descriptions, want) {
		t.Errorf("list --week want %q, got %q", want, descriptions)
	}
}

// Each filter reaches the store, alone and together. Which entries a filter matches is covered by
// the store tests
func TestRun_List_Filters(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	t.Setenv("TT_DB", dbPath)
	t.Setenv("TT_TIMEZONE", "UTC")
	seedAttachTask(t, dbPath)

	today := time.Now().UTC().Truncate(24 * time.Hour)
	run := func(args ...string) {
		t.Helper()
		if code, _, stderr := runTT(t, args...); code != 0 {
			t.Fatalf("%v = %d, want 0 (stderr: %q)", args, code, stderr)
		}
	}

	run("start", "synced", "--task", attachTaskID)
	run("stop")
	onStore(t, dbPath, func(st *store.Store) {
		entries, err := st.EntriesToSync(t.Context(), store.DefaultContextID, false)
		if err != nil || len(entries) != 1 {
			t.Fatalf("EntriesToSync() = %d entries, error %v, want 1 and nil", len(entries), err)
		}
		ok, err := st.CompleteSync(t.Context(), entries[0].ID, "synced", nil, nil, ptr("page-1"), entries[0].UpdatedAt, ptr(time.Now().UTC()))
		if err != nil || !ok {
			t.Fatalf("CompleteSync() = %v, error %v, want true and nil", ok, err)
		}
	})
	run("start", "pending", "--task", attachTaskID)
	run("stop")
	run("start", "unattached")

	tests := []struct {
		name  string
		flags []string
		want  []string
	}{
		{name: "no_flags", want: []string{"synced", "pending", "unattached"}},
		{name: "unattached", flags: []string{"--unattached"}, want: []string{"unattached"}},
		{name: "unsynced", flags: []string{"--unsynced"}, want: []string{"pending", "unattached"}},
		{name: "both", flags: []string{"--unattached", "--unsynced"}, want: []string{"unattached"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := runList(t, tc.flags...)

			if !time.Now().UTC().Truncate(24 * time.Hour).Equal(today) {
				t.Skip("the day changed while the test ran")
			}

			var descriptions []string
			for _, e := range got.Entries {
				if e.Description == nil {
					t.Fatalf("entry %s has no description", e.ID)
				}
				descriptions = append(descriptions, *e.Description)
			}
			if !slices.Equal(descriptions, tc.want) {
				t.Errorf("list %v want %v, got %v", tc.flags, tc.want, descriptions)
			}
		})
	}
}

// seedPastEntries records stopped entries on 1 January, plus one on the 2nd. Each entry's minutes
// come from its start and end cut to the minute (§5), which the comments work out
func seedPastEntries(t *testing.T, dbPath string) {
	t.Helper()
	seedAttachTask(t, dbPath)

	for _, args := range [][]string{
		{"start", "half hour", "--at", "2026-01-01T09:00:00Z"}, // 30
		{"stop", "--at", "2026-01-01T09:30:00Z"},
		{"start", "20 seconds", "--at", "2026-01-01T10:01:50Z"}, // 1, as it crosses a minute
		{"stop", "--at", "2026-01-01T10:02:10Z"},
		{"start", "59 seconds", "--at", "2026-01-01T11:00:00Z"}, // 0, as it doesn't
		{"stop", "--at", "2026-01-01T11:00:59Z"},
		{"start", "attached", "--task", attachTaskID, "--at", "2026-01-01T12:00:00Z"}, // 75
		{"stop", "--at", "2026-01-01T13:15:00Z"},
		{"start", "next day", "--at", "2026-01-02T09:00:00Z"}, // 20
		{"stop", "--at", "2026-01-02T09:20:00Z"},
	} {
		if code, _, stderr := runTT(t, args...); code != 0 {
			t.Fatalf("%v = %d, want 0 (stderr: %q)", args, code, stderr)
		}
	}
}

// --limit keeps the earliest entries, and truncated says whether any more matched. The total covers
// every matching entry, so it's the same with or without a limit (§8)
func TestRun_List_LimitAndTotal(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	t.Setenv("TT_DB", dbPath)
	t.Setenv("TT_TIMEZONE", "UTC")
	seedPastEntries(t, dbPath)

	firstDay := []string{"--since", "2026-01-01", "--until", "2026-01-01"}
	all := []string{"half hour", "20 seconds", "59 seconds", "attached"}

	tests := []struct {
		name          string
		flags         []string
		want          []string
		wantTotal     int
		wantTruncated bool
	}{
		{"no_limit", nil, all, 106, false},
		{"one", []string{"--limit", "1"}, all[:1], 106, true},
		{"two_fewer_than_matching", []string{"--limit", "2"}, all[:2], 106, true},
		{"one_fewer_than_matching", []string{"--limit", "3"}, all[:3], 106, true},
		// Exactly as many as match isn't truncated: there's nothing more to see
		{"same_as_matching", []string{"--limit", "4"}, all, 106, false},
		{"more_than_matching", []string{"--limit", "50"}, all, 106, false},

		// Entries a filter leaves out count towards neither the limit nor the total
		{"filtered", []string{"--unattached"}, all[:3], 31, false},
		{"filtered_truncated", []string{"--unattached", "--limit", "1"}, all[:1], 31, true},
		{"filtered_same_as_matching", []string{"--unattached", "--limit", "3"}, all[:3], 31, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			flags := append(slices.Clone(firstDay), tc.flags...)
			got := runList(t, flags...)

			var descriptions []string
			for _, e := range got.Entries {
				if e.Description == nil {
					t.Fatalf("entry %s has no description", e.ID)
				}
				descriptions = append(descriptions, *e.Description)
			}
			if !slices.Equal(descriptions, tc.want) {
				t.Errorf("list %v want %q, got %q", flags, tc.want, descriptions)
			}
			if got.Truncated != tc.wantTruncated {
				t.Errorf("list %v truncated want %v, got %v", flags, tc.wantTruncated, got.Truncated)
			}
			if got.TotalMinutes != tc.wantTotal {
				t.Errorf("list %v total_minutes want %d, got %d", flags, tc.wantTotal, got.TotalMinutes)
			}
		})
	}
}

// A running entry counts towards the total up to now, though its own minutes are null (§8)
func TestRun_List_Total_RunningEntry(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	t.Setenv("TT_DB", dbPath)
	t.Setenv("TT_TIMEZONE", "UTC")
	seedPastEntries(t, dbPath)

	if code, _, stderr := runTT(t, "start", "running", "--ago", "30m"); code != 0 {
		t.Fatalf("start = %d, want 0 (stderr: %q)", code, stderr)
	}

	// --since an earlier day, so the running entry is listed even if it started before midnight.
	// The stopped entries add up to 126. The running one is 30, or 31 if the minute has changed
	const want = 126 + 30

	for _, flags := range [][]string{{"--since", "2026-01-01"}, {"--since", "2026-01-01", "--limit", "1"}} {
		got := runList(t, flags...)
		if got.TotalMinutes != want && got.TotalMinutes != want+1 {
			t.Errorf("list %v total_minutes want %d or %d, got %d", flags, want, want+1, got.TotalMinutes)
		}
	}

	got := runList(t, "--since", "2026-01-01")
	if len(got.Entries) != 6 {
		t.Fatalf("entries want 6, got %d", len(got.Entries))
	}
	if running := got.Entries[5]; running.Minutes != nil {
		t.Errorf("running entry's minutes want null, got %d", *running.Minutes)
	}
}

// Both days are included in full, in the local zone (§3.2). Entries are in the past, so none would
// be listed by default
func TestRun_List_Range(t *testing.T) {
	t.Setenv("TT_DB", filepath.Join(t.TempDir(), "test.db"))
	t.Setenv("TT_TIMEZONE", "Europe/London")

	entries := []struct {
		description string
		start       string
	}{
		// The clocks go forward on 30 March, which is 23 hours long
		{"30 mar last hour", "2025-03-30T23:30:00+01:00"},
		{"31 mar midnight", "2025-03-31T00:00:00+01:00"},
		{"31 mar first hour", "2025-03-31T00:30:00+01:00"},

		{"1 jul noon", "2025-07-01T12:00:00+01:00"},
		{"2 jul midnight", "2025-07-02T00:00:00+01:00"},
		{"2 jul last second", "2025-07-02T23:59:59+01:00"},
		{"2 jul last moment", "2025-07-02T23:59:59.999999999+01:00"},
		{"3 jul midnight", "2025-07-03T00:00:00+01:00"},

		// The clocks go back on 26 October, which is 25 hours long
		{"26 oct last hour", "2025-10-26T23:30:00Z"},
		{"27 oct midnight", "2025-10-27T00:00:00Z"},
	}
	for _, e := range entries {
		start, err := time.Parse(time.RFC3339, e.start)
		if err != nil {
			t.Fatalf("time.Parse(%q): %v", e.start, err)
		}
		steps := [][]string{
			{"start", e.description, "--at", e.start},
			{"stop", "--at", start.Add(time.Minute).Format(time.RFC3339)},
		}
		for _, args := range steps {
			if code, _, stderr := runTT(t, args...); code != 0 {
				t.Fatalf("%v = %d, want 0 (stderr: %q)", args, code, stderr)
			}
		}
	}

	tests := []struct {
		name  string
		flags []string
		want  []string
	}{
		{"no_flags", nil, nil},
		{"since", []string{"--since", "2025-10-26"}, []string{"26 oct last hour", "27 oct midnight"}},
		{"since_and_until", []string{"--since", "2025-07-01", "--until", "2025-07-02"}, []string{"1 jul noon", "2 jul midnight", "2 jul last second", "2 jul last moment"}},
		{"single_day", []string{"--since", "2025-07-02", "--until", "2025-07-02"}, []string{"2 jul midnight", "2 jul last second", "2 jul last moment"}},
		{"clocks_go_forward", []string{"--since", "2025-03-30", "--until", "2025-03-30"}, []string{"30 mar last hour"}},
		{"clocks_go_back", []string{"--since", "2025-10-26", "--until", "2025-10-26"}, []string{"26 oct last hour"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := runList(t, tc.flags...)

			var descriptions []string
			for _, e := range got.Entries {
				if e.Description == nil {
					t.Fatalf("entry %s has no description", e.ID)
				}
				descriptions = append(descriptions, *e.Description)
			}
			if !slices.Equal(descriptions, tc.want) {
				t.Errorf("list %v want %q, got %q", tc.flags, tc.want, descriptions)
			}
		})
	}
}

const (
	listOpenTaskID   = "9999999999999999999999999a111111"
	listDoneTaskID   = "9999999999999999999999999b222222"
	listSharedTaskID = "9999999999999999999999999c333333"
	listSharedDoneID = "9999999999999999999999999d444444"
	listGoneTaskID   = "9999999999999999999999999e555555"
)

// seedTaskEntries caches an open task (order 1), a done one (order 2), an open and a done one that
// share order 3, and one that's gone. On 1 January it records entries for the first two and one
// with no task, each a different length so the totals show which were counted
func seedTaskEntries(t *testing.T, dbPath string) {
	t.Helper()
	seedConnectedContext(t, dbPath)

	edited := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	tasks := []store.Task{
		{ContextID: store.DefaultContextID, PageID: listOpenTaskID, Name: "Open", SortOrder: ptr(1.0), LastEditedTime: edited},
		{ContextID: store.DefaultContextID, PageID: listDoneTaskID, Name: "Done", SortOrder: ptr(2.0), Done: true, LastEditedTime: edited},
		{ContextID: store.DefaultContextID, PageID: listSharedTaskID, Name: "Shared", SortOrder: ptr(3.0), LastEditedTime: edited},
		{ContextID: store.DefaultContextID, PageID: listSharedDoneID, Name: "Shared done", SortOrder: ptr(3.0), Done: true, LastEditedTime: edited},
	}
	gone := store.Task{ContextID: store.DefaultContextID, PageID: listGoneTaskID, Name: "Gone", SortOrder: ptr(4.0), LastEditedTime: edited}

	// The second full refresh is without the gone task, so it's cached but marked gone
	onStore(t, dbPath, func(st *store.Store) {
		if _, err := st.RefreshTasks(t.Context(), append(slices.Clone(tasks), gone), edited, true); err != nil {
			t.Fatalf("first RefreshTasks(): %v", err)
		}
		if _, err := st.RefreshTasks(t.Context(), tasks, edited.Add(time.Hour), true); err != nil {
			t.Fatalf("second RefreshTasks(): %v", err)
		}
	})

	for _, args := range [][]string{
		{"start", "open first", "--task", listOpenTaskID, "--at", "2026-01-01T09:00:00Z"}, // 10
		{"stop", "--at", "2026-01-01T09:10:00Z"},
		{"start", "done", "--task", listDoneTaskID, "--at", "2026-01-01T10:00:00Z"}, // 20
		{"stop", "--at", "2026-01-01T10:20:00Z"},
		{"start", "unattached", "--at", "2026-01-01T11:00:00Z"}, // 40
		{"stop", "--at", "2026-01-01T11:40:00Z"},
		{"start", "open second", "--task", listOpenTaskID, "--at", "2026-01-01T12:00:00Z"}, // 5
		{"stop", "--at", "2026-01-01T12:05:00Z"},
	} {
		if code, _, stderr := runTT(t, args...); code != 0 {
			t.Fatalf("%v = %d, want 0 (stderr: %q)", args, code, stderr)
		}
	}
}

// --task takes any kind of selector, and always matches done tasks, by order number too (§3.1)
func TestRun_List_Task(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	t.Setenv("TT_DB", dbPath)
	t.Setenv("TT_TIMEZONE", "UTC")
	seedTaskEntries(t, dbPath)

	open := []string{"open first", "open second"}

	tests := []struct {
		name          string
		flags         []string
		want          []string
		wantTotal     int
		wantTruncated bool
	}{
		{"no_task", nil, []string{"open first", "done", "unattached", "open second"}, 75, false},
		{"order", []string{"--task", "1"}, open, 15, false},
		{"short_id", []string{"--task", "111111"}, open, 15, false},
		{"full_id", []string{"--task", listOpenTaskID}, open, 15, false},
		{"done_order", []string{"--task", "2"}, []string{"done"}, 20, false},
		{"done_short_id", []string{"--task", "222222"}, []string{"done"}, 20, false},
		// A task that exists but has no entries isn't an error
		{"no_entries", []string{"--task", "333333"}, nil, 0, false},
		// The limit applies to the task's entries, and the total still covers all of them
		{"with_limit", []string{"--task", "1", "--limit", "1"}, open[:1], 15, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			flags := append([]string{"--since", "2026-01-01", "--until", "2026-01-01"}, tc.flags...)
			got := runList(t, flags...)

			var descriptions []string
			for _, e := range got.Entries {
				if e.Description == nil {
					t.Fatalf("entry %s has no description", e.ID)
				}
				descriptions = append(descriptions, *e.Description)
			}
			if !slices.Equal(descriptions, tc.want) {
				t.Errorf("list %v want %q, got %q", flags, tc.want, descriptions)
			}
			if got.TotalMinutes != tc.wantTotal {
				t.Errorf("list %v total_minutes want %d, got %d", flags, tc.wantTotal, got.TotalMinutes)
			}
			if got.Truncated != tc.wantTruncated {
				t.Errorf("list %v truncated want %v, got %v", flags, tc.wantTruncated, got.Truncated)
			}
		})
	}
}

// A selector that doesn't match exactly one task fails, and reports the selector as typed. An
// ambiguous one lists its candidates, done tasks included (§3.1, §8)
func TestRun_List_Task_Errors(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	t.Setenv("TT_DB", dbPath)
	t.Setenv("TT_TIMEZONE", "UTC")
	seedTaskEntries(t, dbPath)

	tests := []struct {
		name           string
		selector       string
		wantCode       clierr.ErrorCode
		wantCandidates []map[string]any
	}{
		{"order_number", "999", clierr.NotFound, nil},
		// The short ID resolves in the CLI, but the task is gone, so the store finds nothing
		{"short_id_of_gone_task", "555555", clierr.NotFound, nil},
		// Matches no rule at all, so the CLI fails before the store is asked
		{"matches_no_rule", "not-a-task", clierr.NotFound, nil},
		{"ambiguous_order", "3.0", clierr.AmbiguousSelector, []map[string]any{
			{"page_id": listSharedTaskID, "short_id": "333333", "order": 3.0, "name": "Shared", "project": nil, "done": false},
			{"page_id": listSharedDoneID, "short_id": "444444", "order": 3.0, "name": "Shared done", "project": nil, "done": true},
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runTT(t, "list", "--task", tc.selector)
			if code != 3 {
				t.Errorf("list --task %s = %d, want 3", tc.selector, code)
			}
			if len(stdout) != 0 {
				t.Errorf("stdout want empty on failure, got %q", stdout)
			}

			var got attachErrorOutput
			if err := json.Unmarshal(stderr, &got); err != nil {
				t.Fatalf("unable to decode list error %q: %v", stderr, err)
			}
			if got.Error.Code != string(tc.wantCode) {
				t.Errorf("error.code want %q, got %q", tc.wantCode, got.Error.Code)
			}
			if got.Error.Details.Selector != tc.selector {
				t.Errorf("error.details.selector want %q, got %q", tc.selector, got.Error.Details.Selector)
			}

			// Candidates are in no particular order, so sort them by page ID to compare
			candidates := got.Error.Details.Candidates
			slices.SortFunc(candidates, func(a, b map[string]any) int {
				return strings.Compare(fmt.Sprint(a["page_id"]), fmt.Sprint(b["page_id"]))
			})
			if !reflect.DeepEqual(candidates, tc.wantCandidates) {
				t.Errorf("error.details.candidates = %v, want %v", candidates, tc.wantCandidates)
			}
		})
	}
}

// seedProjectEntries caches the projects and tasks from seedProjectFilter, and records an entry on
// 1 January for each task, plus one with no task
func seedProjectEntries(t *testing.T, dbPath string, defaultProject *string) {
	t.Helper()
	seedConnectedContext(t, dbPath)
	seedProjectFilter(t, dbPath, defaultProject)

	for _, args := range [][]string{
		{"start", "sabbatical", "--task", filterSabbaticalTask, "--at", "2026-01-01T09:00:00Z"},
		{"start", "tracker", "--switch", "--task", filterTrackerTask, "--at", "2026-01-01T10:00:00Z"},
		{"start", "admin", "--switch", "--task", filterAdminTask, "--at", "2026-01-01T11:00:00Z"},
		{"start", "no project", "--switch", "--task", filterNoProjectTask, "--at", "2026-01-01T12:00:00Z"},
		{"start", "unattached", "--switch", "--at", "2026-01-01T13:00:00Z"},
		{"start", "sabbatical again", "--switch", "--task", filterSabbaticalTask, "--at", "2026-01-01T14:00:00Z"},
		{"stop", "--at", "2026-01-01T15:00:00Z"},
	} {
		if code, _, stderr := runTT(t, args...); code != 0 {
			t.Fatalf("%v = %d, want 0 (stderr: %q)", args, code, stderr)
		}
	}
}

// --project takes a project name, matched ignoring case, as on task list (§3.3). Which entries are
// in a project is covered by the store tests
func TestRun_List_Project(t *testing.T) {
	all := []string{"sabbatical", "tracker", "admin", "no project", "unattached", "sabbatical again"}

	tests := []struct {
		name           string
		defaultProject *string
		flags          []string
		want           []string
	}{
		{name: "no_project", want: all},
		{name: "project", flags: []string{"--project", "Sabbatical"}, want: []string{"sabbatical", "sabbatical again"}},
		{name: "ignores_case", flags: []string{"--project", "tRACKER"}, want: []string{"tracker"}},
		// The default project scopes task selection, not which entries are listed
		{name: "default_project_not_applied", defaultProject: ptr(filterSabbaticalProject), want: all},
		{name: "overrides_default_project", defaultProject: ptr(filterSabbaticalProject), flags: []string{"--project", "Tracker"}, want: []string{"tracker"}},
		{name: "with_task_in_project", flags: []string{"--project", "Sabbatical", "--task", filterSabbaticalTask}, want: []string{"sabbatical", "sabbatical again"}},
		{name: "with_task_elsewhere", flags: []string{"--project", "Sabbatical", "--task", filterTrackerTask}, want: nil},
		{name: "with_limit", flags: []string{"--project", "Sabbatical", "--limit", "1"}, want: []string{"sabbatical"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			t.Setenv("TT_DB", dbPath)
			t.Setenv("TT_TIMEZONE", "UTC")
			seedProjectEntries(t, dbPath, tc.defaultProject)

			flags := append([]string{"--since", "2026-01-01", "--until", "2026-01-01"}, tc.flags...)
			got := runList(t, flags...)

			var descriptions []string
			for _, e := range got.Entries {
				if e.Description == nil {
					t.Fatalf("entry %s has no description", e.ID)
				}
				descriptions = append(descriptions, *e.Description)
			}
			if !slices.Equal(descriptions, tc.want) {
				t.Errorf("list %v want %q, got %q", flags, tc.want, descriptions)
			}
		})
	}
}

// A name that doesn't match exactly one project fails, and reports the name as typed. An ambiguous
// one lists its candidates (§8)
func TestRun_List_Project_Errors(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	t.Setenv("TT_DB", dbPath)
	t.Setenv("TT_TIMEZONE", "UTC")
	seedProjectEntries(t, dbPath, nil)

	tests := []struct {
		name           string
		project        string
		wantCode       clierr.ErrorCode
		wantCandidates []map[string]any // in the order given, by name
	}{
		{"no_project_with_the_name", "Holiday", clierr.NotFound, nil},
		{"gone_project", "Deleted", clierr.NotFound, nil},
		{"part_of_a_name", "Sabb", clierr.NotFound, nil},
		// Ignoring case, "ADMIN" matches both "Admin" and "admin"
		{"several_projects_with_the_name", "ADMIN", clierr.AmbiguousSelector, []map[string]any{
			{"page_id": filterAdminProject, "name": "Admin"},
			{"page_id": filterAdminLowerProject, "name": "admin"},
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runTT(t, "list", "--project", tc.project)
			if code != 3 {
				t.Errorf("list --project %s = %d, want 3", tc.project, code)
			}
			if len(stdout) != 0 {
				t.Errorf("stdout want empty on failure, got %q", stdout)
			}

			var got attachErrorOutput
			if err := json.Unmarshal(stderr, &got); err != nil {
				t.Fatalf("unable to decode list error %q: %v", stderr, err)
			}
			if got.Error.Code != string(tc.wantCode) {
				t.Errorf("error.code want %q, got %q", tc.wantCode, got.Error.Code)
			}
			if got.Error.Details.Selector != tc.project {
				t.Errorf("error.details.selector want %q, got %q", tc.project, got.Error.Details.Selector)
			}
			if !reflect.DeepEqual(got.Error.Details.Candidates, tc.wantCandidates) {
				t.Errorf("error.details.candidates = %v, want %v", got.Error.Details.Candidates, tc.wantCandidates)
			}
		})
	}
}

// A blocked entry says why it's blocked, so a script can tell what to fix (§8)
func TestRun_List_BlockedEntry_HasSyncError(t *testing.T) {
	const message = "task not found in Notion"

	dbPath := filepath.Join(t.TempDir(), "test.db")
	t.Setenv("TT_DB", dbPath)
	t.Setenv("TT_TIMEZONE", "UTC")
	seedAttachTask(t, dbPath)

	for _, args := range [][]string{
		{"start", "blocked", "--task", attachTaskID, "--at", "2026-01-01T09:00:00Z"},
		{"stop", "--at", "2026-01-01T10:00:00Z"},
	} {
		if code, _, stderr := runTT(t, args...); code != 0 {
			t.Fatalf("%v = %d, want 0 (stderr: %q)", args, code, stderr)
		}
	}
	onStore(t, dbPath, func(st *store.Store) {
		entries, err := st.EntriesToSync(t.Context(), store.DefaultContextID, false)
		if err != nil || len(entries) != 1 {
			t.Fatalf("EntriesToSync() = %d entries, error %v, want 1 and nil", len(entries), err)
		}
		ok, err := st.CompleteSync(t.Context(), entries[0].ID, "blocked", ptr(message), ptr("task_not_found"), nil, entries[0].UpdatedAt, nil)
		if err != nil || !ok {
			t.Fatalf("CompleteSync() = %v, error %v, want true and nil", ok, err)
		}
	})

	got := runList(t, "--since", "2026-01-01", "--unsynced")
	if len(got.Entries) != 1 {
		t.Fatalf("entries want 1, got %d", len(got.Entries))
	}
	e := got.Entries[0]
	if e.SyncState != "blocked" {
		t.Errorf("sync_state want blocked, got %q", e.SyncState)
	}
	if e.SyncError == nil || *e.SyncError != message {
		t.Errorf("sync_error want %q, got %v", message, e.SyncError)
	}
}

// --wide reaches the table, and leaves the JSON as it was. Where a description is cut is covered by
// the output tests
func TestRun_List_Wide(t *testing.T) {
	t.Setenv("TT_DB", filepath.Join(t.TempDir(), "test.db"))
	t.Setenv("TT_TIMEZONE", "UTC")

	// Far longer than any sensible limit
	description := strings.Repeat("x", 1000)
	if code, _, stderr := runTT(t, "start", description, "--at", "2026-01-01T09:00:00Z"); code != 0 {
		t.Fatalf("start = %d, want 0 (stderr: %q)", code, stderr)
	}

	tests := []struct {
		name     string
		flags    []string
		wantFull bool
	}{
		{"no_flags", nil, false},
		{"wide", []string{"--wide"}, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			flags := append([]string{"--since", "2026-01-01"}, tc.flags...)

			var stdout, stderr bytes.Buffer
			args := append([]string{"list", "--output", "table"}, flags...)
			if code := Run(context.Background(), args, &stdout, &stderr); code != 0 {
				t.Fatalf("Run(%v) = %d, want 0 (stderr: %q)", args, code, stderr.String())
			}
			if got := strings.Contains(stdout.String(), description); got != tc.wantFull {
				t.Errorf("Run(%v) shows the description in full = %v, want %v", args, got, tc.wantFull)
			}

			got := runList(t, flags...)
			if len(got.Entries) != 1 || got.Entries[0].Description == nil || *got.Entries[0].Description != description {
				t.Errorf("JSON list %v want the entry with its description in full, got %+v", flags, got.Entries)
			}
		})
	}
}

// What the end includes is covered by TestRun_List_Range, so here it's only checked to be set
func TestValidateEntryListArgs_Success(t *testing.T) {
	loc, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatalf("LoadLocation(): %v", err)
	}

	summer := time.Date(2026, 7, 10, 12, 0, 0, 0, loc)

	tests := []struct {
		name      string
		args      entryListArgs
		now       time.Time
		wantStart string
		wantEnd   bool
	}{
		{"defaults_to_today", entryListArgs{}, summer, "2026-07-09T23:00:00Z", false},
		{"since", entryListArgs{since: "2026-07-01"}, summer, "2026-06-30T23:00:00Z", false},
		// The offset is the one in force on that date, not today's
		{"since_before_clocks_changed", entryListArgs{since: "2026-01-05"}, summer, "2026-01-05T00:00:00Z", false},
		{"since_and_until", entryListArgs{since: "2026-07-01", until: "2026-07-02"}, summer, "2026-06-30T23:00:00Z", true},
		{"since_and_until_same_day", entryListArgs{since: "2026-07-01", until: "2026-07-01"}, summer, "2026-06-30T23:00:00Z", true},
		{"until_today", entryListArgs{until: "2026-07-10"}, summer, "2026-07-09T23:00:00Z", true},

		// On a day the clocks change, midnight has a different offset from the afternoon (§3.1)
		{"today_clocks_go_forward", entryListArgs{}, time.Date(2026, 3, 29, 15, 0, 0, 0, loc), "2026-03-29T00:00:00Z", false},
		{"today_clocks_go_back", entryListArgs{}, time.Date(2026, 10, 25, 15, 0, 0, 0, loc), "2026-10-24T23:00:00Z", false},

		// The week starts on Monday, so Sunday is its last day and not its first (§3.1)
		{"week_midweek", entryListArgs{week: true}, summer, "2026-07-05T23:00:00Z", false},
		{"week_monday_midnight", entryListArgs{week: true}, time.Date(2026, 7, 6, 0, 0, 0, 0, loc), "2026-07-05T23:00:00Z", false},
		{"week_sunday_last_second", entryListArgs{week: true}, time.Date(2026, 7, 12, 23, 59, 59, 0, loc), "2026-07-05T23:00:00Z", false},
		{"week_started_last_month", entryListArgs{week: true}, time.Date(2026, 7, 1, 12, 0, 0, 0, loc), "2026-06-28T23:00:00Z", false},
		{"week_started_last_year", entryListArgs{week: true}, time.Date(2027, 1, 1, 12, 0, 0, 0, loc), "2026-12-28T00:00:00Z", false},
		// The clocks change on a Sunday, so Monday has a different offset from now
		{"week_clocks_go_forward", entryListArgs{week: true}, time.Date(2026, 3, 29, 15, 0, 0, 0, loc), "2026-03-23T00:00:00Z", false},
		{"week_clocks_go_back", entryListArgs{week: true}, time.Date(2026, 10, 25, 15, 0, 0, 0, loc), "2026-10-18T23:00:00Z", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			start, end, err := validateEntryListArgs(tc.args, tc.now, loc)
			if err != nil {
				t.Fatalf("validateEntryListArgs(%+v) error = %v, want nil", tc.args, err)
			}

			if got := start.Format(time.RFC3339); got != tc.wantStart {
				t.Errorf("start want %s, got %s", tc.wantStart, got)
			}
			if got := end != nil; got != tc.wantEnd {
				t.Errorf("end set want %v, got %v", tc.wantEnd, got)
			}
		})
	}
}

// Some zones put the clocks forward at midnight, so that day has no 00:00 and starts at 01:00. The
// week still starts at midnight on Monday, whichever day it's listed on
func TestValidateEntryListArgs_SkippedMidnight(t *testing.T) {
	week := entryListArgs{week: true}

	tests := []struct {
		name      string
		args      entryListArgs
		zone      string
		day       string
		wantStart string
	}{
		// 00:00 is skipped on Sunday 6 September
		{"today_santiago_day_before", entryListArgs{}, "America/Santiago", "2026-09-05", "2026-09-05T00:00:00-04:00"},
		{"today_santiago_same_day", entryListArgs{}, "America/Santiago", "2026-09-06", "2026-09-06T01:00:00-03:00"},
		{"today_santiago_day_after", entryListArgs{}, "America/Santiago", "2026-09-07", "2026-09-07T00:00:00-03:00"},
		{"week_santiago_day_before", week, "America/Santiago", "2026-09-05", "2026-08-31T00:00:00-04:00"},
		{"week_santiago_same_day", week, "America/Santiago", "2026-09-06", "2026-08-31T00:00:00-04:00"},
		{"week_santiago_day_after", week, "America/Santiago", "2026-09-07", "2026-09-07T00:00:00-03:00"},

		// 00:00 is skipped on Friday 24 April, so there are days left in the week after it
		{"today_cairo_day_before", entryListArgs{}, "Africa/Cairo", "2026-04-23", "2026-04-23T00:00:00+02:00"},
		{"today_cairo_same_day", entryListArgs{}, "Africa/Cairo", "2026-04-24", "2026-04-24T01:00:00+03:00"},
		{"today_cairo_day_after", entryListArgs{}, "Africa/Cairo", "2026-04-25", "2026-04-25T00:00:00+03:00"},
		{"week_cairo_day_before", week, "Africa/Cairo", "2026-04-23", "2026-04-20T00:00:00+02:00"},
		{"week_cairo_same_day", week, "Africa/Cairo", "2026-04-24", "2026-04-20T00:00:00+02:00"},
		{"week_cairo_day_after", week, "Africa/Cairo", "2026-04-25", "2026-04-20T00:00:00+02:00"},

		// 00:00 was skipped on Sunday 1 October 2023, so the day before is in another month
		{"today_asuncion_first_of_month", entryListArgs{}, "America/Asuncion", "2023-10-01", "2023-10-01T01:00:00-03:00"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatalf("LoadLocation(%q): %v", tc.zone, err)
			}
			now, err := time.ParseInLocation("2006-01-02 15:04", tc.day+" 12:00", loc)
			if err != nil {
				t.Fatalf("ParseInLocation(%q): %v", tc.day, err)
			}

			start, _, err := validateEntryListArgs(tc.args, now, loc)
			if err != nil {
				t.Fatalf("validateEntryListArgs(%+v) error = %v, want nil", tc.args, err)
			}

			if got := start.In(loc).Format(time.RFC3339); got != tc.wantStart {
				t.Errorf("start want %s, got %s", tc.wantStart, got)
			}
		})
	}
}

func TestValidateEntryListArgs_Error(t *testing.T) {
	now := time.Date(2026, 7, 10, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name     string
		args     entryListArgs
		wantCode clierr.ErrorCode
	}{
		// What counts as a date is covered by the ParseDate tests
		{"since_malformed", entryListArgs{since: "yesterday"}, clierr.InvalidTime},
		{"until_malformed", entryListArgs{until: "yesterday"}, clierr.InvalidTime},
		{"until_before_since", entryListArgs{since: "2026-07-02", until: "2026-07-01"}, clierr.Usage},
		// With no --since the list starts today, so an earlier --until can't match anything
		{"until_before_today", entryListArgs{until: "2026-07-09"}, clierr.Usage},
		// The dates are valid on their own, so it's --week that's refused
		{"week_and_since", entryListArgs{week: true, since: "2026-07-01"}, clierr.Usage},
		{"week_and_until", entryListArgs{week: true, until: "2026-07-10"}, clierr.Usage},
		{"week_since_and_until", entryListArgs{week: true, since: "2026-07-01", until: "2026-07-10"}, clierr.Usage},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := validateEntryListArgs(tc.args, now, time.UTC)

			var cliErr *clierr.Error
			if !errors.As(err, &cliErr) {
				t.Fatalf("validateEntryListArgs(%+v) error = %v, want *clierr.Error", tc.args, err)
			}
			if cliErr.Code != tc.wantCode {
				t.Errorf("error code want %q, got %q", tc.wantCode, cliErr.Code)
			}
		})
	}
}

func TestRun_List_Errors(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		wantCode clierr.ErrorCode
	}{
		{"extra_argument", []string{"list", "everything"}, clierr.Usage},
		// --output json comes first because flags after a bad one aren't parsed
		{"limit_not_a_number", []string{"--output", "json", "list", "--limit", "ten"}, clierr.Usage},
		// --limit must be at least 1 (DESIGN.md §8)
		{"limit_zero", []string{"list", "--limit", "0"}, clierr.Usage},
		{"limit_negative", []string{"list", "--limit", "-1"}, clierr.Usage},
		// Only dates are accepted, not the times --at takes (DESIGN.md §3.2)
		{"since_is_a_time", []string{"list", "--since", "2026-01-02T00:00:00Z"}, clierr.InvalidTime},
		{"until_is_a_time", []string{"list", "--until", "09:00"}, clierr.InvalidTime},
		{"until_before_since", []string{"list", "--since", "2026-01-02", "--until", "2026-01-01"}, clierr.Usage},
		{"week_and_since", []string{"list", "--week", "--since", "2026-01-01"}, clierr.Usage},
		// --task always needs a value (DESIGN.md §3.1), so it mustn't list every task's entries
		{"task_empty", []string{"list", "--task", ""}, clierr.Usage},
		{"project_empty", []string{"list", "--project", ""}, clierr.Usage},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TT_DB", filepath.Join(t.TempDir(), "test.db"))
			t.Setenv("TT_TIMEZONE", "UTC")

			code, stdout, stderr := runTT(t, tc.args...)
			if code != 2 {
				t.Fatalf("Run(%v) = %d, want 2 (stderr: %q)", tc.args, code, stderr)
			}
			if len(stdout) != 0 {
				t.Errorf("Run(%v) wrote to stdout on failure: %q", tc.args, stdout)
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
		})
	}
}
