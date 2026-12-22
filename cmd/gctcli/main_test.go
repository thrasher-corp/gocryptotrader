package main

import (
	"cmp"
	"context"
	"encoding/pem"
	"errors"
	"flag"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcclient"
	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcserver"
	"github.com/urfave/cli/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// dateFlags are the start and end flags of a command, which sends them as startDate and endDate
const dateFlags = " --start=2026-01-02 03:04:05 --end=2026-02-03 04:05:06"

var (
	startTime, endTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local), time.Date(2026, 2, 3, 4, 5, 6, 0, time.Local)
	startDate, endDate = startTime.Format(common.SimpleTimeFormatWithTimezone), endTime.Format(common.SimpleTimeFormatWithTimezone)

	btcUSD  = &gctrpc.CurrencyPair{Delimiter: "-", Base: "BTC", Quote: "USD"}
	ethUSDT = &gctrpc.CurrencyPair{Delimiter: "-", Base: "ETH", Quote: "USDT"}

	errRejected = status.Error(codes.InvalidArgument, "rejected by the server")

	// testApp is shared because newApp adds a hook to the package's commands each time it is called
	testApp = sync.OnceValue(func() *cli.App {
		app := newApp()
		app.Writer, app.ErrWriter = io.Discard, io.Discard
		return app
	})
)

// commandTest is a command line and the request it should send
type commandTest struct {
	name         string // defaults to the command
	args         string // the command and its flags, as given after gctcli
	method       string
	want         proto.Message
	replies      []proto.Message // defaults to one response with every field set, which the command should print as JSON
	prints       []string        // text from the replies which the command should print, in order
	wantErr      error
	serverChecks []string // the invalid values which the command leaves the server to reject
}

// split returns the command, such as "trade getsaved", and its flags
func (c *commandTest) split() (command string, flags []string) {
	parts := strings.Split(c.args, " --")
	for _, flag := range parts[1:] {
		flags = append(flags, "--"+flag)
	}
	return parts[0], flags
}

