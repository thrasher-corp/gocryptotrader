package websocket

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// defaultHandshakeTimeout bounds the websocket handshake when the dialer does not set its own HandshakeTimeout, matching
// gorilla's DefaultDialer. gorilla only bounds the handshake by a context deadline and connectors commonly dial without
// one, so a server that accepts the connection but never answers the upgrade would otherwise block Dial indefinitely
const defaultHandshakeTimeout = 45 * time.Second

var (
	// errConnectionFault is a connection fault error which alerts the system that a connection cycle needs to take place.
	errConnectionFault         = errors.New("connection fault")
	errWebsocketIsDisconnected = errors.New("websocket connection is disconnected")
	errRateLimitNotFound       = errors.New("rate limit definition not found")
)

// Connection defines the interface for websocket connections
type Connection interface {
	Dial(context.Context, *gws.Dialer, http.Header, url.Values) error
	ReadMessage() Response
	SetupPingHandler(request.EndpointLimit, PingHandler)
	// SendMessageReturnResponse will send a WS message to the connection and wait for response
	SendMessageReturnResponse(ctx context.Context, epl request.EndpointLimit, signature, request any) ([]byte, error)
	// SendMessageReturnResponses will send a WS message to the connection and wait for N responses; on a timeout or
	// cancellation the responses received before it are returned with the error
	SendMessageReturnResponses(ctx context.Context, epl request.EndpointLimit, signature, request any, expected int) ([][]byte, error)
	// SendMessageReturnResponsesWithInspector will send a WS message to the connection and wait for N responses with message inspection;
	// on a timeout or cancellation the responses received before it are returned with the error
	SendMessageReturnResponsesWithInspector(ctx context.Context, epl request.EndpointLimit, signature, request any, expected int, messageInspector Inspector) ([][]byte, error)
	// SendRawMessage sends a message over the connection without JSON encoding it
	SendRawMessage(ctx context.Context, epl request.EndpointLimit, messageType int, message []byte) error
	// SendJSONMessage sends a JSON encoded message over the connection
	SendJSONMessage(ctx context.Context, epl request.EndpointLimit, payload any) error
	SetURL(string)
	SetProxy(string)
	GetURL() string
	Shutdown() error
	// RequireMatchWithData routes incoming data using the connection specific match system to the correct handler
	RequireMatchWithData(signature any, incoming []byte) error
	// IncomingWithData routes incoming data using the connection specific match system to the correct handler
	IncomingWithData(signature any, data []byte) bool
	// MatchReturnResponses sets up a channel to listen for an expected number of responses.
	MatchReturnResponses(ctx context.Context, signature any, expected int) (<-chan MatchedResponse, error)
	// Subscriptions returns the subscription store for the connection
	Subscriptions() *subscription.Store
}

