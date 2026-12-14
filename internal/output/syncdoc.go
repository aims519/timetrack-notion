package output

import (
	"fmt"
	"io"
	"text/tabwriter"
	"time"
)

type SyncResultState string

const (
	SyncResultSynced  SyncResultState = "synced"
	SyncResultFailed  SyncResultState = "failed"
	SyncResultBlocked SyncResultState = "blocked"
)

type SyncErrorCode string

const (
	SyncErrorCodeRateLimited  SyncErrorCode = "rate_limited"
	SyncErrorCodeServerError  SyncErrorCode = "server_error"
	SyncErrorCodeTaskNotFound SyncErrorCode = "task_not_found"
	SyncErrorCodeRowMissing   SyncErrorCode = "row_missing"
	SyncErrorCodeBadRequest   SyncErrorCode = "bad_request"
)

type SyncResultError struct {
	Code    SyncErrorCode `json:"code"`
	Message string        `json:"message"`
}

// SyncResult. Build using the constructors below
type SyncResult struct {
	EntryID        string           `json:"entry_id"`
	State          SyncResultState  `json:"state"`
	Error          *SyncResultError `json:"error"`
	Label          string           `json:"-"`
	ElapsedMinutes *int             `json:"-"`
}

// NewSyncedResult returns a SyncResult with a 'synced' state using the provided entry, label and elapsed time details
func NewSyncedResult(entryID, label string, elapsedMinutes *int) SyncResult {
	return SyncResult{EntryID: entryID, State: SyncResultSynced, Error: nil, Label: label, ElapsedMinutes: elapsedMinutes}
}

// NewFailedResult returns a SyncResult with a 'failed' state using the provided entry, label, error code and message
func NewFailedResult(entryID, label string, errorCode SyncErrorCode, errorMessage string) SyncResult {
	return SyncResult{EntryID: entryID, State: SyncResultFailed, Error: &SyncResultError{Code: errorCode, Message: errorMessage}, Label: label}
}

// NewBlockedResult returns a SyncResult with a 'blocked' state using the provided entry, label, error code and message
func NewBlockedResult(entryID, label string, errorCode SyncErrorCode, errorMessage string) SyncResult {
	return SyncResult{EntryID: entryID, State: SyncResultBlocked, Error: &SyncResultError{Code: errorCode, Message: errorMessage}, Label: label}
}

type SyncSummaryCounts struct {
	Synced       int `json:"synced"`
	Failed       int `json:"failed"`
	Blocked      int `json:"blocked"`
	Waiting      int `json:"waiting"`
	StillBlocked int `json:"still_blocked"`
}

// SyncDoc is used in the `sync` command
type SyncDoc struct {
	BaseSchema
	Results []SyncResult      `json:"results"`
	Summary SyncSummaryCounts `json:"summary"`
	BaseWarnings
}

// NewSyncDoc constructs a SyncDoc with summary counts based on the SyncResults passed
func NewSyncDoc(r []SyncResult, waitingCount int, totalBlockedCount int, w []Warning) SyncDoc {
	// calculate summary values
	var synced, failed, blocked int
	for _, v := range r {
		switch v.State {
		case SyncResultSynced:
			synced++
		case SyncResultFailed:
			failed++
		case SyncResultBlocked:
			blocked++
		}
	}

	// still blocked means a blocked entry that wasn't blocked during the sync run
	stillBlockedCount := totalBlockedCount - blocked
	summary := SyncSummaryCounts{Synced: synced, Failed: failed, Blocked: blocked, Waiting: waitingCount, StillBlocked: stillBlockedCount}

	return SyncDoc{BaseSchema: BaseSchema{SchemaVersion}, Results: ensureNotNil(r), Summary: summary, Warnings: ensureNotNil(w)}
}

// WriteTable writes the table output for the SyncDoc using tabbed formatting
func (s SyncDoc) WriteTable(w io.Writer, loc *time.Location) error {
	tabW := tabwriter.NewWriter(w, 0, 0, 3, ' ', tabwriter.TabIndent)

	// synced
	for _, r := range s.Results {
		if r.State != SyncResultSynced {
			continue
		}

		var minutes int
		if r.ElapsedMinutes != nil {
			minutes = *r.ElapsedMinutes
		}
		_, _ = fmt.Fprintf(tabW, "%s\t%s\t%s\n", SyncResultSynced, r.Label, formatMinutes(minutes))
	}

	// failed
	for _, r := range s.Results {
		if r.State != SyncResultFailed {
			continue
		}

		_, _ = fmt.Fprintf(tabW, "%s\t%s\t%s\n", SyncResultFailed, r.Label, r.Error.Message)
	}

	// blocked
	for _, r := range s.Results {
		if r.State != SyncResultBlocked {
			continue
		}

		blockedHint := ""
		switch r.Error.Code {
		case SyncErrorCodeRowMissing:
			blockedHint = "; run 'tt sync --retry-blocked'"
		case SyncErrorCodeTaskNotFound:
			blockedHint = fmt.Sprintf("; run 'tt attach --entry %s'", formatShortID(r.EntryID))
		}

		_, _ = fmt.Fprintf(tabW, "%s\t%s\t%s%s\n", SyncResultBlocked, r.Label, r.Error.Message, blockedHint)
	}

	if s.Summary.Waiting > 0 {
		_, _ = fmt.Fprintf(tabW, "waiting\t%s without a task\n", formatPlural(s.Summary.Waiting, "entry", "entries"))
	}

	_, _ = fmt.Fprintf(tabW, "\nsynced %d · failed %d · blocked %d · waiting %d\n",
		s.Summary.Synced, s.Summary.Failed, s.Summary.Blocked, s.Summary.Waiting)

	if s.Summary.StillBlocked > 0 {
		_, _ = fmt.Fprintf(tabW, "%s still blocked, see 'tt status'\n", formatPlural(s.Summary.StillBlocked, "earlier entry", "earlier entries"))
	}

	return tabW.Flush()
}