// testCommands runs each command against a fake server and checks the request it sends and the errors it returns
func testCommands(t *testing.T, tests []commandTest) {
	t.Helper()
	// Commands read package-level settings and app.Run writes urfave/cli's package-level help flag, so these tests run in order
	previousHost, previousUsername, previousPassword, previousDelimiter, previousCert := host, username, password, pairDelimiter, certPath
	previousTimeout, previousCreds, previousVerbose, previousIgnoreTimeout := timeout, exchangeCreds, verbose, ignoreTimeout
	t.Cleanup(func() {
		host, username, password, pairDelimiter, certPath = previousHost, previousUsername, previousPassword, previousDelimiter, previousCert
		timeout, exchangeCreds, verbose, ignoreTimeout = previousTimeout, previousCreds, previousVerbose, previousIgnoreTimeout
	})
	// Stream commands clear the terminal between replies
	t.Setenv("TERM", "xterm")

	server := newRPCServer(t)
	for i := range tests {
		tc := &tests[i]
		command, flags := tc.split()
		t.Run(cmp.Or(tc.name, command), func(t *testing.T) {
			checkRequest := func(t *testing.T) {
				t.Helper()
				requests := server.take()
				require.Len(t, requests, 1, "command must send one request")
				require.Equal(t, tc.method, requests[0].method, "command must call the expected RPC")
				assert.Truef(t, proto.Equal(tc.want, requests[0].message), "command should send %v, not %v", tc.want, requests[0].message)
			}
			t.Run("sends the request and prints the reply", func(t *testing.T) {
				server.answer(tc.replies, nil)
				printed, err := runCommand(t, server.address, server.certFile, command, flags)
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr, "command must return the expected error")
				} else {
					require.NoError(t, err, "command must not error")
				}
				checkRequest(t)
				if tc.replies == nil {
					reply, err := defaultReply(rpcMethod(tc.method))
					require.NoError(t, err, "defaultReply must not error")
					want, err := json.MarshalIndent(reply, "", " ")
					require.NoError(t, err, "MarshalIndent must not error")
					assert.Equal(t, string(want), printed, "command should print the reply")
				}
				for _, text := range tc.prints {
					_, rest, found := strings.Cut(printed, text)
					assert.Truef(t, found, "command should print %q next in %q", text, printed)
					printed = rest
				}
			})
			t.Run("returns a rejection from the server", func(t *testing.T) {
				server.answer(nil, errRejected)
				_, err := runCommand(t, server.address, server.certFile, command, flags)
				assert.ErrorIs(t, err, errRejected, "command should return the server's error")
				checkRequest(t)
			})
			for _, invalid := range []struct{ name, flag, value string }{
				{name: "asset", flag: "--asset", value: "bogus"},
				{name: "pair", flag: "--pair", value: "X"},
				{name: "pairs", flag: "--pairs", value: "X"},
				{name: "comparison asset", flag: "--comparisonasset", value: "bogus"},
				{name: "comparison pair", flag: "--comparisonpair", value: "X"},
				{name: "underlying pair", flag: "--underlyingpair", value: "X"},
				{name: "margin type", flag: "--margintype", value: "bogus"},
				{name: "collateral mode", flag: "--collateralmode", value: "bogus"},
				{name: "order side", flag: "--orderside", value: "bogus"},
				{name: "moving average type", flag: "--movingaveragetype", value: "bogus"},
				{name: "start", flag: "--start", value: "bogus"},
				{name: "start", flag: "--start_date", value: "bogus"},
				{name: "end", flag: "--end", value: "bogus"},
				{name: "end", flag: "--end_date", value: "bogus"},
				{name: "start after end", flag: "--start", value: "2026-02-03 05:05:06"},
				{name: "start after end", flag: "--start_date", value: "2026-02-03 05:05:06"},
			} {
				i := slices.IndexFunc(flags, func(f string) bool { return strings.HasPrefix(f, invalid.flag+"=") })
				if i < 0 {
					continue
				}
				invalidFlags := slices.Clone(flags)
				invalidFlags[i] = invalid.flag + "=" + invalid.value
				if slices.Contains(tc.serverChecks, invalid.name) {
					t.Run("leaves an invalid "+invalid.name+" to the server", func(t *testing.T) {
						server.answer(nil, errRejected)
						_, err := runCommand(t, server.address, server.certFile, command, invalidFlags)
						assert.ErrorIs(t, err, errRejected, "command should return the server's error")
						assert.Len(t, server.take(), 1, "command should send one request")
					})
					continue
				}
				t.Run("rejects an invalid "+invalid.name, func(t *testing.T) {
					server.answer(nil, errRejected)
					_, err := runCommand(t, server.address, server.certFile, command, invalidFlags)
					assert.Error(t, err, "command should return an error")
					assert.Empty(t, server.take(), "command should not send a request")
				})
			}
			t.Run("needs the server's certificate", func(t *testing.T) {
				_, err := runCommand(t, server.address, filepath.Join(t.TempDir(), "cert.pem"), command, flags)
				assert.ErrorIs(t, err, fs.ErrNotExist, "command should return the certificate error")
				assert.Empty(t, server.take(), "command should not send a request")
			})
		})
	}
}

// runCommand runs gctcli against the server at address and returns what it printed
func runCommand(t *testing.T, address, certFile, command string, flags []string) (string, error) {
	t.Helper()
	output, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	require.NoError(t, err, "Create must not error")
	stdout := os.Stdout
	os.Stdout = output
	defer func() { os.Stdout = stdout }()
	runErr := testApp().RunContext(t.Context(), slices.Concat([]string{"gctcli", "--rpchost", address, "--cert", certFile, "--timeout", "10s"}, strings.Fields(command), flags))
	require.NoError(t, output.Close(), "Close must not error")
	printed, err := os.ReadFile(output.Name())
	require.NoError(t, err, "ReadFile must not error")
	return string(printed), runErr
}

type recordedRequest struct {
	method  string
	message proto.Message
}

// rpcServer is a TLS gRPC server which records the requests sent to any method and answers them all alike
type rpcServer struct {
	address  string
	certFile string
	mu       sync.Mutex
	replies  []proto.Message
	err      error
	requests []recordedRequest
}

func newRPCServer(t *testing.T) *rpcServer {
	t.Helper()
	tlsDir := t.TempDir()
	require.NoError(t, grpcserver.GenerateCert(tlsDir), "GenerateCert must not error")
	s := &rpcServer{certFile: filepath.Join(tlsDir, "cert.pem")}
	creds, err := credentials.NewServerTLSFromFile(s.certFile, filepath.Join(tlsDir, "key.pem"))
	require.NoError(t, err, "NewServerTLSFromFile must not error")
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err, "Listen must not error")
	s.address = listener.Addr().String()
	server := grpc.NewServer(grpc.Creds(creds), grpc.UnknownServiceHandler(s.handle))
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		assert.NoError(t, <-served, "Serve should not error")
	})
	return s
}