// ConnectionSetup defines variables for an individual stream connection
type ConnectionSetup struct {
	ResponseCheckTimeout time.Duration
	ResponseMaxLimit     time.Duration
	RateLimit            *request.RateLimiterWithWeight
	// ConnectionRateLimiter returns a new rate limiter for each connection instance
	ConnectionRateLimiter    func() *request.RateLimiterWithWeight
	Authenticated            bool // unused for multi-connection websocket
	SubscriptionsNotRequired bool
	ConnectionLevelReporter  Reporter
	// MaxSubscriptions is the most subscriptions each connection made from this setup can hold, for endpoints whose
	// limit differs from the manager's. Zero uses the manager's MaxSubscriptionsPerConnection. Multi-connection
	// management only; SetupNewConnection rejects a positive value otherwise.
	MaxSubscriptions int
	// Optional lets the websocket connect without this setup's connections when they cannot be established, so that an
	// order API's host, or that of one asset's streams, cannot take the other connections down with it. While the
	// websocket is connected, the connection monitor tries the setup again, generating its subscriptions afresh. When one
	// of its connections is lost, the monitor releases them all and replaces them on their own once their readers have
	// returned; its handler therefore must not wait on the websocket's ShutdownC, which shutting a connection down leaves
	// open. If a fault dropped one, the monitor reports ConnectionLost as it releases them, and it reports
	// ConnectionRestored once it replaces connections reported lost, with the websocket or on their own; those shut down
	// before a fault drops one are replaced unreported, as a websocket shut down is. MissingSubscription tells what the
	// websocket is connected without. A websocket with nothing but optional streams is disconnected once all of them are
	// down and none is being connected. Only a multi-connection setup can be optional.
	//
	// A setup that is down is dialled, logged in and subscribed alongside any other optional setup and without the
	// websocket's lock, so a server slow to answer holds up only Connect, which Enable calls. With nothing but optional
	// streams, the lock is held until the first of them is up or all have failed. GetConnection finds a setup's connection
	// once all of them are up. Unless it restarts the websocket, a flush connects a setup that has subscriptions and is down
	// without waiting for it, and holds the lock while it changes those of one that is up, as it does for any other setup.
	// Shutting a connection or the websocket down ends the context its Handler is given, and the one its Connector,
	// Authenticate and Subscriber are given as it is made; shutting the websocket down waits for them to return
	Optional bool
	// AuthenticatedOnly skips connecting and flushing subscriptions while authenticated endpoints cannot be used, for a
	// connection that only carries authenticated requests and whose failure would otherwise stop the public connections
	AuthenticatedOnly bool

	// URL defines the websocket server URL to connect to
	URL string
	// Connector is the function that will be called to connect to the
	// exchange's websocket server. This will be called once when the stream
	// service is started. Any bespoke connection logic should be handled here.
	Connector func(ctx context.Context, conn Connection) error
	// GenerateSubscriptions is a function that will be called to generate a
	// list of subscriptions to be made to the exchange's websocket server.
	GenerateSubscriptions func(ctx context.Context) (subscription.List, error)
	// Subscriber is a function that will be called to send subscription
	// messages based on the exchange's websocket server requirements to
	// subscribe to specific channels.
	Subscriber func(ctx context.Context, conn Connection, sub subscription.List) error
	// TrackOnExistingConnection can attach logical subscriptions to an already-connected websocket connection without creating a new connection.
	// It must return remaining subscriptions that still require outbound subscribe traffic or new connection capacity, and tracked subscriptions for this specific connection.
	// The manager applies tracked subscriptions to the websocket and connection stores.
	TrackOnExistingConnection func(ctx context.Context, conn Connection, subs subscription.List) (remaining, tracked subscription.List, err error)
	// Unsubscriber is a function that will be called to send unsubscription
	// messages based on the exchange's websocket server requirements to
	// unsubscribe from specific channels. NOTE: IF THE FEATURE IS ENABLED.
	Unsubscriber func(ctx context.Context, conn Connection, unsub subscription.List) error
	// Handler defines the function that will be called when a message is
	// received from the exchange's websocket server. This function should
	// handle the incoming message and pass it to the appropriate data handler.
	Handler func(ctx context.Context, conn Connection, incoming []byte) error
	// Authenticate will be called to authenticate the connection
	Authenticate func(ctx context.Context, conn Connection) error
	// MessageFilter defines the criteria used to match messages to a specific connection.
	// The filter enables precise routing and handling of messages for distinct connection contexts.
	MessageFilter any
}

// Inspector is used to verify messages via SendMessageReturnResponsesWithInspection
// It inspects the []bytes websocket message and returns true if the message is the final message in a sequence of expected messages
type Inspector interface {
	IsFinal([]byte) bool
}

// Response defines generalised data from the websocket connection
type Response struct {
	Type int
	Raw  []byte
}

// connection contains all the data needed to send a message to a websocket connection
type connection struct {
	subscriptions        *subscription.Store
	Verbose              bool
	connected            atomic.Bool
	writeControl         sync.Mutex                     // Gorilla websocket does not allow more than one goroutine to utilise write methods
	RateLimit            *request.RateLimiterWithWeight // RateLimit is a rate limiter for the connection itself
	RateLimitDefinitions request.RateLimitDefinitions   // RateLimitDefinitions contains the rate limiters shared between WebSocket and REST connections
	Reporter             Reporter
	ExchangeName         string
	URL                  string
	ProxyURL             string
	Wg                   *sync.WaitGroup
	Connection           *gws.Conn
	shutdown             chan struct{}
	Match                *Match
	ResponseMaxLimit     time.Duration
	Traffic              chan struct{}
	readMessageErrors    chan error
	// stopRoutines closes shutdown when the connection owns it, as one released while the websocket stays connected does
	stopRoutines func()
	// readerReturned is set once a managed connection's reader has returned, after any fault it found was reported
	readerReturned atomic.Bool
}

