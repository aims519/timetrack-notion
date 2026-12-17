package output

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestListDoc_Marshal_AllKeysPresentWithValues(t *testing.T) {
	tests := []struct {
		name         string
		totalMinutes int
		truncated    bool
	}{
		// Zero values must still be written, not omitted
		{"zero_values", 0, false},
		{"set_values", 95, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc := NewListDoc([]Entry{newTestEntry()}, tc.totalMinutes, tc.truncated, false, nil)

			resultsMap := marshalAndDecodeDoc(t, doc)

			if value, ok := resultsMap["schema_version"]; !ok || value != float64(1) {
				t.Errorf("Got schema_version = %v (present: %v), want %v", value, ok, 1)
			}

			if value, ok := resultsMap["total_minutes"]; !ok || value != float64(tc.totalMinutes) {
				t.Errorf("Got total_minutes = %v (present: %v), want %v", value, ok, tc.totalMinutes)
			}

			if value, ok := resultsMap["truncated"]; !ok || value != tc.truncated {
				t.Errorf("Got truncated = %v (present: %v), want %v", value, ok, tc.truncated)
			}

			if _, ok := resultsMap["warnings"].([]any); !ok {
				t.Errorf("Got warnings = %v, want an array", resultsMap["warnings"])
			}

			if len(resultsMap) != 5 {
				t.Errorf("Got %d keys, want 5: %v", len(resultsMap), resultsMap)
			}
		})
	}
}

func TestListDoc_Marshal_Entries_AlwaysAnArray(t *testing.T) {
	tests := []struct {
		name    string
		entries []Entry
		wantLen int
	}{
		{"nil", nil, 0},
		{"empty", []Entry{}, 0},
		{"two_entries", []Entry{newTestEntry(), newTestEntry()}, 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc := NewListDoc(tc.entries, 0, false, false, nil)

			resultsMap := marshalAndDecodeDoc(t, doc)

			// A JSON null would decode to a nil any, so this also fails for null
			entries, ok := resultsMap["entries"].([]any)
			if !ok {
				t.Fatalf("Got entries = %v, want an array", resultsMap["entries"])
			}

			if len(entries) != tc.wantLen {
				t.Errorf("Got %d entries, want %d: %v", len(entries), tc.wantLen, entries)
			}
		})
	}
}

func TestListDoc_Marshal_Entries_PlainEntryObjectsInOrder(t *testing.T) {
	first := newTestEntry()
	second := newTestEntry()
	second.ID = "5678"

	doc := NewListDoc([]Entry{first, second}, 0, false, false, nil)

	resultsMap := marshalAndDecodeDoc(t, doc)

	entries, ok := resultsMap["entries"].([]any)
	if !ok {
		t.Fatalf("Got entries = %v, want an array", resultsMap["entries"])
	}

	// The list is already in order; the document must not reorder it
	wantIDs := []string{"1234", "5678"}
	if len(entries) != len(wantIDs) {
		t.Fatalf("Got %d entries, want %d: %v", len(entries), len(wantIDs), entries)
	}

	for i, wantID := range wantIDs {
		// Each item decodes as its own any, so assert it to an object first
		item, ok := entries[i].(map[string]any)
		if !ok {
			t.Fatalf("Got entries[%d] = %v, want an object", i, entries[i])
		}

		if value, ok := item["id"]; !ok || value != wantID {
			t.Errorf("Got entries[%d].id = %v, want %q", i, value, wantID)
		}

		// A wrapped document here would mean items are EntryDocs rather than Entries
		for _, key := range []string{"schema_version", "entry", "warnings"} {
			if _, found := item[key]; found {
				t.Errorf("entries[%d] should not have a %s key", i, key)
			}
		}
	}
}