// answer sets the reply to the requests which follow: err, replies, or the method's defaultReply if both are nil
func (s *rpcServer) answer(replies []proto.Message, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replies, s.err = replies, err
}

// take returns the requests recorded since the last call
func (s *rpcServer) take() []recordedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	requests := s.requests
	s.requests = nil
	return requests
}

func (s *rpcServer) handle(_ any, stream grpc.ServerStream) error {
	fullMethod, _ := grpc.MethodFromServerStream(stream)
	method := rpcMethod(path.Base(fullMethod))
	request, err := newProtoMessage(method.Input())
	if err != nil {
		return err
	}
	if err := stream.RecvMsg(request); err != nil {
		return err
	}
	s.mu.Lock()
	s.requests = append(s.requests, recordedRequest{method: string(method.Name()), message: request})
	replies, err := s.replies, s.err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if replies == nil {
		reply, err := defaultReply(method)
		if err != nil {
			return err
		}
		replies = []proto.Message{reply}
	}
	for _, reply := range replies {
		if err := stream.SendMsg(reply); err != nil {
			return err
		}
	}
	return nil
}

func rpcMethod(name string) protoreflect.MethodDescriptor {
	return gctrpc.File_rpc_proto.Services().ByName("GoCryptoTraderService").Methods().ByName(protoreflect.Name(name))
}

// defaultReply returns method's response with every field set, so that printing it differs from printing an empty one
func defaultReply(method protoreflect.MethodDescriptor) (proto.Message, error) {
	reply, err := newProtoMessage(method.Output())
	if err != nil {
		return nil, err
	}
	fillMessage(reply.ProtoReflect())
	return reply, nil
}

func fillMessage(m protoreflect.Message) {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		switch {
		case field.IsMap():
			entries := m.Mutable(field).Map()
			entries.Set(fillValue(field.MapKey(), protoreflect.Value{}).MapKey(), fillValue(field.MapValue(), entries.NewValue()))
		case field.IsList():
			list := m.Mutable(field).List()
			list.Append(fillValue(field, list.NewElement()))
		default:
			m.Set(field, fillValue(field, m.NewField(field)))
		}
	}
}

// fillValue returns a value for field, filling empty if field is a message
func fillValue(field protoreflect.FieldDescriptor, empty protoreflect.Value) protoreflect.Value {
	switch field.Kind() {
	case protoreflect.MessageKind:
		fillMessage(empty.Message())
		return empty
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(true)
	case protoreflect.DoubleKind:
		return protoreflect.ValueOfFloat64(1.5)
	case protoreflect.Int32Kind:
		return protoreflect.ValueOfInt32(2)
	case protoreflect.Int64Kind:
		return protoreflect.ValueOfInt64(3)
	case protoreflect.Uint64Kind:
		return protoreflect.ValueOfUint64(4)
	case protoreflect.BytesKind:
		return protoreflect.ValueOfBytes([]byte(field.Name()))
	default:
		return protoreflect.ValueOfString(string(field.Name()))
	}
}

func newProtoMessage(d protoreflect.MessageDescriptor) (proto.Message, error) {
	messageType, err := protoregistry.GlobalTypes.FindMessageByName(d.FullName())
	if err != nil {
		return nil, err
	}
	return messageType.New().Interface(), nil
}

func TestJSONOutput(t *testing.T) {
	// VWAP is NaN until the first trade
	assert.ErrorContains(t, jsonOutput(math.NaN()), "NaN", "jsonOutput should name a value which JSON can't hold")
}

// leafCommands returns the path of every command which has an action of its own
func leafCommands(prefix string, commands []*cli.Command) []string {
	var paths []string
	for _, command := range commands {
		// urfave/cli adds a help subcommand to each command it runs, so one with no others is still a leaf
		if command.Name == "help" {
			continue
		}
		name := strings.TrimSpace(prefix + " " + command.Name)
		if subcommands := leafCommands(name, command.Subcommands); len(subcommands) > 0 {
			paths = append(paths, subcommands...)
		} else {
			paths = append(paths, name)
		}
	}
	return paths
}

func TestNewApp(t *testing.T) {
	tested := make(map[string]bool)
	for _, tests := range [][]commandTest{
		systemCommandTests, exchangeCommandTests, marketDataCommandTests, accountCommandTests, orderCommandTests, eventCommandTests, transferCommandTests,
		currencyStateManagementCommandTests, dataHistoryCommandTests, exchangePairManagerCommandTests, futuresCommandTests, orderbookCommandTests,
		technicalAnalysisCommandTests, tradeCommandTests, websocketManagerCommandTests,
	} {
		for i := range tests {
			command, _ := tests[i].split()
			tested[command] = true
		}
	}
	commands := leafCommands("", testApp().Commands)
	require.NotEmpty(t, commands, "newApp must return its commands")
	for _, command := range commands {
		assert.Truef(t, tested[command], "command %q should have a test", command)
	}
}