// Dial sets proxy URLs and then connects to the websocket.
// The dialer is copied so the caller's dialer is left unmodified, and the handshake is bounded by defaultHandshakeTimeout
// when the dialer does not set a HandshakeTimeout. A cancelled ctx ends the handshake at once.
func (c *connection) Dial(ctx context.Context, dialer *gws.Dialer, headers http.Header, values url.Values) error {
	if err := common.NilGuard(dialer); err != nil {
		return err
	}
	d := *dialer
	if c.ProxyURL != "" {
		proxy, err := url.Parse(c.ProxyURL)
		if err != nil {
			// The parse error and its cause can quote credentials in the address, so neither is returned
			return fmt.Errorf("%s websocket connection: %w", c.ExchangeName, errInvalidProxyAddress)
		}
		d.Proxy = http.ProxyURL(proxy)
	}
	if d.HandshakeTimeout == 0 {
		d.HandshakeTimeout = defaultHandshakeTimeout
	}

	netDial := d.NetDialContext
	if netDial == nil {
		netDial = new(net.Dialer).DialContext
		if d.NetDial != nil {
			netDial = func(_ context.Context, network, addr string) (net.Conn, error) { return d.NetDial(network, addr) }
		}
	}
	// gorilla waits for the reply to the upgrade, or to a proxy's CONNECT, until the handshake's deadline even once ctx is
	// cancelled, so the network connection is closed to end that wait
	stop := func() bool { return true }
	closeOnceCancelled := func(dial func(context.Context, string, string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
		return func(dialCtx context.Context, network, addr string) (net.Conn, error) {
			netConn, err := dial(dialCtx, network, addr)
			if err == nil {
				stop = context.AfterFunc(ctx, func() { _ = netConn.Close() })
			}
			return netConn, err
		}
	}
	d.NetDialContext = closeOnceCancelled(netDial)
	if d.NetDialTLSContext != nil {
		d.NetDialTLSContext = closeOnceCancelled(d.NetDialTLSContext)
	}

	path := common.EncodeURLValues(c.URL, values)
	conn, resp, err := d.DialContext(ctx, path, headers)
	if !stop() {
		err = ctx.Err() // The network connection is closed, even if the upgrade was answered first
	}
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
			return fmt.Errorf("%s websocket connection: %v %v %v Error: %w", c.ExchangeName, path, resp, resp.StatusCode, err)
		}
		return fmt.Errorf("%s websocket connection: %v Error: %w", c.ExchangeName, path, err)
	}
	_ = resp.Body.Close()
	c.Connection = conn

	if c.Verbose {
		log.Infof(log.WebsocketMgr, "%v Websocket connected to %s\n", c.ExchangeName, path)
	}
	select {
	case c.Traffic <- struct{}{}:
	default:
	}
	c.setConnectedStatus(true)
	return nil
}

// SendJSONMessage sends a JSON encoded message over the connection
func (c *connection) SendJSONMessage(ctx context.Context, epl request.EndpointLimit, data any) error {
	return c.writeToConn(ctx, epl, func() error {
		if request.IsVerbose(ctx, c.Verbose) {
			if msg, err := json.Marshal(data); err == nil { // WriteJSON will error for us anyway
				log.Debugf(log.WebsocketMgr, "%v %v: Sending message: %v", c.ExchangeName, removeURLQueryString(c.URL), string(msg))
			}
		}
		return c.Connection.WriteJSON(data)
	})
}

// SendRawMessage sends a message over the connection without JSON encoding it
func (c *connection) SendRawMessage(ctx context.Context, epl request.EndpointLimit, messageType int, message []byte) error {
	return c.writeToConn(ctx, epl, func() error {
		if request.IsVerbose(ctx, c.Verbose) {
			log.Debugf(log.WebsocketMgr, "%v %v: Sending message: %v", c.ExchangeName, removeURLQueryString(c.URL), string(message))
		}
		return c.Connection.WriteMessage(messageType, message)
	})
}

