// Package reddit imports Reddit account-data CSV exports and follows public subreddits.
package reddit

import "errors"

const batchSize = 100

// ErrEverySubredditFailed means no subreddit in a sync could be scanned.
var ErrEverySubredditFailed = errors.New("every subreddit failed")

type ImportOptions struct {
	RootDir string
	Me      string
}
type FileSummary struct {
	Filename                                      string
	Rows, Added, Unchanged, Malformed, MissingIDs int
	UnknownDates, UnknownSenders, MissingMedia    int
}
type ImportSummary struct {
	SourceID                                int64
	Files                                   []*FileSummary
	Unsupported                             []string
	Added, Unchanged, Malformed, MissingIDs int
}
