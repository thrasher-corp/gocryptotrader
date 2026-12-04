package mexc

import (
	"github.com/thrasher-corp/gocryptotrader/types"
)

// AnnouncementsResponse is the announcements reply. A rejected request is answered with a non-zero code, its reason in
// msg and no data.
type AnnouncementsResponse struct {
	Code    int64               `json:"code"`
	Message string              `json:"msg"`
	Data    []*AnnouncementPage `json:"data"`
}

// AnnouncementPage is one page of venue announcements
type AnnouncementPage struct {
	TotalPage types.Number   `json:"totalPage"`
	Details   []Announcement `json:"details"`
}

// Announcement is a venue announcement
type Announcement struct {
	Title    string     `json:"title"`
	URL      string     `json:"url"`
	Language string     `json:"language"`
	PostTime types.Time `json:"postTime"`
}