func (c *connection) writeToConn(ctx context.Context, epl request.EndpointLimit, writeConn func() error) error {
	if !c.IsConnected() {
		return fmt.Errorf("%v websocket connection: cannot send message %w", c.ExchangeName, errWebsocketIsDisconnected)
	}

	var rl *request.RateLimiterWithWeight
	if c.RateLimitDefinitions != nil {
		var ok bool
		if rl, ok = c.RateLimitDefinitions[epl]; !ok && c.RateLimit == nil {
			// Return an error if no specific connection rate limit is found for the endpoint but a global rate limit is
			// set. This ensures the system attempts to apply rate limiting, prioritizing endpoint-specific limits
			// if they are defined.
			return fmt.Errorf("%s websocket connection: %w for %v", c.ExchangeName, errRateLimitNotFound, epl)
		}
	}

	if rl == nil {
		// If a global rate limit definition is not found, use the connection rate limit as a fallback.
		rl = c.RateLimit
	}

	if rl != nil {
		if err := rl.RateLimit(ctx); err != nil {
			return fmt.Errorf("%s websocket connection: rate limit error: %w", c.ExchangeName, err)
		}
	} else if err := request.WaitForRateLimitBarrier(ctx); err != nil {
		return fmt.Errorf("%s websocket connection: rate limit barrier error: %w", c.ExchangeName, err)
	}
	// This lock acts as a rolling gate to prevent WriteMessage panics. Acquire after rate limit check.
	c.writeControl.Lock()
	defer c.writeControl.Unlock()
	return writeConn()
}

// SetupPingHandler will automatically send ping or pong messages based on
// WebsocketPingHandler configuration
func (c *connection) SetupPingHandler(epl request.EndpointLimit, handler PingHandler) {
	if handler.UseGorillaHandler {
		c.Connection.SetPingHandler(func(msg string) error {
			err := c.Connection.WriteControl(handler.MessageType, []byte(msg), time.Now().Add(handler.Delay))
			if err == gws.ErrCloseSent {
				return nil
			} else if e, ok := err.(net.Error); ok && e.Timeout() {
				return nil
			}
			return err
		})
		return
	}
	c.Wg.Go(func() {
		for {
			select {
			case <-c.shutdown:
				return
			case <-time.After(handler.Delay):
				if err := c.SendRawMessage(context.Background(), epl, handler.MessageType, handler.Message); err != nil {
					log.Errorf(log.WebsocketMgr, "%v websocket connection: ping handler failed to send message [%s]: %v", c.ExchangeName, handler.Message, err)
					return
				}
			}
		}
	})
}

// setConnectedStatus sets connection status if changed it will return true.
func (c *connection) setConnectedStatus(b bool) bool {
	return c.connected.Swap(b) != b
}

// IsConnected exposes websocket connection status
func (c *connection) IsConnected() bool {
	return c.connected.Load()
}

// ReadMessage reads messages, can handle text, gzip and binary
func (c *connection) ReadMessage() Response {
	mType, resp, err := c.Connection.ReadMessage()
	if err != nil {
		// If any error occurs, a Response{Raw: nil, Type: 0} is returned, causing the
		// reader routine to exit. This leaves the connection without an active reader,
		// leading to potential buffer issue from the ongoing websocket writes.
		// Such errors are passed to `c.readMessageErrors` when the connection is active.
		// The `connectionMonitor` handles these errors by flushing the buffer, reconnecting,
		// and resubscribing to the websocket to restore the connection.
		if c.setConnectedStatus(false) {
			// NOTE: When c.setConnectedStatus() returns true the underlying
			// state was changed and this infers that the connection was
			// externally closed and an error is reported else Shutdown()
			// method on WebsocketConnection type has been called and can
			// be skipped.
			select {
			case c.readMessageErrors <- fmt.Errorf("%w: %w (%q)", err, errConnectionFault, c.URL):
			default:
				// bypass if there is no receiver, as this stops it returning
				// when shutdown is called.
				log.Warnf(log.WebsocketMgr, "%s failed to relay error: %v", c.ExchangeName, err)
			}
		}
		return Response{}
	}

	select {
	case c.Traffic <- struct{}{}:
	default: // Non-Blocking write ensures 1 buffered signal per trafficCheckInterval to avoid flooding
	}

	var standardMessage []byte
	switch mType {
	case gws.TextMessage:
		standardMessage = resp
	case gws.BinaryMessage:
		standardMessage, err = parseBinaryResponse(resp)
		if err != nil {
			log.Errorf(log.WebsocketMgr, "%v %v: Parse binary response error: %v", c.ExchangeName, removeURLQueryString(c.URL), err)
			return Response{Raw: []byte(``)} // Non-nil response to avoid the reader returning on this case.
		}
	}
	if c.Verbose {
		log.Debugf(log.WebsocketMgr, "%v %v: Message received: %v", c.ExchangeName, removeURLQueryString(c.URL), string(standardMessage))
	}
	return Response{Raw: standardMessage, Type: mType}
}

