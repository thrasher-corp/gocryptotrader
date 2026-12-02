package mexc

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
)

func TestGetAnnouncements(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodGet,
			path:   "/api/v3/announcements",
			query:  url.Values{"language": {"en-US"}, "page": {"2"}, "limit": {"5"}},
			body:   `{"data":[{"details":[{"title":"t","url":"https://www.mexc.com/announcements/article/a","postTime":1790090755000,"language":"en-US"}],"totalPage":5549}],"code":0,"msg":"success"}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				pages, err := e.GetAnnouncements(ctx, "en-US", 2, 5)
				require.NoError(t, err, "GetAnnouncements must not error")
				require.Len(t, pages, 1, "the announcement page must be decoded")
				assert.Equal(t, 5549.0, pages[0].TotalPage.Float64(), "TotalPage should be decoded")
				require.Len(t, pages[0].Details, 1, "the announcement must be decoded")
				assert.Equal(t, int64(1790090755000), pages[0].Details[0].PostTime.Time().UnixMilli(), "PostTime should be decoded")
			},
			live: func(ctx context.Context, t *testing.T) {
				t.Helper()
				pages, err := e.GetAnnouncements(ctx, "en-US", 1, 5)
				require.NoError(t, err, "GetAnnouncements must not error")
				require.NotEmpty(t, pages, "the announcement page must be decoded")
				assert.Positive(t, pages[0].TotalPage.Float64(), "TotalPage should be decoded")
				for _, d := range pages[0].Details {
					assert.NotEmpty(t, d.Title, "Title should be decoded")
					assert.False(t, d.PostTime.Time().IsZero(), "PostTime should be decoded")
				}
			},
		})
	})

	t.Run("invalid limit is refused", func(t *testing.T) {
		t.Parallel()
		e := newUnsentTestExchange(t)
		for _, limit := range []int64{-5, 7, 105} {
			_, err := e.GetAnnouncements(t.Context(), "", 0, limit)
			assert.ErrorIsf(t, err, errInvalidPaginationLimit, "GetAnnouncements should refuse a limit of %d", limit)
		}
	})

	// Reports the error MEXC answers a rejected parameter with. A language it does not serve, such as "en", is
	// answered with HTTP 200, code 600 and no data, which read as no announcements.
	t.Run("rejected parameters are reported", func(t *testing.T) {
		t.Parallel()
		for reply, want := range map[string]error{
			`{"code":600,"msg":"参数错误","timestamp":1791247877244,"traceId":"6ac446051b222c364f7f61b96737336f"}`: errAnnouncementsRejected,
			`null`: common.ErrNoResponse,
		} {
			ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(reply))
			}))
			pages, err := ex.GetAnnouncements(t.Context(), "en", 1, 5)
			require.ErrorIsf(t, err, want, "a reply of %s must be reported", reply)
			assert.Nilf(t, pages, "no announcements should be returned for %s", reply)
		}
	})
}
