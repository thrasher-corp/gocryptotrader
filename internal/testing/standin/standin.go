// Package standin answers HTTP requests with canned replies, so tests run without the services they call
package standin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

// ErrNoReply is returned for a request that no canned reply covers
var ErrNoReply = errors.New("no stand-in reply")

// Reply is a canned HTTP reply
type Reply struct {
	Status int
	Body   string
}

// Transport answers each request with the reply its function returns
type Transport func(*http.Request) (Reply, error)

// RoundTrip answers with the function's reply, or with the context's cause if the request is already cancelled. It then
// closes the body the request was sent with, and returns the close error if answering succeeded.
func (t Transport) RoundTrip(r *http.Request) (resp *http.Response, err error) {
	if body := r.Body; body != nil {
		defer func() {
			if closeErr := body.Close(); closeErr != nil && err == nil {
				resp, err = nil, closeErr
			}
		}()
	}
	if ctx := r.Context(); ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	reply, err := t(r)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: reply.Status,
		Status:     strconv.Itoa(reply.Status) + " " + http.StatusText(reply.Status),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(reply.Body)),
		Request:    r,
	}, nil
}

// Client returns an HTTP client whose every request the transport answers
func Client(t Transport) *http.Client {
	return &http.Client{Transport: t}
}

// HostReplies returns a transport that answers each request with the reply for its URL's host, and refuses a request
// to any other host with ErrNoReply
func HostReplies(replies map[string]Reply) Transport {
	return func(r *http.Request) (Reply, error) {
		if reply, ok := replies[r.URL.Host]; ok {
			return reply, nil
		}
		return Reply{}, fmt.Errorf("%w for host %q", ErrNoReply, r.URL.Host)
	}
}

// TimeoutOnce returns a transport that times out the first request and fails the test on any after it, for a request that
// must not be sent again
func TimeoutOnce(tb testing.TB) Transport {
	tb.Helper()
	var sent atomic.Bool
	return func(r *http.Request) (Reply, error) {
		if !assert.Falsef(tb, sent.Swap(true), "%s %s should not be sent after a request timed out", r.Method, r.URL.Path) {
			return Reply{}, ErrNoReply
		}
		return Reply{}, context.DeadlineExceeded
	}
}

// CloseErrorReader is a request body that reads from its Reader and returns Err from Close, for tests of what code does
// when closing a body fails
type CloseErrorReader struct {
	io.Reader
	Err error
}

// Close returns Err
func (c CloseErrorReader) Close() error {
	return c.Err
}
