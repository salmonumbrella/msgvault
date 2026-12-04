package wechat

import (
	"context"
	"time"
)

// CallObservation records only what a WechatExporter call placeholder proves.
// Details such as duration, outcome, modality, attendance, recordings, and a
// complete participant list are intentionally absent because the export does
// not provide them.
type CallObservation struct {
	Conversation string
	Sender       string
	SentAt       time.Time
	SourceID     string
	Placeholder  string
}

// ParseCallObservations reads call placeholders without importing ordinary
// chat messages or writing to the archive.
func ParseCallObservations(ctx context.Context, path, timezone string) ([]CallObservation, error) {
	rows, err := ParsePath(ctx, path, timezone)
	if err != nil {
		return nil, err
	}

	observations := make([]CallObservation, 0)
	for ordinal, row := range rows {
		if !row.Call {
			continue
		}
		sourceID := row.SourceID
		if !row.sourceIDExplicit {
			sourceID = stableObservationID(row, ordinal)
		}
		observations = append(observations, CallObservation{
			Conversation: row.Conversation,
			Sender:       row.Sender,
			SentAt:       row.SentAt,
			SourceID:     sourceID,
			Placeholder:  row.Body,
		})
	}
	return observations, nil
}
