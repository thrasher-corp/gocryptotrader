package mexc

import (
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetAnnouncements(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetAnnouncements(t.Context(), "en-US", 2, 5)
		require.NoError(t, err, "GetAnnouncements must not error")
		if !mockTests {
			require.Len(t, result, 1, "the venue must answer with one page")
			require.NotNil(t, result[0], "the page must be decoded")
			assert.GreaterOrEqual(t, result[0].TotalPage.Float64(), 2.0, "the venue should count at least the page asked for")
			require.Len(t, result[0].Details, 5, "the page must hold the 5 announcements asked for")
			for i, d := range result[0].Details {
				assert.NotEmpty(t, d.Title, "every announcement should carry its title")
				assert.Equal(t, "en-US", d.Language, "every announcement should be in the language asked for")
				assert.Truef(t, strings.HasPrefix(d.URL, "https://www.mexc.com/"), "%s should link to the venue's site", d.URL)
				assert.WithinRange(t, d.PostTime.Time(), time.Date(2018, time.January, 1, 0, 0, 0, 0, time.UTC), time.Now().Add(10*time.Second), "every announcement should be posted between the venue's launch and the call")
				if i > 0 {
					assert.False(t, d.PostTime.Time().After(result[0].Details[i-1].PostTime.Time()), "the announcements should be listed newest first")
				}
			}
			return
		}
		const article = "https://www.mexc.com/announcements/article/"
		exp := []*AnnouncementPage{{
			TotalPage: 5730,
			Details: []Announcement{
				{
					Title:    "MEXC to List 奶蛙USDT Futures in Innovation Zone on Dec 2, 2026, 12:00 (UTC)",
					URL:      article + "mexc-to-list-奶蛙usdt-futures-in-innovation-zone-on-dec-2-2026-12-17827791540065",
					Language: "en-US",
					PostTime: types.Time(time.UnixMilli(1796212373000)),
				},
				{
					Title:    "Maximum Leverage Adjusted for GOLD(XAU)USDT, GOLD(XAUT)USDT And SILVER(XAG)USDT Futures [Dec 4, 2026 (UTC)]",
					URL:      article + "maximum-leverage-adjusted-for-gold-xau-usdt-gold-xaut-usdt-and-silver-xag-usdt-futures-dec-4-2026-utc-17827791540064",
					Language: "en-US",
					PostTime: types.Time(time.UnixMilli(1796211617000)),
				},
				{
					Title:    "Maximum Leverage Adjusted for MEMEUSDT Futures [Dec 2, 2026, 11:10 (UTC)]",
					URL:      article + "maximum-leverage-adjusted-for-memeusdt-futures-dec-2-2026-11-17827791540063",
					Language: "en-US",
					PostTime: types.Time(time.UnixMilli(1796210147000)),
				},
				{
					Title:    "First in Market: MEXC to List JEM and FOXCONN Stock Futures on TBD",
					URL:      article + "first-in-market-17827791540062",
					Language: "en-US",
					PostTime: types.Time(time.UnixMilli(1796207218000)),
				},
				{
					Title:    "MEXC Announcement on ST Warning (December 2026)",
					URL:      article + "mexc-announcement-on-st-warning-december-2026-17827791540061",
					Language: "en-US",
					PostTime: types.Time(time.UnixMilli(1796205817000)),
				},
			},
		}}
		assert.Equal(t, exp, result, "GetAnnouncements should decode the recorded page")
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			language    string
			page, limit uint64
			want        url.Values
		}{
			{name: "every field", language: "en-US", page: 2, limit: 5, want: url.Values{"language": {"en-US"}, "page": {"2"}, "limit": {"5"}}},
			{name: "a language alone", language: "en-US", want: url.Values{"language": {"en-US"}}},
			{name: "no field", want: url.Values{}},
			{name: "a page at or above 2^63", page: math.MaxUint64, want: url.Values{"page": {"18446744073709551615"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				marketDataTestSentRequest(t, `{"data":[],"code":0,"msg":"success"}`, func(ex *Exchange) error {
					_, err := ex.GetAnnouncements(t.Context(), tc.language, tc.page, tc.limit)
					return err
				}, "/api/v3/announcements", tc.want)
			})
		}
	})

	t.Run("limits", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			limit uint64
			err   error
			want  url.Values
		}{
			{name: "0 sends no limit", want: url.Values{}},
			{name: "5, the smallest, is sent", limit: 5, want: url.Values{"limit": {"5"}}},
			{name: "6, one above a multiple of 5, is refused", limit: 6, err: errInvalidPaginationLimit},
			{name: "7, not a multiple of 5, is refused", limit: 7, err: errInvalidPaginationLimit},
			{name: "100, the largest, is sent", limit: 100, want: url.Values{"limit": {"100"}}},
			{name: "105, above 100, is refused", limit: 105, err: errInvalidPaginationLimit},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if tc.err != nil {
					_, err := newUnsentTestExchange(t).GetAnnouncements(t.Context(), "", 0, tc.limit)
					assert.ErrorIsf(t, err, tc.err, "GetAnnouncements should refuse a limit of %d", tc.limit)
					return
				}
				marketDataTestSentRequest(t, `{"data":[],"code":0,"msg":"success"}`, func(ex *Exchange) error {
					_, err := ex.GetAnnouncements(t.Context(), "", 0, tc.limit)
					return err
				}, "/api/v3/announcements", tc.want)
			})
		}
	})

	// Reports the error MEXC answers a rejected parameter with. A language it does not serve, such as "en", is
	// answered with HTTP 200, code 600 and no data, which read as no announcements.
	t.Run("rejected parameters are reported", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, reply string
			err         error
			exp         string
		}{
			{
				name:  "code 600",
				reply: `{"code":600,"msg":"参数错误","timestamp":1791247877244,"traceId":"6ac446051b222c364f7f61b96737336f"}`,
				err:   errAnnouncementsRejected,
				exp:   errAnnouncementsRejected.Error() + ": code 600: 参数错误",
			},
			{name: "null reply", reply: `null`, err: common.ErrNoResponse, exp: common.ErrNoResponse.Error()},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newSignedTestExchange(t, spotHandler(t, spotRoute{
					method: http.MethodGet,
					path:   "announcements",
					params: url.Values{"language": {"en"}, "page": {"1"}, "limit": {"5"}},
					public: true,
					reply:  tc.reply,
				}))
				pages, err := ex.GetAnnouncements(t.Context(), "en", 1, 5)
				require.ErrorIs(t, err, tc.err, "the rejection must be reported")
				assert.EqualError(t, err, tc.exp, "the error should carry the venue's code and reason")
				assert.Nil(t, pages, "no announcements should be returned")
			})
		}
		t.Run("live", func(t *testing.T) {
			t.Parallel()
			ex := liveExchange(t, livePublic)
			for _, tc := range []struct {
				name, language string
				page           uint64
				exp            string
			}{
				{name: "a language the venue does not serve", language: "en", page: 1, exp: "code 600: 参数错误"},
				// The venue reads page as a 32-bit integer, and names the value it was sent
				{
					name:     "a page beyond the venue's range",
					language: "en-US",
					page:     math.MaxUint64,
					exp:      `code 600: Failed to convert property value of type 'java.lang.String' to required type 'int' for property 'page'; For input string: "18446744073709551615"`,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					pages, err := ex.GetAnnouncements(t.Context(), tc.language, tc.page, 5)
					require.ErrorIs(t, err, errAnnouncementsRejected, "the venue must reject the request")
					assert.ErrorContains(t, err, tc.exp, "the venue should reject the parameter with its code and reason")
					assert.Nil(t, pages, "no announcements should be returned")
				})
			}
		})
	})
}
