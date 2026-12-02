package mexc

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/common"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
)

// GetAnnouncements retrieves the venue's announcements. language defaults to en-US on the venue, page
// to 1 and limit to 20; limit is at most 100 and must be a multiple of 5.
func (e *Exchange) GetAnnouncements(ctx context.Context, language string, page, limit int64) ([]*AnnouncementPage, error) {
	if limit < 0 || limit > 100 || limit%5 != 0 {
		return nil, fmt.Errorf("%w: %d, must be a multiple of 5 up to 100", errInvalidPaginationLimit, limit)
	}
	params := url.Values{}
	if language != "" {
		params.Set("language", language)
	}
	if page > 0 {
		params.Set("page", strconv.FormatInt(page, 10))
	}
	if limit > 0 {
		params.Set("limit", strconv.FormatInt(limit, 10))
	}
	var resp *AnnouncementsResponse
	if err := e.SendHTTPRequest(ctx, exchange.RestSpot, announcementsEPL, http.MethodGet, "announcements", params, nil, &resp); err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, common.ErrNoResponse
	}
	// A rejected parameter, such as a language the venue does not serve, is answered with HTTP 200, a non-zero code and no data
	if resp.Code != 0 {
		return nil, fmt.Errorf("%w: code %d: %s", errAnnouncementsRejected, resp.Code, resp.Message)
	}
	return resp.Data, nil
}
