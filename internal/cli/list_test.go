package cli

import (
	"encoding/json"
	"path/filepath"
	"slices"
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
		Description *string        `json:"description"`
		Task        *taskRefOutput `json:"task"`
	} `json:"entries"`
	Truncated bool `json:"truncated"`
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
	if got := runList(t); got.Entries == nil || len(got.Entries) != 0 {
		t.Errorf("entries want an empty array, got %v", got.Entries)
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

// Each flag reaches the store, alone and together. Which entries a filter matches, and when a
// limit truncates, are covered by the store tests
func TestRun_List_Flags(t *testing.T) {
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
		name          string
		flags         []string
		want          []string
		wantTruncated bool
	}{
		{name: "no_flags", want: []string{"synced", "pending", "unattached"}},
		{name: "unattached", flags: []string{"--unattached"}, want: []string{"unattached"}},
		{name: "unsynced", flags: []string{"--unsynced"}, want: []string{"pending", "unattached"}},
		{name: "both", flags: []string{"--unattached", "--unsynced"}, want: []string{"unattached"}},
		{name: "limit", flags: []string{"--limit", "2"}, want: []string{"synced", "pending"}, wantTruncated: true},
		{name: "limit_same_as_matching", flags: []string{"--limit", "3"}, want: []string{"synced", "pending", "unattached"}},
		{name: "limit_with_filter", flags: []string{"--unsynced", "--limit", "1"}, want: []string{"pending"}, wantTruncated: true},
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
			if got.Truncated != tc.wantTruncated {
				t.Errorf("list %v truncated want %v, got %v", tc.flags, tc.wantTruncated, got.Truncated)
			}
		})
	}
}

func TestRun_List_Errors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"extra_argument", []string{"list", "everything"}},
		// --output json comes first because flags after a bad one aren't parsed
		{"limit_not_a_number", []string{"--output", "json", "list", "--limit", "ten"}},
		// --limit must be at least 1 (DESIGN.md §8)
		{"limit_zero", []string{"list", "--limit", "0"}},
		{"limit_negative", []string{"list", "--limit", "-1"}},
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
			if doc.Error.Code != string(clierr.Usage) {
				t.Errorf("error code want %q, got %q", clierr.Usage, doc.Error.Code)
			}
		})
	}
}