// getInfoServer answers GetInfo with an empty response after calling requested
type getInfoServer struct {
	gctrpc.UnimplementedGoCryptoTraderServiceServer
	requested func()
}

// GetInfo calls requested and returns an empty response
func (s getInfoServer) GetInfo(context.Context, *gctrpc.GetInfoRequest) (*gctrpc.GetInfoResponse, error) {
	s.requested()
	return &gctrpc.GetInfoResponse{}, nil
}

func TestRejectPositionalArguments(t *testing.T) {
	errBefore := errors.New("before called")
	tests := []struct {
		name    string
		args    []string
		wantErr error
	}{
		{name: "named flag", args: []string{"gctcli", "parent", "child", "--value", "set"}},
		{name: "global flag", args: []string{"gctcli", "--host", "localhost", "parent", "child", "--value", "set"}},
		{name: "child before hook", args: []string{"gctcli", "parent", "child", "--value", "before"}, wantErr: errBefore},
		{name: "parent positional", args: []string{"gctcli", "parent", "unexpected"}, wantErr: errPositionalArgument},
		{name: "child positional", args: []string{"gctcli", "parent", "child", "unexpected"}, wantErr: errPositionalArgument},
		{name: "trailing positional", args: []string{"gctcli", "parent", "child", "--value", "set", "unexpected"}, wantErr: errPositionalArgument},
		{name: "empty positional", args: []string{"gctcli", "parent", "child", ""}, wantErr: errPositionalArgument},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			command := &cli.Command{
				Name: "parent",
				Subcommands: []*cli.Command{{
					Name:  "child",
					Flags: []cli.Flag{&cli.StringFlag{Name: "value"}},
					Before: func(c *cli.Context) error {
						if c.String("value") == "before" {
							return errBefore
						}
						return nil
					},
				}},
			}
			rejectPositionalArguments([]*cli.Command{command})
			app := &cli.App{Flags: []cli.Flag{&cli.StringFlag{Name: "host"}}, Commands: []*cli.Command{command}}
			err := app.Run(tc.args)
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr, "command should return the expected error")
				return
			}
			assert.NoError(t, err, "valid flags should run without error")
		})
	}

	t.Run("original before", func(t *testing.T) {
		command := &cli.Command{Name: "test", Flags: []cli.Flag{&cli.StringFlag{Name: "value"}}, Before: func(*cli.Context) error { return errBefore }}
		rejectPositionalArguments([]*cli.Command{command})
		app := &cli.App{Commands: []*cli.Command{command}}
		assert.ErrorIs(t, app.Run([]string{"gctcli", "test", "--value", "set"}), errBefore, "original before hook should be preserved")
	})
}

func TestMainRejectsPositionalArguments(t *testing.T) {
	t.Parallel()
	if os.Getenv("GCTCLI_TEST_MAIN") == "1" {
		os.Args = []string{"gctcli", "--cert", os.DevNull, "getexchanges", "unexpected"}
		main()
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMainRejectsPositionalArguments$") //nolint:gosec // re-runs this test binary to exercise main
	cmd.Env = append(os.Environ(), "GCTCLI_TEST_MAIN=1")
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "main must exit with an error")
	assert.Contains(t, string(out), errPositionalArgument.Error(), "main should reject the positional argument")
}