// gzipReader decompresses GZIP frames; it is pooled because a new gzip.Reader allocates its decompression state,
// over 40 KiB, for every frame
type gzipReader struct {
	src bytes.Reader
	zr  gzip.Reader
}

var gzipReaders = sync.Pool{New: func() any { return new(gzipReader) }}

// parseBinaryResponse decompresses GZIP frames and returns all other payloads unchanged
func parseBinaryResponse(resp []byte) ([]byte, error) {
	if len(resp) < 2 || resp[0] != 0x1f || resp[1] != 0x8b {
		return resp, nil // non-GZIP response, return as-is
	}
	r := gzipReaders.Get().(*gzipReader) //nolint:forcetypeassert // Not necessary from a pool
	defer func() {
		r.src.Reset(nil) // The pool should not keep the frame
		gzipReaders.Put(r)
	}()
	r.src.Reset(resp)
	if err := r.zr.Reset(&r.src); err != nil {
		return nil, err
	}
	msg, err := io.ReadAll(&r.zr)
	if err != nil {
		return nil, err
	}
	return msg, nil
}

// Shutdown shuts down and closes specific connection.
// It closes the socket beneath any TLS layer before taking writeControl: a write blocked on a peer which has stopped
// reading holds that lock until the socket closes, and a TLS close_notify would block on the same socket under a
// deadline that any write starting meanwhile clears. Taking writeControl afterwards waits for a write in progress to
// return, so a reconnect cannot replace c.Connection underneath it.
func (c *connection) Shutdown() error {
	if c == nil {
		return nil
	}
	if c.stopRoutines != nil {
		defer c.stopRoutines() // Last, as ending the context of a login under way shuts the connection down too
	}
	if c.Connection == nil {
		return nil // Allow Shutdown to be called during early startup/teardown when the socket hasn't been created yet.
	}
	c.setConnectedStatus(false)
	conn := c.Connection.NetConn()
	if tlsConn, ok := conn.(*tls.Conn); ok {
		conn = tlsConn.NetConn()
	}
	err := conn.Close()
	c.writeControl.Lock()
	defer c.writeControl.Unlock()
	return err
}

// SetURL sets connection URL
func (c *connection) SetURL(u string) {
	c.URL = u
}

// SetProxy sets connection proxy
func (c *connection) SetProxy(proxy string) {
	c.ProxyURL = proxy
}

// GetURL returns the connection URL
func (c *connection) GetURL() string {
	return c.URL
}

// SendMessageReturnResponse will send a WS message to the connection and wait for response
func (c *connection) SendMessageReturnResponse(ctx context.Context, epl request.EndpointLimit, signature, payload any) ([]byte, error) {
	resps, err := c.SendMessageReturnResponses(ctx, epl, signature, payload, 1)
	if err != nil {
		return nil, err
	}
	return resps[0], nil
}

// SendMessageReturnResponses will send a WS message to the connection and wait for N responses
// An error of ErrSignatureTimeout can be ignored if individual responses are being otherwise tracked, as the responses
// received before a timeout or cancellation are returned with its error
func (c *connection) SendMessageReturnResponses(ctx context.Context, epl request.EndpointLimit, signature, payload any, expected int) ([][]byte, error) {
	return c.SendMessageReturnResponsesWithInspector(ctx, epl, signature, payload, expected, nil)
}

