package imessage

import "go.kenn.io/msgvault/internal/testutil/imessageblob"

type originalParts = imessageblob.OriginalParts
type editHistory = imessageblob.EditHistory

const streamtypedPrefix = imessageblob.StreamtypedPrefix

var (
	revisionBlob           = imessageblob.RevisionBlob
	makeStreamtypedBlob    = imessageblob.Streamtyped
	makeAttributedBodyBlob = imessageblob.AttributedBody
)
