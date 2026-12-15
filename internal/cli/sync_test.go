package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aims519/timetrack-notion/internal/clierr"
	"github.com/gofrs/flock"
)

const (
	entriesQueryPath = "/data_sources/" + entriesDataSourceID + "/query"
	pagesPath        = "/pages"
)

func TestSyncLockFilePath(t *testing.T) {
	tests := []struct {
		name   string
		dbPath string
		want   string
	}{
		{name: "default_name", dbPath: "/home/u/.local/share/tt/tt.db", want: "/home/u/.local/share/tt/tt.db.lock"},
		{name: "custom_name", dbPath: "/tmp/dev/work.db", want: "/tmp/dev/work.db.lock"},
		{name: "no_extension", dbPath: "/tmp/dev/tt", want: "/tmp/dev/tt.lock"},
		{name: "relative", dbPath: "dev/tt.db", want: "dev/tt.db.lock"},
		{name: "bare_file", dbPath: "tt.db", want: "tt.db.lock"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.FromSlash(tc.dbPath)
			want := filepath.FromSlash(tc.want)

			got := syncLockFilePath(dbPath)
			if got != want {
				t.Errorf("syncLockFilePath(%q) = %q, want %q", dbPath, got, want)
			}
		})
	}
}

// checkErrorDocument fails the test unless a failed command wrote nothing to stdout and an
// error document with the wanted code to stderr
func checkErrorDocument(t *testing.T, stdout, stderr []byte, wantCode clierr.ErrorCode) {
	t.Helper()

	if len(stdout) != 0 {
		t.Errorf("wrote to stdout on failure: %q", stdout)
	}

	var doc struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(stderr, &doc); err != nil {
		t.Fatalf("unable to decode error document %q: %v", stderr, err)
	}
	if doc.Error.Code != string(wantCode) {
		t.Errorf("error code want %q, got %q", wantCode, doc.Error.Code)
	}
}

// checkBlockedCode fails the test unless the sync document has exactly one result, blocked with
// the wanted code
func checkBlockedCode(t *testing.T, stdout []byte, wantCode string) {
	t.Helper()

	var doc struct {
		Results []struct {
			State string `json:"state"`
			Error *struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(stdout, &doc); err != nil {
		t.Fatalf("unable to decode sync document %q: %v", stdout, err)
	}
	if len(doc.Results) != 1 {
		t.Fatalf("got %d results, want 1: %s", len(doc.Results), stdout)
	}
	r := doc.Results[0]
	if r.State != "blocked" || r.Error == nil || r.Error.Code != wantCode {
		t.Errorf("result = %s, want blocked with code %q", stdout, wantCode)
	}
}

func TestRun_Sync_Errors(t *testing.T) {
	tests := []struct {
		name      string
		connected bool
		held      bool // another process holds the sync lock
		wantExit  int
		wantCode  clierr.ErrorCode
	}{
		{name: "lock_free", connected: true, wantExit: 0},
		{name: "lock_held", connected: true, held: true, wantExit: 4, wantCode: clierr.SyncBusy},
		{name: "not_initialised", connected: false, wantExit: 5, wantCode: clierr.NotInitialised},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			if tc.connected {
				seedConnectedContext(t, dbPath)
			}

			if tc.held {
				// Built by hand rather than with syncLockFilePath, so the test
				// also checks the lock sits beside the TT_DB file (§6.5)
				holder := flock.New(dbPath + ".lock")
				locked, err := holder.TryLock()
				if err != nil || !locked {
					t.Fatalf("unable to hold lock for test: locked=%v, err=%v", locked, err)
				}
				t.Cleanup(func() { _ = holder.Unlock() })
			}

			// No responses: there's nothing to sync, so any request fails the test
			s, requested := fakeNotion(t, map[string]notionResponse{})

			code, stdout, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
			if code != tc.wantExit {
				t.Fatalf("sync = %d, want %d (stderr: %q)", code, tc.wantExit, stderr)
			}
			if paths := requested(); len(paths) != 0 {
				t.Errorf("sync requested %v, want no requests", paths)
			}

			if tc.wantExit != 0 {
				checkErrorDocument(t, stdout, stderr, tc.wantCode)
			}
		})
	}
}

// The token comes from NOTION_TOKEN only, and an empty one counts as unset (§9)
func TestRun_Sync_NoToken(t *testing.T) {
	tests := []struct {
		name  string
		token *string
	}{
		{name: "unset", token: nil},
		{name: "empty", token: ptr("")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			seedConnectedContext(t, dbPath)
			t.Setenv("TT_DB", dbPath)
			setNotionToken(t, tc.token)

			// runTT uses the live Notion URL, which is safe only because no token stops the
			// command before any request
			code, stdout, stderr := runTT(t, "sync")
			if code != 5 {
				t.Fatalf("sync = %d, want 5 (stderr: %q)", code, stderr)
			}
			checkErrorDocument(t, stdout, stderr, clierr.NoToken)
		})
	}
}

