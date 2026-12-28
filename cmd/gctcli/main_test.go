package main

import (
	"context"
	"encoding/pem"
	"errors"
	"flag"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcclient"
	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcserver"
	"github.com/urfave/cli/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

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
		{name: "submit amount optional", command: submitOrderCommand, flagName: "amount"},
		{name: "submit quote amount optional", command: submitOrderCommand, flagName: "quote_amount"},
		{name: "submit margin optional", command: submitOrderCommand, flagName: "margintype"},
		{name: "submit client ID optional", command: submitOrderCommand, flagName: "client_id"},
		{name: "submit client order ID optional", command: submitOrderCommand, flagName: "client_order_id"},
		{name: "cancel pair optional", command: cancelOrderCommand, flagName: "pair"},
		{name: "cancel all exchange", command: cancelAllOrdersCommand, flagName: "exchange", required: true},
		{name: "cancel all asset", command: cancelAllOrdersCommand, flagName: "asset", required: true},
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

func TestWithdrawalRequestByExchangeID(t *testing.T) {
	for _, tc := range []struct {
		limit   string
		wantErr error
	}{
		{limit: "2147483648", wantErr: errWithdrawalLimitOutOfRange},
		{limit: "-2147483649", wantErr: errWithdrawalLimitOutOfRange},
		{limit: "2147483647", wantErr: os.ErrNotExist},
		{limit: "-2147483648", wantErr: os.ErrNotExist},
	} {
		t.Run(tc.limit, func(t *testing.T) {
			app := &cli.App{Commands: []*cli.Command{withdrawalRequestCommand}}
			err := app.Run([]string{"gctcli", "withdrawalrequesthistory", "byexchange", "--exchange", "Binance", "--asset", "spot", "--limit", tc.limit})
			assert.ErrorIs(t, err, tc.wantErr, "limit should be rejected only outside the int32 range")
		})
	}
}

func TestWithdrawalRequestByDate(t *testing.T) {
	for _, tc := range []struct {
		limit   string
		wantErr error
	}{
		{limit: "2147483648", wantErr: errWithdrawalLimitOutOfRange},
		{limit: "-2147483649", wantErr: errWithdrawalLimitOutOfRange},
		{limit: "2147483647", wantErr: os.ErrNotExist},
		{limit: "-2147483648", wantErr: os.ErrNotExist},
	} {
		t.Run(tc.limit, func(t *testing.T) {
			app := &cli.App{Commands: []*cli.Command{withdrawalRequestCommand}}
			err := app.Run([]string{"gctcli", "withdrawalrequesthistory", "bydate", "--exchange", "Binance", "--limit", tc.limit})
			assert.ErrorIs(t, err, tc.wantErr, "limit should be rejected only outside the int32 range")
		})
	}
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