// SendMessageReturnResponsesWithInspector will send a WS message to the connection and wait for N responses
// An error of ErrSignatureTimeout can be ignored if individual responses are being otherwise tracked, as the responses
// received before a timeout or cancellation are returned with its error
func (c *connection) SendMessageReturnResponsesWithInspector(ctx context.Context, epl request.EndpointLimit, signature, payload any, expected int, messageInspector Inspector) ([][]byte, error) {
	outbound, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("error marshaling json for %s: %w", signature, err)
	}

	ch, err := c.Match.Set(signature, expected)
	if err != nil {
		return nil, err
	}

	start := time.Now()
	err = c.SendRawMessage(ctx, epl, gws.TextMessage, outbound)
	if err != nil {
		c.Match.RemoveSignature(signature)
		return nil, err
	}

	resps, err := c.waitForResponses(ctx, signature, ch, expected, messageInspector)
	if err != nil {
		return resps, err
	}

	if c.Reporter != nil {
		c.Reporter.Latency(c.ExchangeName, outbound, time.Since(start))
	}

	return resps, err
}

// waitForResponses waits for N responses from a channel, returning those received before a timeout or cancellation
// with its error; responses already queued when it stops count as received, so a sequence they complete succeeds
func (c *connection) waitForResponses(ctx context.Context, signature any, ch <-chan []byte, expected int, messageInspector Inspector) ([][]byte, error) {
	timeout := time.NewTimer(c.ResponseMaxLimit * time.Duration(expected))
	defer timeout.Stop()

	resps := make([][]byte, 0, expected)
	var stopErr error
inspection:
	for range expected {
		select {
		case resp := <-ch:
			resps = append(resps, resp)
			// Checks recently received message to determine if this is in fact the final message in a sequence of messages.
			if messageInspector != nil && messageInspector.IsFinal(resp) {
				c.Match.RemoveSignature(signature)
				break inspection
			}
		case <-timeout.C:
			stopErr = fmt.Errorf("%s %w %v", c.ExchangeName, ErrSignatureTimeout, signature)
			break inspection
		case <-ctx.Done():
			stopErr = ctx.Err()
			break inspection
		}
	}

	if stopErr != nil {
		// select chooses among ready cases at random, so responses may still be queued; unregistering first stops any
		// more being queued, which bounds the drain
		c.Match.RemoveSignature(signature)
		for range len(ch) {
			resp := <-ch
			resps = append(resps, resp)
			if messageInspector != nil && messageInspector.IsFinal(resp) {
				stopErr = nil
				break
			}
		}
		if stopErr != nil && len(resps) < expected {
			return resps, stopErr
		}
	}

	// Only check context verbosity. If the exchange is verbose, it will log the responses in the ReadMessage() call.
	if request.IsVerbose(ctx, false) {
		for i := range resps {
			log.Debugf(log.WebsocketMgr, "%v %v: Received response [%d/%d]: %v", c.ExchangeName, removeURLQueryString(c.URL), i+1, len(resps), string(resps[i]))
		}
	}

	return resps, nil
}

// MatchedResponse encapsulates the matched responses along with any errors encountered.
type MatchedResponse struct {
	Responses [][]byte
	Err       error
}

// MatchReturnResponses returns channel of exactly expected matched responses
func (c *connection) MatchReturnResponses(ctx context.Context, signature any, expected int) (<-chan MatchedResponse, error) {
	connectionListen, err := c.Match.Set(signature, expected)
	if err != nil {
		return nil, err
	}

	out := make(chan MatchedResponse, 1) // buffered so routine below doesn't block if no receiver

	go func() {
		resps, err := c.waitForResponses(ctx, signature, connectionListen, expected, nil)
		out <- MatchedResponse{Responses: resps, Err: err}
		close(out)
	}()

	return out, nil
}

func removeURLQueryString(u string) string {
	baseURL, _, _ := strings.Cut(u, "?")
	return baseURL
}

// RequireMatchWithData routes incoming data using the connection specific match system to the correct handler
func (c *connection) RequireMatchWithData(signature any, incoming []byte) error {
	return c.Match.RequireMatchWithData(signature, incoming)
}

// IncomingWithData routes incoming data using the connection specific match system to the correct handler
func (c *connection) IncomingWithData(signature any, data []byte) bool {
	return c.Match.IncomingWithData(signature, data)
}

// Subscriptions returns the subscription store for the connection
func (c *connection) Subscriptions() *subscription.Store {
	return c.subscriptions
}