// A stopped entry with a task is created in Notion and no longer counts as pending
func TestRun_Sync_CreatesEntryPage(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	seedAttachTask(t, dbPath)

	s, requested := fakeNotion(t, map[string]notionResponse{
		entriesDataSourcePath: entriesLinkedTo("tasks-ds"),
		entriesQueryPath:      {http.StatusOK, `{"object": "list", "results": [], "has_more": false, "next_cursor": null}`},
		pagesPath:             {http.StatusOK, `{"object": "page", "id": "entry-page-1"}`},
	})

	steps := [][]string{
		{"start", "writing tests", "--task", attachTaskID, "--at", "2026-01-01T09:00:00Z"},
		{"stop", "--at", "2026-01-01T10:00:00Z"},
	}
	for _, args := range steps {
		code, _, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), args...)
		if code != 0 {
			t.Fatalf("%s = %d, want 0 (stderr: %q)", args[0], code, stderr)
		}
	}
	if got := runStatus(t).Counts.Pending; got != 1 {
		t.Fatalf("pending before sync = %d, want 1", got)
	}

	code, _, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
	if code != 0 {
		t.Fatalf("sync = %d, want 0 (stderr: %q)", code, stderr)
	}

	// The data source is checked, then the entry is looked up by Local ID and created (§6.2, §6.3)
	if got, want := requested(), []string{entriesDataSourcePath, entriesQueryPath, pagesPath}; !slices.Equal(got, want) {
		t.Errorf("sync requested %v, want %v", got, want)
	}
	if got := runStatus(t).Counts.Pending; got != 0 {
		t.Errorf("pending after sync = %d, want 0", got)
	}
}

// A rejected token, a missing entries data source or a rate limit stops the run as a failed
// command, and the entry stays pending for the next run (§6.3, §8)
func TestRun_Sync_AbortsRun(t *testing.T) {
	var (
		dataSourceOK  = entriesLinkedTo("tasks-ds")
		unauthorized  = notionResponse{http.StatusUnauthorized, `{"object": "error", "status": 401, "code": "unauthorized", "message": "API token is invalid."}`}
		notFoundError = notionResponse{http.StatusNotFound, `{"object": "error", "status": 404, "code": "object_not_found", "message": "Could not find data source."}`}
		badRequest    = notionResponse{http.StatusBadRequest, `{"object": "error", "status": 400, "code": "validation_error", "message": "Could not find property with name or id: Local ID"}`}
	)

	tests := []struct {
		name          string
		responses     map[string]notionResponse
		wantRequested []string
		wantExit      int
		wantCode      clierr.ErrorCode
	}{
		{
			// A bad token fails the data source check, before any entry
			name:          "access_denied",
			responses:     map[string]notionResponse{entriesDataSourcePath: unauthorized},
			wantRequested: []string{entriesDataSourcePath},
			wantExit:      5,
			wantCode:      clierr.AccessDenied,
		},
		{
			// Un-shared or deleted before the run (§6.3)
			name:          "data_source_not_found",
			responses:     map[string]notionResponse{entriesDataSourcePath: notFoundError},
			wantRequested: []string{entriesDataSourcePath},
			wantExit:      3,
			wantCode:      clierr.NotFound,
		},
		{
			// Trashed, which Notion still answers with a 200 (decision 25)
			name:          "data_source_in_trash",
			responses:     map[string]notionResponse{entriesDataSourcePath: entriesSchema(true, titleProperty("Title"), relationProperty("Task", "tasks-ds"))},
			wantRequested: []string{entriesDataSourcePath},
			wantExit:      3,
			wantCode:      clierr.NotFound,
		},
		{
			// Un-shared after the check, so the lookup is the first to see it
			name:          "data_source_gone_during_run",
			responses:     map[string]notionResponse{entriesDataSourcePath: dataSourceOK, entriesQueryPath: notFoundError},
			wantRequested: []string{entriesDataSourcePath, entriesQueryPath},
			wantExit:      3,
			wantCode:      clierr.NotFound,
		},
		{
			// The lookup is rejected, as when the Local ID property is missing, so every entry
			// would fail the same way
			name:          "lookup_rejected",
			responses:     map[string]notionResponse{entriesDataSourcePath: dataSourceOK, entriesQueryPath: badRequest},
			wantRequested: []string{entriesDataSourcePath, entriesQueryPath},
			wantExit:      2,
			wantCode:      clierr.Usage,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			seedAttachTask(t, dbPath)

			s, requested := fakeNotion(t, tc.responses)

			steps := [][]string{
				{"start", "writing tests", "--task", attachTaskID, "--at", "2026-01-01T09:00:00Z"},
				{"stop", "--at", "2026-01-01T10:00:00Z"},
			}
			for _, args := range steps {
				code, _, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), args...)
				if code != 0 {
					t.Fatalf("%s = %d, want 0 (stderr: %q)", args[0], code, stderr)
				}
			}

			code, stdout, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
			if code != tc.wantExit {
				t.Fatalf("sync = %d, want %d (stderr: %q)", code, tc.wantExit, stderr)
			}
			checkErrorDocument(t, stdout, stderr, tc.wantCode)

			if got := requested(); !slices.Equal(got, tc.wantRequested) {
				t.Errorf("sync requested %v, want %v", got, tc.wantRequested)
			}
			if got := runStatus(t).Counts.Pending; got != 1 {
				t.Errorf("pending after sync = %d, want 1", got)
			}
		})
	}
}

