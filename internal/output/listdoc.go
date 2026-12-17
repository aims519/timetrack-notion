package output

import (
	"fmt"
	"io"
	"text/tabwriter"
	"time"
)

// MaxEntryDescriptionLength is the maximum length of an entry description displayed in
// the entry list table view, unless the --wide flag is set to true
const MaxEntryDescriptionLength = 100

// ListDoc is used in the list command
type ListDoc struct {
	BaseSchema
	Entries      []Entry `json:"entries"`
	TotalMinutes int     `json:"total_minutes"`
	Truncated    bool    `json:"truncated"`
	Wide         bool    `json:"-"`
	BaseWarnings
}

// NewListDoc constructs a ListDoc object using the provided entries and other metadata
func NewListDoc(entries []Entry, totalMinutes int, truncated bool, wide bool, w []Warning) ListDoc {
	return ListDoc{BaseSchema: BaseSchema{SchemaVersion}, Entries: ensureNotNil(entries), TotalMinutes: totalMinutes, Truncated: truncated, Wide: wide, Warnings: ensureNotNil(w)}
}

// WriteTable writes the tabular output for a ListDoc
func (l ListDoc) WriteTable(w io.Writer, loc *time.Location) error {
	tabW := tabwriter.NewWriter(w, 0, 0, 3, ' ', tabwriter.TabIndent)
	_, _ = fmt.Fprintf(tabW, "ID\tDescription\tTask\tState\tStart\tEnd\n")

	for _, e := range l.Entries {
		label := formatEntryLabel(e)
		if chars := []rune(label); !l.Wide && len(chars) > MaxEntryDescriptionLength {
			label = string(chars[:MaxEntryDescriptionLength])
		}

		taskLabel := "-"
		if e.Task != nil {
			taskLabel = formatTaskLabel(*e.Task)
		}

		startFormatted := e.Start.t.In(loc).Format(localDateTimeFormat)

		endFormatted := "-"
		if e.End != nil {
			endFormatted = (*e.End).t.In(loc).Format(localDateTimeFormat)
		}

		_, _ = fmt.Fprintf(tabW, "%s\t%s\t%s\t%s\t%s\t%s\n", e.ID, label, taskLabel, e.SyncState, startFormatted, endFormatted)
	}

	return tabW.Flush()
}
