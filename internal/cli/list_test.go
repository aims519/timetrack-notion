package cli

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// listOutput is the part of the list command's JSON output the Run tests check
type listOutput struct {
	Entries []struct {
		ID          string         `json:"id"`
		End         *string        `json:"end"`
		Description *string        `json:"description"`
		Task        *taskRefOutput `json:"task"`
	} `json:"entries"`
}

func runList(t *testing.T) listOutput {
	t.Helper()

	code, stdout, stderr := runTT(t, "list")
	if code != 0 {
		t.Fatalf("list = %d, want 0 (stderr: %q)", code, stderr)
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
