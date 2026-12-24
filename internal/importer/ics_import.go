package importer

import (
	"context"
	"fmt"
	"os"

	"go.kenn.io/msgvault/internal/store"
)

type ICSImportSummary struct {
	store.ICalendarImportSummary

	Skipped []error
}

// ImportICS archives a local calendar export under a stable caller-chosen source.
func ImportICS(ctx context.Context, st *store.Store, path, identifier string) (*ICSImportSummary, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read ICS file: %w", err)
	}
	prepared, skipped, err := store.PrepareICalendar(raw)
	if err != nil {
		return nil, err
	}
	result := &ICSImportSummary{Skipped: skipped}
	if len(prepared) == 0 && len(skipped) > 0 {
		return result, nil
	}
	source, err := st.GetOrCreateSourceContext(ctx, "ics", identifier)
	if err != nil {
		return nil, fmt.Errorf("create ICS source: %w", err)
	}
	result.ICalendarImportSummary, err = st.PersistICalendarContext(ctx, source.ID, prepared)
	if err != nil {
		return nil, err
	}
	return result, nil
}
