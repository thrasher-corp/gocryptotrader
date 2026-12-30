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
	// PeerHeartbeatInterval is the expected interval between heartbeats initiated by the server.
	// A managed socket without a peer heartbeat or a periodic probe expecting a reply can stay idle.
	PeerHeartbeatInterval time.Duration
	// AuthenticatedOnly skips connecting and flushing subscriptions while authenticated endpoints cannot be used.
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
	establishing         atomic.Bool
	fault                atomic.Pointer[error]          // Preserve the cause when simultaneous read notifications coalesce.
	probeInterval        atomic.Int64                   // interval of the outgoing periodic heartbeat installed by the connector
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
	readerStopped        chan struct{}
	cancel               context.CancelFunc // Only managed sockets own a cancellable lifecycle.
	Match                *Match
	ResponseMaxLimit     time.Duration
	Traffic              chan struct{}
	readMessageErrors    chan error
}

// Dial sets proxy URLs and then connects to the websocket.
// The dialer is copied so the caller's dialer is left unmodified, and the handshake is bounded by defaultHandshakeTimeout
// when the dialer does not set a HandshakeTimeout.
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

	path := common.EncodeURLValues(c.URL, values)
	conn, resp, err := d.DialContext(ctx, path, headers)
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
			// Only a rate-limited upgrade warrants releasing a live socket to try a denser layout.
			if c.cancel != nil && resp.StatusCode == http.StatusTooManyRequests && errors.Is(err, gws.ErrBadHandshake) {
				err = fmt.Errorf("%w: %w", errUpgradeRefused, err)
			}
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
	if c.cancel != nil {
		c.fault.Store(nil)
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

type writeAdmissionKey struct{}

// WithWriteAdmission runs admit immediately before a managed socket writes, once rate limiting and
// earlier writes have finished. Returning an error prevents the write.
func WithWriteAdmission(ctx context.Context, admit func() error) context.Context {
	return context.WithValue(ctx, writeAdmissionKey{}, admit)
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
	if c.cancel != nil {
		if admit, _ := ctx.Value(writeAdmissionKey{}).(func() error); admit != nil {
			if err := admit(); err != nil {
				return err
			}
		}
	}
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
	if c.cancel != nil && (handler.MessageType == gws.PingMessage || handler.ExpectsResponse) {
		c.probeInterval.Store(int64(handler.Delay))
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
		c.reportConnectionFault(err)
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

// trafficCheckInterval uses the exchange timeout with a floor of two heartbeat intervals, so the
// peer has time to send a heartbeat or answer a probe even on a quiet route.
func (c *connection) trafficCheckInterval(setup *ConnectionSetup, timeout time.Duration) time.Duration {
	interval := max(time.Duration(c.probeInterval.Load()), setup.PeerHeartbeatInterval)
	if timeout <= 0 || interval <= 0 {
		return 0
	}
	// Retain at least one interval even when doubling an unusually large duration overflows.
	return max(timeout, 2*interval, interval)
}

func (c *connection) observeControlTraffic(handle func(string) error) func(string) error {
	return func(message string) error {
		select {
		case c.Traffic <- struct{}{}:
		default:
		}
		return handle(message)
	}
}

// monitorTraffic expires this socket after a full sampling window with no inbound frames.
// Retiring it stops the monitor even if its replacement has already connected.
func (c *connection) monitorTraffic(timeout time.Duration) {
	ticker := time.NewTicker(timeout)
	defer ticker.Stop()
	for {
		select {
		case <-c.shutdown:
			return
		case <-ticker.C:
			if !signalReceived(c.Traffic) {
				c.reportConnectionFault(fmt.Errorf("%w for %s", errTrafficTimeout, timeout))
				return
			}
		}
	}
}

func (c *connection) reportConnectionFault(err error) {
	if !c.IsConnected() {
		return
	}
	cause := fmt.Errorf("%w: %w (%q)", err, errConnectionFault, removeURLQueryString(c.URL))
	if c.cancel != nil {
		c.fault.CompareAndSwap(nil, &cause)
	}
	if !c.setConnectedStatus(false) {
		return // The socket was retired, or another observer already reported its failure.
	}
	select {
	case c.readMessageErrors <- cause:
	default:
		// Managed connections are also checked on the next monitor cycle.
		log.Warnf(log.WebsocketMgr, "%s failed to relay error: %v", c.ExchangeName, err)
	}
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

// Done closes when the manager retires this managed socket, or shuts down a legacy websocket.
func (c *connection) Done() <-chan struct{} { return c.shutdown }

// Shutdown shuts down and closes specific connection.
// It closes the socket beneath any TLS layer before taking writeControl: a write blocked on a peer which has stopped
// reading holds that lock until the socket closes, and a TLS close_notify would block on the same socket under a
// deadline that any write starting meanwhile clears. Taking writeControl afterwards waits for a write in progress to
// return, so a reconnect cannot replace c.Connection underneath it.
func (c *connection) Shutdown() error {
	if c == nil || (c.Connection == nil && c.cancel == nil) {
		return nil
	}
	c.setConnectedStatus(false)
	if c.cancel != nil {
		c.cancel()
	}
	if c.Connection == nil {
		return nil // A connector may fail before it dials.
	}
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

// waitForResponses waits for N responses from a channel, returning those received before a timeout, cancellation or reader shutdown
// with its error; responses already queued when it stops count as received, so a sequence they complete succeeds
func (c *connection) waitForResponses(ctx context.Context, signature any, ch <-chan []byte, expected int, messageInspector Inspector) ([][]byte, error) {
	timeout := time.NewTimer(c.ResponseMaxLimit * time.Duration(expected))
	defer timeout.Stop()

	// The reader stops after the frame it is dispatching, so a reply read before retirement still reaches its match.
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
		case <-c.readerStopped:
			stopErr = fmt.Errorf("%s: %w waiting for %v", c.ExchangeName, ErrNotConnected, signature)
			break inspection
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
	if c.cancel != nil && !c.IsConnected() {
		return nil, ErrNotConnected
	}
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