// When Notion can't be reached on the run's first request, the run stops as offline, and the error
// says how far it got: nothing synced and the entry still pending. A waiting entry isn't pending (§6.3, §8)
func TestRun_Sync_NotionUnreachable_ReturnsCounts(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	seedAttachTask(t, dbPath)

	// NewTestServer's in-memory network accepts every connection, even once the server is closed,
	// so this needs NewServer's real loopback listener to get a refusal
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request to a closed server: %s %s", r.Method, r.URL.Path)
	}))
	url, client := s.URL, s.Client()
	s.Close()

	steps := [][]string{
		{"start", "writing tests", "--task", attachTaskID, "--at", "2026-01-01T09:00:00Z"},
		{"stop", "--at", "2026-01-01T10:00:00Z"},
		{"start", "waiting for a task", "--at", "2026-01-01T11:00:00Z"},
	}
	for _, args := range steps {
		code, _, stderr := runAgainstNotion(t, dbPath, url, client, args...)
		if code != 0 {
			t.Fatalf("%s = %d, want 0 (stderr: %q)", args[0], code, stderr)
		}
	}

	code, stdout, stderr := runAgainstNotion(t, dbPath, url, client, "sync")
	if code != 6 {
		t.Fatalf("sync = %d, want 6 (stderr: %q)", code, stderr)
	}
	checkErrorDocument(t, stdout, stderr, clierr.Offline)
	checkOfflineCounts(t, stderr, 0, 1)
}

// Errors that could clear up are retried within the run, waiting in between: for as long as Notion
// asks after a 429, or a backoff after a 5xx. An entry that uses up its 5 attempts is failed, the
// run carries on to the next entry and exits 1, and the next plain sync tries it again (§6.3, §8)
func TestRun_Sync_RetriesTemporaryErrors(t *testing.T) {
	var (
		emptyQuery  = notionResponse{http.StatusOK, `{"object": "list", "results": [], "has_more": false, "next_cursor": null}`}
		rateLimited = notionResponse{http.StatusTooManyRequests, `{"object": "error", "status": 429, "code": "rate_limited", "message": "You have been rate limited."}`}
		serverError = notionResponse{http.StatusServiceUnavailable, `{"object": "error", "status": 503, "code": "service_unavailable", "message": "Notion is unavailable."}`}
	)

	tests := []struct {
		name        string
		response    notionResponse
		times       int // how often the first entry's create gets it before creates succeed
		wantExit    int
		wantResults []string
		wantSleeps  int
		// The wait Notion asked for, zero when the wait is a backoff, which is random
		wantSleep       time.Duration
		wantNextResults []string // the next plain sync's
	}{
		{name: "rate_limited_recovers", response: rateLimited, times: 1, wantExit: 0, wantResults: []string{"synced", "synced"}, wantSleeps: 1, wantSleep: retryAfter},
		{name: "rate_limited_fails", response: rateLimited, times: 5, wantExit: 1, wantResults: []string{"failed rate_limited", "synced"}, wantSleeps: 4, wantSleep: retryAfter, wantNextResults: []string{"synced"}},
		{name: "server_error_recovers", response: serverError, times: 1, wantExit: 0, wantResults: []string{"synced", "synced"}, wantSleeps: 1},
		{name: "server_error_fails", response: serverError, times: 5, wantExit: 1, wantResults: []string{"failed server_error", "synced"}, wantSleeps: 4, wantNextResults: []string{"synced"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			seedAttachTask(t, dbPath)

			s, _ := fakeNotionSequence(t, map[string][]notionResponse{
				entriesDataSourcePath: {entriesLinkedTo("tasks-ds")},
				entriesQueryPath:      {emptyQuery},
				pagesPath:             append(slices.Repeat([]notionResponse{tc.response}, tc.times), pageCreated("entry-page-1"), pageCreated("entry-page-2")),
			})
			seedStoppedEntries(t, dbPath, s.URL, s.Client(), 2)

			clock := &instantClock{}
			code, stdout, stderr := runWithClock(t, clock, dbPath, s.URL, s.Client(), "sync")
			if code != tc.wantExit {
				t.Fatalf("sync = %d, want %d (stderr: %q)", code, tc.wantExit, stderr)
			}
			if len(stderr) != 0 {
				t.Errorf("sync stderr = %q, want empty", stderr)
			}
			if got := syncResults(t, stdout); !slices.Equal(got, tc.wantResults) {
				t.Errorf("sync results = %q, want %q", got, tc.wantResults)
			}

			if len(clock.sleeps) != tc.wantSleeps {
				t.Errorf("sync waited %d times, want %d: %v", len(clock.sleeps), tc.wantSleeps, clock.sleeps)
			}
			for _, d := range clock.sleeps {
				if tc.wantSleep != 0 && d != tc.wantSleep {
					t.Errorf("sync waited %v, want %v", d, tc.wantSleep)
				}
			}

			code, stdout, stderr = runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
			if code != 0 {
				t.Fatalf("next sync = %d, want 0 (stderr: %q)", code, stderr)
			}
			if got := syncResults(t, stdout); !slices.Equal(got, tc.wantNextResults) {
				t.Errorf("next sync results = %q, want %q", got, tc.wantNextResults)
			}
		})
	}
}

