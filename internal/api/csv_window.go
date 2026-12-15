package api

import (
	"github.com/redhatinsights/ros-ocp-backend/internal/api/listoptions"
	"github.com/redhatinsights/ros-ocp-backend/internal/config"
)

// applyCSVPageWindow widens a list read to the whole CSV export and drops the
// request offset (#1172, extending #1028).
//
// The served contract is one sentence: `format=csv` streams the result set up to
// RECORD_LIMIT_CSV and ignores `offset`. The JSON page window must not leak into
// the export — before this, a caller that sent `?format=csv&offset=10` received
// a 20-row export starting at row 11, and a caller that sent neither received a
// 20-row export as if it were everything.
//
// It is one helper rather than five copies so a new list handler cannot inherit
// the branch and forget the offset; TestCSVExportsUseRecordLimitCSV accepts a
// call to this function as the window and checks its body once.
func applyCSVPageWindow(opts *listoptions.ListOptions) {
	if opts.Format == listoptions.ResponseFormatCSV {
		limit := config.GetConfig().RecordLimitCSV
		if limit <= 0 {
			limit = listoptions.MaxLimit
		}
		opts.Limit = limit
		opts.Offset = 0
	}
}
