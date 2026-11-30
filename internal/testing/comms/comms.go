// Package comms stands in for the messaging services that the communications tests reach
package comms

import (
	"net/http"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/livetest"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
)

// Replies Slack and Telegram send a client without a token, captured live
const (
	slackUnauthenticatedReply    = `{"ok":false,"error":"not_authed"}`
	telegramUnauthenticatedReply = `{"ok":false,"error_code":404,"description":"Not Found"}`
)

// UseTestHTTPClient installs the HTTP client the communications tests share. In mock runs it answers every Slack and
// Telegram request the way those services answer a client without a token; under mock_test_off it calls them live.
func UseTestHTTPClient() error {
	if !livetest.Mock {
		return common.SetHTTPClientWithTimeout(15 * time.Second)
	}
	return common.SetHTTPClient(standin.Client(unauthenticatedReply))
}

// unauthenticatedReply answers each Slack or Telegram request with the reply that service sends a client without a token
var unauthenticatedReply = standin.HostReplies(map[string]standin.Reply{
	"slack.com":        {Status: http.StatusOK, Body: slackUnauthenticatedReply},
	"api.telegram.org": {Status: http.StatusNotFound, Body: telegramUnauthenticatedReply},
})
