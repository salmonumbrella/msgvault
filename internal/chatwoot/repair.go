package chatwoot

import (
	"context"

	"go.kenn.io/msgvault/internal/rederive"
	"go.kenn.io/msgvault/internal/store"
)

func init() {
	rederive.Register(SourceType, "v1", repairSent)
}

func repairSent(ctx context.Context, st *store.Store, sourceID int64, _ func(string)) (*rederive.Summary, error) {
	changed, err := st.MarkChatwootUnsent(ctx, sourceID)
	return &rederive.Summary{MessagesScanned: changed, MessageMetadataRewritten: changed}, err
}