func TestMainShowsRequiredFlags(t *testing.T) {
	t.Parallel()
	if os.Getenv("GCTCLI_TEST_HELP") == "1" {
		os.Args = []string{"gctcli", "getticker", "--help"}
		main()
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMainShowsRequiredFlags$") //nolint:gosec // re-runs this test binary to exercise main
	cmd.Env = append(os.Environ(), "GCTCLI_TEST_HELP=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "main must show command help")
	assert.Contains(t, string(out), "(required)", "command help should mark required flags")
}

func TestRequiredCommandFlags(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		command  *cli.Command
		flagName string
		required bool
	}{
		{name: "ticker exchange", command: getTickerCommand, flagName: "exchange", required: true},
		{name: "ticker pair", command: getTickerCommand, flagName: "pair", required: true},
		{name: "ticker asset", command: getTickerCommand, flagName: "asset", required: true},
		{name: "submit side", command: submitOrderCommand, flagName: "side", required: true},
		{name: "submit amount", command: submitOrderCommand, flagName: "amount", required: true},
		{name: "submit margin optional", command: submitOrderCommand, flagName: "margintype"},
		{name: "submit client ID optional", command: submitOrderCommand, flagName: "client_id"},
		{name: "submit client order ID optional", command: submitOrderCommand, flagName: "client_order_id"},
		{name: "cancel pair optional", command: cancelOrderCommand, flagName: "pair"},
		{name: "open interest pair optional", command: futuresCommands.Command("getopeninterest"), flagName: "pair"},
		{name: "set leverage margin type optional", command: futuresCommands.Command("setleverage"), flagName: "margintype"},
		{name: "get leverage margin type optional", command: futuresCommands.Command("getleverage"), flagName: "margintype"},
		{name: "change position margin type optional", command: futuresCommands.Command("changepositionmargin"), flagName: "margintype"},
		{name: "enable subsystem", command: enableSubsystemCommand, flagName: "subsystem", required: true},
		{name: "portfolio address", command: addPortfolioAddressCommand, flagName: "address", required: true},
		{name: "portfolio coin type", command: addPortfolioAddressCommand, flagName: "coin_type", required: true},
		{name: "deposit address cryptocurrency", command: getCryptocurrencyDepositAddressCommand, flagName: "cryptocurrency", required: true},
		{name: "withdraw currency", command: withdrawCryptocurrencyFundsCommand, flagName: "currency", required: true},
		{name: "withdraw amount", command: withdrawCryptocurrencyFundsCommand, flagName: "amount", required: true},
		{name: "withdrawal ID", command: withdrawalRequestCommand.Command("byid"), flagName: "id", required: true},
		{name: "logger name", command: getLoggerDetailsCommand, flagName: "logger", required: true},
		{name: "enable pairs", command: exchangePairManagerCommand.Command("enable"), flagName: "pairs", required: true},
		{name: "set margin type required", command: futuresCommands.Command("setmargintype"), flagName: "margintype", required: true},
		{name: "set proxy optional", command: websocketManagerCommand.Command("setproxy"), flagName: "proxy"},
		{name: "set URL optional", command: websocketManagerCommand.Command("seturl"), flagName: "url"},
		{name: "bank account ID optional", command: withdrawFiatFundsCommand, flagName: "bankaccountid"},
		{name: "nominal percentage optional", command: nominal, flagName: "percent"},
		{name: "whale bomb price optional", command: whaleBombCommand, flagName: "price"},
		{name: "margin rates currency", command: getMarginRatesHistoryCommand, flagName: "currency", required: true},
		{name: "job id alternative", command: dataHistoryCommands.Command("getajob"), flagName: "id"},
		{name: "job nickname alternative", command: dataHistoryCommands.Command("getajob"), flagName: "nickname"},
		{name: "logger level", command: setLoggerDetailsCommand, flagName: "level", required: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, flag := range tc.command.Flags {
				if flag.Names()[0] != tc.flagName {
					continue
				}
				required, ok := flag.(cli.RequiredFlag)
				require.True(t, ok, "flag must expose whether it is required")
				assert.Equal(t, tc.required, required.IsRequired(), "flag should retain its required state")
				return
			}
			require.FailNowf(t, "command must define the expected flag", "flag %q missing from %s", tc.flagName, tc.command.Name)
		})
	}
}

