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
	"github.com/thrasher-corp/gocryptotrader/backtester/btrpc"
	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcclient"
	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcserver"
	"github.com/urfave/cli/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// listAllTasksServer answers ListAllTasks with an empty response after calling requested
type listAllTasksServer struct {
	btrpc.UnimplementedBacktesterServiceServer
	requested func()
}

// ListAllTasks calls requested and returns an empty response
func (s listAllTasksServer) ListAllTasks(context.Context, *btrpc.ListAllTasksRequest) (*btrpc.ListAllTasksResponse, error) {
	s.requested()
	return &btrpc.ListAllTasksResponse{}, nil
}

func TestRejectPositionalArguments(t *testing.T) {
	errBefore := errors.New("before called")
	tests := []struct {
		name    string
		args    []string
		wantErr error
	}{
		{name: "named flag", args: []string{"btcli", "parent", "child", "--value", "set"}},
		{name: "global flag", args: []string{"btcli", "--host", "localhost", "parent", "child", "--value", "set"}},
		{name: "child before hook", args: []string{"btcli", "parent", "child", "--value", "before"}, wantErr: errBefore},
		{name: "parent positional", args: []string{"btcli", "parent", "unexpected"}, wantErr: errPositionalArgument},
		{name: "child positional", args: []string{"btcli", "parent", "child", "unexpected"}, wantErr: errPositionalArgument},
		{name: "trailing positional", args: []string{"btcli", "parent", "child", "--value", "set", "unexpected"}, wantErr: errPositionalArgument},
		{name: "empty positional", args: []string{"btcli", "parent", "child", ""}, wantErr: errPositionalArgument},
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
		assert.ErrorIs(t, app.Run([]string{"btcli", "test", "--value", "set"}), errBefore, "original before hook should be preserved")
	})
}

func TestJSONOutput(t *testing.T) {
	// These cases replace os.Stdout, so they run in order
	output, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	require.NoError(t, err, "Create must not error")
	stdout := os.Stdout
	defer func() { os.Stdout = stdout }()
	os.Stdout = output

	t.Run("prints indented JSON", func(t *testing.T) {
		require.NoError(t, jsonOutput(map[string]bool{"started": true}), "jsonOutput must not error")
		printed, err := os.ReadFile(output.Name())
		require.NoError(t, err, "ReadFile must not error")
		assert.Equal(t, "{\n \"started\": true\n}", string(printed), "jsonOutput should print the value")
	})
	t.Run("value which JSON can't hold", func(t *testing.T) {
		err := jsonOutput(make(chan int))
		assert.ErrorIs(t, err, errPrintResponse, "jsonOutput should return the printing error")
		assert.ErrorContains(t, err, "chan int", "jsonOutput should return the encoding error")
	})
	require.NoError(t, output.Close(), "Close must not error")
	t.Run("failed write", func(t *testing.T) {
		err := jsonOutput("reply")
		assert.ErrorIs(t, err, errPrintResponse, "jsonOutput should return the printing error")
		assert.ErrorIs(t, err, fs.ErrClosed, "jsonOutput should return the write error")
	})
}

func TestMainRejectsPositionalArguments(t *testing.T) {
	t.Parallel()
	if os.Getenv("BTCLI_TEST_MAIN") == "1" {
		os.Args = []string{"btcli", "--cert", os.DevNull, "listalltasks", "unexpected"}
		main()
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMainRejectsPositionalArguments$") //nolint:gosec // re-runs this test binary to exercise main
	cmd.Env = append(os.Environ(), "BTCLI_TEST_MAIN=1")
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "main must exit with an error")
	assert.Contains(t, string(out), errPositionalArgument.Error(), "main should reject the positional argument")
}

func TestMainShowsRequiredFlags(t *testing.T) {
	t.Parallel()
	if os.Getenv("BTCLI_TEST_HELP") == "1" {
		os.Args = []string{"btcli", "starttask", "--help"}
		main()
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMainShowsRequiredFlags$") //nolint:gosec // re-runs this test binary to exercise main
	cmd.Env = append(os.Environ(), "BTCLI_TEST_HELP=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "main must show command help")
	assert.Contains(t, string(out), "(required)", "command help should mark required flags")
}

func TestSetupClient(t *testing.T) {
	if certFile := os.Getenv("BTCLI_TEST_SETUP_CLIENT_CERT"); certFile != "" {
		os.Args = []string{"btcli", "--rpchost", os.Getenv("BTCLI_TEST_SETUP_CLIENT_HOST"), "--cert", certFile, "--timeout", "10s", "listalltasks"}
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
		btrpc.RegisterBacktesterServiceServer(server, listAllTasksServer{requested: func() {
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
		cmd.Env = append(os.Environ(), "BTCLI_TEST_SETUP_CLIENT_CERT="+rsaCertFile, "BTCLI_TEST_SETUP_CLIENT_HOST="+listener.Addr().String())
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
