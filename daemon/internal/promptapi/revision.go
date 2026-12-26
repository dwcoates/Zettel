package promptapi

import (
	"fmt"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// Ask is one revision asked for.
type Ask struct {
	// Row is the final response's row on the workspace's root feed.
	Row *frontendv1.FeedId
	// Words are the words highlighted in it.
	Words string
	// Said is what the user sent while they were highlighted.
	Said *conversationv1.UserSaid
}

// ErrNotRevisable refuses a revision of a row that is no settled final
// response.
var ErrNotRevisable = fmt.Errorf("the highlighted row is not a settled final response")