func TestMainShowsParentCommandPlaceholder(t *testing.T) {
	t.Parallel()
	if os.Getenv("GCTCLI_TEST_PARENT_HELP") == "1" {
		os.Args = []string{"gctcli", "futures", "--help"}
		main()
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMainShowsParentCommandPlaceholder$") //nolint:gosec // re-runs this test binary to exercise main
	cmd.Env = append(os.Environ(), "GCTCLI_TEST_PARENT_HELP=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "main must show parent command help")
	assert.Contains(t, string(out), "gctcli futures [command options] <command>", "parent help should show a command placeholder")
}

func TestSetupClient(t *testing.T) {
	if certFile := os.Getenv("GCTCLI_TEST_SETUP_CLIENT_CERT"); certFile != "" {
		os.Args = []string{"gctcli", "--rpchost", os.Getenv("GCTCLI_TEST_SETUP_CLIENT_HOST"), "--cert", certFile, "--timeout", "10s", "getinfo"}
		main()
		return
	}
	// The CLI connection settings are process-wide singletons
	previousHost, previousCert := host, certPath
	t.Cleanup(func() { host, certPath = previousHost, previousCert })
	host = "localhost:9052"
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	srv.Close()
	rsaCertFile := filepath.Join(t.TempDir(), "cert.pem")
	require.NoError(t, os.WriteFile(rsaCertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600), "WriteFile must not error")
	rsaCertErr := grpcclient.CheckCertificateAlgorithm(rsaCertFile)
	require.ErrorIs(t, rsaCertErr, grpcclient.ErrCertificateNotMLDSA87, "CheckCertificateAlgorithm must report the RSA certificate")
	tlsDir := t.TempDir()
	require.NoError(t, grpcserver.GenerateCert(tlsDir), "GenerateCert must not error")
	for _, tc := range []struct {
		name, certFile, wantOutput string
		wantErr                    error
	}{
		{name: "warns about a certificate not signed with ML-DSA-87", certFile: rsaCertFile, wantOutput: "Warning: " + rsaCertErr.Error() + "\n"},
		{name: "does not warn about a generated certificate", certFile: filepath.Join(tlsDir, "cert.pem")},
		{name: "does not warn about a missing certificate", certFile: filepath.Join(t.TempDir(), "cert.pem"), wantErr: fs.ErrNotExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			certPath = tc.certFile
			var errOutput strings.Builder
			c := cli.NewContext(&cli.App{ErrWriter: &errOutput}, flag.NewFlagSet(t.Name(), flag.ContinueOnError), nil)
			c.Context = t.Context()
			conn, cancel, err := setupClient(c)
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr, "setupClient should return the certificate error")
			} else {
				require.NoError(t, err, "setupClient must not error")
				cancel()
				assert.NoError(t, conn.Close(), "Close should not error")
			}
			assert.Equal(t, tc.wantOutput, errOutput.String(), "setupClient should write only the expected warning")
		})
	}

	t.Run("warns once on stderr before a command sends its request", func(t *testing.T) {
		// The child writes to files directly, so stderr holds all it printed before its request reaches the server
		outputDir := t.TempDir()
		stdout, err := os.Create(filepath.Join(outputDir, "stdout"))
		require.NoError(t, err, "Create must not error")
		t.Cleanup(func() { assert.NoError(t, stdout.Close(), "Close should not error") })
		stderr, err := os.Create(filepath.Join(outputDir, "stderr"))
		require.NoError(t, err, "Create must not error")
		t.Cleanup(func() { assert.NoError(t, stderr.Close(), "Close should not error") })
		var mu sync.Mutex
		var stderrAtRequests []string
		server := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&srv.TLS.Certificates[0])))
		gctrpc.RegisterGoCryptoTraderServiceServer(server, getInfoServer{requested: func() {
			logged, err := os.ReadFile(stderr.Name())
			assert.NoError(t, err, "ReadFile should not error")
			mu.Lock()
			defer mu.Unlock()
			stderrAtRequests = append(stderrAtRequests, string(logged))
		}})
		listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err, "Listen must not error")
		served := make(chan error, 1)
		go func() { served <- server.Serve(listener) }()
		t.Cleanup(func() {
			server.Stop()
			assert.NoError(t, <-served, "Serve should not error")
		})
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSetupClient$") //nolint:gosec // re-runs this test binary to exercise main
		cmd.Env = append(os.Environ(), "GCTCLI_TEST_SETUP_CLIENT_CERT="+rsaCertFile, "GCTCLI_TEST_SETUP_CLIENT_HOST="+listener.Addr().String())
		cmd.Stdout, cmd.Stderr = stdout, stderr
		require.NoError(t, cmd.Run(), "main must complete the command")
		mu.Lock()
		atRequests := slices.Clone(stderrAtRequests)
		mu.Unlock()
		require.Len(t, atRequests, 1, "main must send one request")
		assert.Equal(t, 1, strings.Count(atRequests[0], "Warning: "+rsaCertErr.Error()+"\n"), "main should print the warning before it sends its request")
		logged, err := os.ReadFile(stderr.Name())
		require.NoError(t, err, "ReadFile must not error")
		var warnings int
		for line := range strings.Lines(string(logged)) {
			if strings.HasPrefix(line, "Warning: ") {
				warnings++
			}
		}
		assert.Equal(t, 1, warnings, "main should print one warning")
		output, err := os.ReadFile(stdout.Name())
		require.NoError(t, err, "ReadFile must not error")
		assert.NotContains(t, string(output), "Warning", "main should not print the warning to stdout")
	})
}