// When the network goes down partway through a run, the third failure in a row stops it as offline.
// The error counts the entry already synced and the ones still pending, and the next sync picks up
// where it stopped (§6.3, §8)
func TestRun_Sync_OfflineMidRun_ReturnsCounts(t *testing.T) {
	emptyQuery := notionResponse{http.StatusOK, `{"object": "list", "results": [], "has_more": false, "next_cursor": null}`}

	dbPath := filepath.Join(t.TempDir(), "test.db")
	seedAttachTask(t, dbPath)

	// The first entry is looked up and created, then every lookup for the second one is dropped
	s, requested := fakeNotionSequence(t, map[string][]notionResponse{
		entriesDataSourcePath: {entriesLinkedTo("tasks-ds")},
		entriesQueryPath:      {emptyQuery, connectionDropped, connectionDropped, connectionDropped, emptyQuery},
		pagesPath:             {pageCreated("entry-page-1"), pageCreated("entry-page-2"), pageCreated("entry-page-3")},
	})
	seedStoppedEntries(t, dbPath, s.URL, s.Client(), 3)

	clock := &instantClock{}
	code, stdout, stderr := runWithClock(t, clock, dbPath, s.URL, s.Client(), "sync")
	if code != 6 {
		t.Fatalf("sync = %d, want 6 (stderr: %q)", code, stderr)
	}
	checkErrorDocument(t, stdout, stderr, clierr.Offline)
	checkOfflineCounts(t, stderr, 1, 2)
	if len(clock.sleeps) != 2 {
		t.Errorf("sync waited %d times, want 2, between the failures: %v", len(clock.sleeps), clock.sleeps)
	}
	want := slices.Concat([]string{entriesDataSourcePath}, slices.Repeat([]string{entriesQueryPath}, 4), []string{pagesPath})
	if got := requested(); !slices.Equal(got, want) {
		t.Errorf("sync requested %v, want %v", got, want)
	}

	code, stdout, stderr = runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
	if code != 0 {
		t.Fatalf("next sync = %d, want 0 (stderr: %q)", code, stderr)
	}
	if got, want := syncResults(t, stdout), []string{"synced", "synced"}; !slices.Equal(got, want) {
		t.Errorf("next sync results = %q, want %q", got, want)
	}
}

// pageCreated is Notion's answer to creating the page with the given ID
func pageCreated(id string) notionResponse {
	return notionResponse{http.StatusOK, fmt.Sprintf(`{"object": "page", "id": %q}`, id)}
}