func TestListDoc_WriteTable_WritesExpectedOutput(t *testing.T) {
	// An hour ahead of UTC, so a time left in UTC shows up as an hour out
	loc := time.FixedZone("UTC+1", 60*60)
	description := "writing tests"
	end := NewUTCTime(time.Date(2026, 1, 1, 10, 30, 0, 0, time.UTC))

	stopped := Entry{ID: "1234", Start: NewUTCTime(time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)), End: &end, Description: &description, SyncState: "synced"}
	running := Entry{ID: "5678", Start: NewUTCTime(time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC)), SyncState: "pending"}
	attached := stopped
	attached.Task = &TaskRef{PageID: "1111111111111111111111111a123456", ShortID: "123456", Name: "Entry command"}

	// want holds the lines without their trailing newlines, as in the status table test
	tests := []struct {
		name    string
		entries []Entry
		want    []string
	}{
		{"no_entries", nil, []string{
			`ID   Description   Task   State   Start   End`,
		}},
		{"stopped", []Entry{stopped}, []string{
			`ID     Description     Task   State    Start              End`,
			`1234   writing tests   -      synced   2026-01-01 10:00   2026-01-01 11:30`,
		}},
		// A running entry has no end time, and must not stop the others being listed
		{"stopped_and_running", []Entry{stopped, running}, []string{
			`ID     Description        Task   State     Start              End`,
			`1234   writing tests      -      synced    2026-01-01 10:00   2026-01-01 11:30`,
			`5678   (no description)   -      pending   2026-01-01 12:00   -`,
		}},
		{"attached_and_unattached", []Entry{attached, running}, []string{
			`ID     Description        Task                            State     Start              End`,
			`1234   writing tests      "Entry command" [task 123456]   synced    2026-01-01 10:00   2026-01-01 11:30`,
			`5678   (no description)   -                               pending   2026-01-01 12:00   -`,
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc := NewListDoc(tc.entries, 0, false, false, nil)
			w := &bytes.Buffer{}

			if err := doc.WriteTable(w, loc); err != nil {
				t.Fatalf("WriteTable() error = %v", err)
			}

			if got, want := w.String(), strings.Join(tc.want, "\n")+"\n"; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// Descriptions are cut to a number of characters, not bytes, so text in any language is cut at the
// same length and never partway through a character
func TestListDoc_WriteTable_Description(t *testing.T) {
	const limit = MaxEntryDescriptionLength

	tests := []struct {
		name        string
		description string
		wide        bool
		want        string
	}{
		{"short", "writing tests", false, "writing tests"},
		{"same_as_limit", strings.Repeat("x", limit), false, strings.Repeat("x", limit)},
		{"one_over_limit", strings.Repeat("x", limit) + "y", false, strings.Repeat("x", limit)},
		{"accented_same_as_limit", strings.Repeat("é", limit), false, strings.Repeat("é", limit)},
		{"accented_over_limit", "x" + strings.Repeat("é", limit), false, "x" + strings.Repeat("é", limit-1)},
		{"japanese_same_as_limit", strings.Repeat("日", limit), false, strings.Repeat("日", limit)},
		{"japanese_over_limit", strings.Repeat("日", limit+1), false, strings.Repeat("日", limit)},
		{"emoji_over_limit", strings.Repeat("🎉", limit+1), false, strings.Repeat("🎉", limit)},

		{"wide_short", "writing tests", true, "writing tests"},
		{"wide_over_limit", strings.Repeat("x", limit+50), true, strings.Repeat("x", limit+50)},
		{"wide_japanese_over_limit", strings.Repeat("日", limit+50), true, strings.Repeat("日", limit+50)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			entry := newTestEntry()
			entry.Description = &tc.description
			doc := NewListDoc([]Entry{entry}, 0, false, tc.wide, nil)
			w := &bytes.Buffer{}

			if err := doc.WriteTable(w, time.UTC); err != nil {
				t.Fatalf("WriteTable() error = %v", err)
			}

			// The row is the second line, and at least 3 spaces separate its columns
			lines := strings.Split(w.String(), "\n")
			if len(lines) < 2 {
				t.Fatalf("table want a header and a row, got %q", w.String())
			}
			columns := strings.SplitN(lines[1], "   ", 3)
			if len(columns) != 3 {
				t.Fatalf("row want at least 3 columns, got %q", lines[1])
			}

			if got := columns[1]; got != tc.want {
				t.Errorf("description want %d characters %q, got %d characters %q",
					utf8.RuneCountInString(tc.want), tc.want, utf8.RuneCountInString(got), got)
			}
		})
	}
}

// Wide only changes the table: it isn't part of the JSON, which always has descriptions in full (§8)
func TestListDoc_Marshal_WideNotInOutput(t *testing.T) {
	description := strings.Repeat("x", MaxEntryDescriptionLength+50)

	for _, wide := range []bool{false, true} {
		t.Run(fmt.Sprintf("wide_%v", wide), func(t *testing.T) {
			entry := newTestEntry()
			entry.Description = &description
			doc := NewListDoc([]Entry{entry}, 0, false, wide, nil)

			resultsMap := marshalAndDecodeDoc(t, doc)

			want := []string{"entries", "schema_version", "total_minutes", "truncated", "warnings"}
			if got := slices.Sorted(maps.Keys(resultsMap)); !slices.Equal(got, want) {
				t.Errorf("Got keys %v, want %v", got, want)
			}

			entries, ok := resultsMap["entries"].([]any)
			if !ok || len(entries) != 1 {
				t.Fatalf("Got entries = %v, want 1 entry", resultsMap["entries"])
			}
			item, ok := entries[0].(map[string]any)
			if !ok {
				t.Fatalf("Got entries[0] = %v, want an object", entries[0])
			}
			if item["description"] != description {
				t.Errorf("Got description %v, want all %d characters", item["description"], len(description))
			}
		})
	}
}