// seedStoppedEntries records n entries on the cached task, an hour apart, ready to sync
func seedStoppedEntries(t *testing.T, dbPath, baseURL string, client *http.Client, n int) {
	t.Helper()

	start := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	for i := range n {
		at := start.Add(time.Duration(i) * time.Hour)
		steps := [][]string{
			{"start", fmt.Sprintf("entry %d", i+1), "--task", attachTaskID, "--at", at.Format(time.RFC3339)},
			{"stop", "--at", at.Add(30 * time.Minute).Format(time.RFC3339)},
		}
		for _, args := range steps {
			if code, _, stderr := runAgainstNotion(t, dbPath, baseURL, client, args...); code != 0 {
				t.Fatalf("%s entry %d = %d, want 0 (stderr: %q)", args[0], i+1, code, stderr)
			}
		}
	}
}

// syncResults returns each result in a sync document as its state, followed by its error code if
// it has one
func syncResults(t *testing.T, stdout []byte) []string {
	t.Helper()

	var doc struct {
		Results []struct {
			State string `json:"state"`
			Error *struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(stdout, &doc); err != nil {
		t.Fatalf("unable to decode sync document %q: %v", stdout, err)
	}

	var results []string
	for _, r := range doc.Results {
		result := r.State
		if r.Error != nil {
			result += " " + r.Error.Code
		}
		results = append(results, result)
	}
	return results
}

// checkOfflineCounts fails the test unless the error document's details have the wanted counts
func checkOfflineCounts(t *testing.T, stderr []byte, wantSynced, wantPending int) {
	t.Helper()

	var doc struct {
		Error struct {
			Details map[string]int `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(stderr, &doc); err != nil {
		t.Fatalf("unable to decode error document %q: %v", stderr, err)
	}
	if want := map[string]int{"synced": wantSynced, "pending": wantPending}; !maps.Equal(doc.Error.Details, want) {
		t.Errorf("error details = %v, want %v", doc.Error.Details, want)
	}
}

// A blocked entry is left alone by a plain sync, and retried by --retry-blocked: it syncs (exit 0)
// or is blocked again (exit 1) (§6.3, §8)
func TestRun_Sync_RetryBlocked(t *testing.T) {
	var (
		dataSourceOK  = entriesLinkedTo("tasks-ds")
		emptyQuery    = notionResponse{http.StatusOK, `{"object": "list", "results": [], "has_more": false, "next_cursor": null}`}
		notFoundError = notionResponse{http.StatusNotFound, `{"object": "error", "status": 404, "code": "object_not_found", "message": "Could not find object."}`}
		created       = notionResponse{http.StatusOK, `{"object": "page", "id": "entry-page-1"}`}
	)

	tests := []struct {
		name       string
		retry      notionResponse // the create when --retry-blocked runs
		wantExit   int
		wantState  string
		wantStatus int // blocked entries in tt status afterwards
	}{
		{name: "syncs", retry: created, wantExit: 0, wantState: "synced", wantStatus: 0},
		{name: "blocks_again", retry: notFoundError, wantExit: 1, wantState: "blocked", wantStatus: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			seedAttachTask(t, dbPath)

			// Every create is looked up first, and a 404 on a create checks the data source again
			s, requested := fakeNotionSequence(t, map[string][]notionResponse{
				entriesDataSourcePath: {dataSourceOK},
				entriesQueryPath:      {emptyQuery},
				pagesPath:             {notFoundError, tc.retry},
			})

			steps := [][]string{
				{"start", "writing tests", "--task", attachTaskID, "--at", "2026-01-01T09:00:00Z"},
				{"stop", "--at", "2026-01-01T10:00:00Z"},
			}
			for _, args := range steps {
				code, _, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), args...)
				if code != 0 {
					t.Fatalf("%s = %d, want 0 (stderr: %q)", args[0], code, stderr)
				}
			}

			code, stdout, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
			if code != 1 {
				t.Fatalf("first sync = %d, want 1 (stderr: %q)", code, stderr)
			}
			checkBlockedCode(t, stdout, "task_not_found")

			// Without the flag the blocked entry isn't synced, so Notion isn't asked at all
			before := len(requested())
			code, _, stderr = runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
			if code != 0 {
				t.Fatalf("plain sync = %d, want 0 (stderr: %q)", code, stderr)
			}
			if got := requested()[before:]; len(got) != 0 {
				t.Errorf("plain sync requested %v, want nothing", got)
			}

			code, stdout, stderr = runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync", "--retry-blocked")
			if code != tc.wantExit {
				t.Fatalf("sync --retry-blocked = %d, want %d (stderr: %q)", code, tc.wantExit, stderr)
			}
			if len(stderr) != 0 {
				t.Errorf("sync --retry-blocked stderr = %q, want empty", stderr)
			}

			var doc struct {
				Results []struct {
					State string `json:"state"`
				} `json:"results"`
			}
			if err := json.Unmarshal(stdout, &doc); err != nil {
				t.Fatalf("unable to decode sync document %q: %v", stdout, err)
			}
			if len(doc.Results) != 1 || doc.Results[0].State != tc.wantState {
				t.Errorf("results = %+v, want one %s entry", doc.Results, tc.wantState)
			}
			if got := runStatus(t).Counts.Blocked; got != tc.wantStatus {
				t.Errorf("blocked after sync --retry-blocked = %d, want %d", got, tc.wantStatus)
			}
		})
	}
}

// An entry whose row was trashed or deleted in Notion blocks a plain sync as row_missing (exit 1),
// and --retry-blocked gets the row back (exit 0): a trashed one is restored, with no lookup or
// create, and one deleted for good is looked up by Local ID and created again (§6.3, §8)
func TestRun_Sync_RetryBlocked_RowMissing(t *testing.T) {
	var (
		dataSourceOK  = entriesLinkedTo("tasks-ds")
		emptyQuery    = notionResponse{http.StatusOK, `{"object": "list", "results": [], "has_more": false, "next_cursor": null}`}
		notFoundError = notionResponse{http.StatusNotFound, `{"object": "error", "status": 404, "code": "object_not_found", "message": "Could not find object."}`}
		archived      = notionResponse{http.StatusBadRequest, `{"object": "error", "status": 400, "code": "validation_error", "message": "Can't edit block that is archived. You must unarchive the block before editing."}`}
		pageTrashed   = notionResponse{http.StatusOK, `{"object": "page", "id": "entry-page-1", "in_trash": true}`}
		restored      = notionResponse{http.StatusOK, `{"object": "page", "id": "entry-page-1", "in_trash": false}`}
		created       = notionResponse{http.StatusOK, `{"object": "page", "id": "entry-page-1"}`}
		recreated     = notionResponse{http.StatusOK, `{"object": "page", "id": "entry-page-2"}`}
		pagePath      = pagesPath + "/entry-page-1"
	)

	tests := []struct {
		name string
		page []notionResponse // the first row's answers, after it's created
		// Requests over all the syncs. Each run checks the data source once, and again after a 404
		wantChecks  int
		wantLookups int
		wantCreates int
	}{
		{
			name:       "trashed_restored",
			page:       []notionResponse{archived, pageTrashed, restored},
			wantChecks: 3, wantLookups: 1, wantCreates: 1,
		},
		{
			name:       "deleted_recreated",
			page:       []notionResponse{notFoundError, notFoundError, notFoundError, notFoundError},
			wantChecks: 5, wantLookups: 2, wantCreates: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			seedAttachTask(t, dbPath)

			s, requested := fakeNotionSequence(t, map[string][]notionResponse{
				entriesDataSourcePath: {dataSourceOK},
				entriesQueryPath:      {emptyQuery},
				pagesPath:             {created, recreated},
				pagePath:              tc.page,
			})

			// Synced once so the row's page ID is stored, then attached again so it's pending
			steps := [][]string{
				{"start", "writing tests", "--task", attachTaskID, "--at", "2026-01-01T09:00:00Z"},
				{"stop", "--at", "2026-01-01T10:00:00Z"},
				{"sync"},
				{"attach", attachTaskID},
			}
			for _, args := range steps {
				code, _, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), args...)
				if code != 0 {
					t.Fatalf("%s = %d, want 0 (stderr: %q)", args[0], code, stderr)
				}
			}

			code, stdout, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
			if code != 1 {
				t.Fatalf("plain sync = %d, want 1 (stderr: %q)", code, stderr)
			}
			checkBlockedCode(t, stdout, "row_missing")

			// The second retry has nothing left to sync, so it adds no requests to the counts below
			for i, wantResults := range []int{1, 0} {
				code, stdout, stderr = runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync", "--retry-blocked")
				if code != 0 {
					t.Fatalf("retry %d = %d, want 0 (stderr: %q)", i+1, code, stderr)
				}
				if len(stderr) != 0 {
					t.Errorf("retry %d stderr = %q, want empty", i+1, stderr)
				}

				var doc struct {
					Results []struct {
						State string `json:"state"`
					} `json:"results"`
				}
				if err := json.Unmarshal(stdout, &doc); err != nil {
					t.Fatalf("unable to decode sync document %q: %v", stdout, err)
				}
				if len(doc.Results) != wantResults {
					t.Fatalf("retry %d produced %d results, want %d", i+1, len(doc.Results), wantResults)
				}
				for _, r := range doc.Results {
					if r.State != "synced" {
						t.Errorf("retry %d result state = %q, want %q", i+1, r.State, "synced")
					}
				}
			}

			want := slices.Concat(
				slices.Repeat([]string{entriesDataSourcePath}, tc.wantChecks),
				slices.Repeat([]string{entriesQueryPath}, tc.wantLookups),
				slices.Repeat([]string{pagesPath}, tc.wantCreates),
				slices.Repeat([]string{pagePath}, len(tc.page)),
			)
			if got := requested(); !slices.Equal(got, want) {
				t.Errorf("requested %v, want %v", got, want)
			}
			if got := runStatus(t).Counts; got.Blocked != 0 || got.Pending != 0 {
				t.Errorf("status counts = %+v, want none blocked or pending", got)
			}
		})
	}
}

// A 404 on a create or update checks the data source again: gone stops the run, and found blocks
// only that entry, which exits 1 with the sync document and no error document (§6.3, §8)
func TestRun_Sync_PageNotFound_RechecksDataSource(t *testing.T) {
	var (
		dataSourceOK  = entriesLinkedTo("tasks-ds")
		emptyQuery    = notionResponse{http.StatusOK, `{"object": "list", "results": [], "has_more": false, "next_cursor": null}`}
		foundQuery    = notionResponse{http.StatusOK, `{"object": "list", "results": [{"object": "page", "id": "entry-page-1"}], "has_more": false, "next_cursor": null}`}
		notFoundError = notionResponse{http.StatusNotFound, `{"object": "error", "status": 404, "code": "object_not_found", "message": "Could not find object."}`}
		pageExists    = notionResponse{http.StatusOK, `{"object": "page", "id": "entry-page-1", "in_trash": false}`}
	)

	tests := []struct {
		name        string
		query       notionResponse // the lookup by Local ID decides create or update
		pagePath    string
		recheck     notionResponse
		wantExit    int
		wantCode    clierr.ErrorCode // the error document's code; none for exit 1 (sync_partial)
		wantPending int
		// An update's 404 with the data source fine retrieves the entry's page, on the same path, to
		// tell a row gone for good from a missing task (§6.1)
		retrieve    *notionResponse
		wantBlocked string // the blocked entry's code in the sync document, when the run carries on
	}{
		{name: "create_data_source_gone", query: emptyQuery, pagePath: pagesPath, recheck: notFoundError, wantExit: 3, wantCode: clierr.NotFound, wantPending: 1},
		// A create's 404 can only be the task, as the row doesn't exist yet
		{name: "create_data_source_fine", query: emptyQuery, pagePath: pagesPath, recheck: dataSourceOK, wantExit: 1, wantPending: 0, wantBlocked: "task_not_found"},
		{name: "update_data_source_gone", query: foundQuery, pagePath: pagesPath + "/entry-page-1", recheck: notFoundError, wantExit: 3, wantCode: clierr.NotFound, wantPending: 1},
		{name: "update_row_gone", query: foundQuery, pagePath: pagesPath + "/entry-page-1", recheck: dataSourceOK, wantExit: 1, wantPending: 0, retrieve: &notFoundError, wantBlocked: "row_missing"},
		{name: "update_task_gone", query: foundQuery, pagePath: pagesPath + "/entry-page-1", recheck: dataSourceOK, wantExit: 1, wantPending: 0, retrieve: &pageExists, wantBlocked: "task_not_found"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			seedAttachTask(t, dbPath)

			pageResponses := []notionResponse{notFoundError}
			if tc.retrieve != nil {
				pageResponses = append(pageResponses, *tc.retrieve)
			}
			s, requested := fakeNotionSequence(t, map[string][]notionResponse{
				entriesDataSourcePath: {dataSourceOK, tc.recheck},
				entriesQueryPath:      {tc.query},
				tc.pagePath:           pageResponses,
			})

			steps := [][]string{
				{"start", "writing tests", "--task", attachTaskID, "--at", "2026-01-01T09:00:00Z"},
				{"stop", "--at", "2026-01-01T10:00:00Z"},
			}
			for _, args := range steps {
				code, _, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), args...)
				if code != 0 {
					t.Fatalf("%s = %d, want 0 (stderr: %q)", args[0], code, stderr)
				}
			}

			code, stdout, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
			if code != tc.wantExit {
				t.Fatalf("sync = %d, want %d (stderr: %q)", code, tc.wantExit, stderr)
			}
			if tc.wantCode != "" {
				checkErrorDocument(t, stdout, stderr, tc.wantCode)
			} else if len(stderr) != 0 {
				t.Errorf("sync stderr = %q, want empty", stderr)
			}
			if tc.wantBlocked != "" {
				checkBlockedCode(t, stdout, tc.wantBlocked)
			}

			want := []string{entriesDataSourcePath, entriesDataSourcePath, entriesQueryPath, tc.pagePath}
			if tc.retrieve != nil {
				want = append(want, tc.pagePath)
			}
			if got := requested(); !slices.Equal(got, want) {
				t.Errorf("sync requested %v, want %v", got, want)
			}
			if got := runStatus(t).Counts.Pending; got != tc.wantPending {
				t.Errorf("pending after sync = %d, want %d", got, tc.wantPending)
			}
		})
	}
}

// A 400 on an update could be a trashed row, so the entry's page is retrieved, on the same path,
// without checking the data source again: trashed blocks the entry as row_missing, and otherwise
// the 400 stands as bad_request (§6.1). The run that blocks it exits 1 with no error document,
// and a later run, where it's only still blocked, exits 0 (§8)
func TestRun_Sync_UpdateRejected_RetrievesPage(t *testing.T) {
	var (
		dataSourceOK = entriesLinkedTo("tasks-ds")
		foundQuery   = notionResponse{http.StatusOK, `{"object": "list", "results": [{"object": "page", "id": "entry-page-1"}], "has_more": false, "next_cursor": null}`}
		archived     = notionResponse{http.StatusBadRequest, `{"object": "error", "status": 400, "code": "validation_error", "message": "Can't edit block that is archived. You must unarchive the block before editing."}`}
		pageTrashed  = notionResponse{http.StatusOK, `{"object": "page", "id": "entry-page-1", "in_trash": true}`}
		pageExists   = notionResponse{http.StatusOK, `{"object": "page", "id": "entry-page-1", "in_trash": false}`}
		pagePath     = pagesPath + "/entry-page-1"
	)

	tests := []struct {
		name        string
		retrieve    notionResponse
		wantBlocked string
	}{
		{name: "row_trashed", retrieve: pageTrashed, wantBlocked: "row_missing"},
		{name: "row_not_trashed", retrieve: pageExists, wantBlocked: "bad_request"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "test.db")
			seedAttachTask(t, dbPath)

			s, requested := fakeNotionSequence(t, map[string][]notionResponse{
				entriesDataSourcePath: {dataSourceOK},
				entriesQueryPath:      {foundQuery},
				pagePath:              {archived, tc.retrieve},
			})

			steps := [][]string{
				{"start", "writing tests", "--task", attachTaskID, "--at", "2026-01-01T09:00:00Z"},
				{"stop", "--at", "2026-01-01T10:00:00Z"},
				{"start", "waiting for a task", "--at", "2026-01-01T11:00:00Z"},
			}
			for _, args := range steps {
				code, _, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), args...)
				if code != 0 {
					t.Fatalf("%s = %d, want 0 (stderr: %q)", args[0], code, stderr)
				}
			}

			code, stdout, stderr := runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
			if code != 1 {
				t.Fatalf("sync = %d, want 1 (stderr: %q)", code, stderr)
			}
			if len(stderr) != 0 {
				t.Errorf("sync stderr = %q, want empty", stderr)
			}
			checkBlockedCode(t, stdout, tc.wantBlocked)
			checkSyncSummary(t, stdout, 1, 0)

			// The blocked row must not be retried or included in the next run's results.
			code, stdout, stderr = runAgainstNotion(t, dbPath, s.URL, s.Client(), "sync")
			if code != 0 {
				t.Fatalf("second sync = %d, want 0 (stderr: %q)", code, stderr)
			}
			checkSyncSummary(t, stdout, 0, 1)

			want := []string{entriesDataSourcePath, entriesQueryPath, pagePath, pagePath}
			if got := requested(); !slices.Equal(got, want) {
				t.Errorf("sync requested %v, want %v", got, want)
			}
			if got := runStatus(t).Counts.Pending; got != 0 {
				t.Errorf("pending after sync = %d, want 0", got)
			}
		})
	}
}

func checkSyncSummary(t *testing.T, stdout []byte, wantBlocked, wantStillBlocked int) {
	t.Helper()

	var doc struct {
		Results []json.RawMessage `json:"results"`
		Summary map[string]int    `json:"summary"`
	}
	if err := json.Unmarshal(stdout, &doc); err != nil {
		t.Fatalf("unable to decode sync document %q: %v", stdout, err)
	}
	if doc.Results == nil || len(doc.Results) != wantBlocked {
		t.Errorf("results = %v, want an array of %d results", doc.Results, wantBlocked)
	}
	want := map[string]int{"synced": 0, "failed": 0, "blocked": wantBlocked, "waiting": 1, "still_blocked": wantStillBlocked}
	if !maps.Equal(doc.Summary, want) {
		t.Errorf("summary = %v, want %v", doc.Summary, want)
	}
}
