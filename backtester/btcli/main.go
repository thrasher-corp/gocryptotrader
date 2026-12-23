package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/gctrpc/grpcclient"
	"github.com/thrasher-corp/gocryptotrader/signaler"
	"github.com/urfave/cli/v2"
	"google.golang.org/grpc"
)

const (
	defaultUsername = "rpcuser"
	defaultPassword = "helloImTheDefaultPassword"
)

var (
	host          string
	username      string
	password      string
	pairDelimiter string
	certPath      string
	timeout       time.Duration
)

const defaultTimeout = time.Second * 30

var (
	errPositionalArgument = errors.New("unexpected positional argument; use named flags")
	errPrintResponse      = errors.New("error printing response")
)

func rejectPositionalArguments(commands []*cli.Command) {
	for _, command := range commands {
		before := command.Before
		command.Before = func(c *cli.Context) error {
			if c.NArg() > 0 && c.Command.Command(c.Args().First()) == nil {
				return fmt.Errorf("%w: %q", errPositionalArgument, c.Args().First())
			}
			if before != nil {
				return before(c)
			}
			return nil
		}
		rejectPositionalArguments(command.Subcommands)
	}
}

func jsonOutput(in any) error {
	if err := json.WriteIndent(os.Stdout, in); err != nil {
		return fmt.Errorf("%w: %w", errPrintResponse, err)
	}
	return nil
}

func setupClient(c *cli.Context) (*grpc.ClientConn, context.CancelFunc, error) {
	conn, err := grpcclient.New(host, certPath, username, password)
	if err != nil {
		return nil, nil, err
	}
	if err := grpcclient.CheckCertificateAlgorithm(certPath); err != nil {
		_, _ = fmt.Fprintln(c.App.ErrWriter, "Warning:", err)
	}

	var cancel context.CancelFunc
	c.Context, cancel = context.WithTimeout(c.Context, timeout)
	return conn, cancel, nil
}

func main() {
	flagString := cli.FlagStringer
	cli.FlagStringer = func(f cli.Flag) string {
		if required, ok := f.(cli.RequiredFlag); ok && required.IsRequired() {
			return flagString(f) + " (required)"
		}
		return flagString(f)
	}
	version := core.Version(true)
	version = strings.Replace(version, "GoCryptoTrader", "GoCryptoTrader Backtester", 1)
	app := cli.NewApp()
	app.Name = "btcli"
	app.Version = version
	app.EnableBashCompletion = true
	app.Usage = "command line interface for managing the backtester daemon"
	app.Flags = []cli.Flag{
		&cli.StringFlag{
			Name:        "rpchost",
			Value:       "localhost:9054",
			Usage:       "the gRPC host to connect to",
			Destination: &host,
		},
		&cli.StringFlag{
			Name:        "rpcuser",
			Value:       defaultUsername,
			Usage:       "the gRPC username",
			Destination: &username,
		},
		&cli.StringFlag{
			Name:        "rpcpassword",
			Value:       defaultPassword,
			Usage:       "the gRPC password",
			Destination: &password,
		},
		&cli.StringFlag{
			Name:        "delimiter",
			Value:       "-",
			Usage:       "the default currency pair delimiter used to standardise currency pair input",
			Destination: &pairDelimiter,
		},
		&cli.StringFlag{
			Name:        "cert",
			Value:       filepath.Join(common.GetDefaultDataDir(runtime.GOOS), "backtester", "tls", "cert.pem"),
			Usage:       "the path to TLS cert of the gRPC server",
			Destination: &certPath,
		},
		&cli.DurationFlag{
			Name:        "timeout",
			Value:       defaultTimeout,
			Usage:       "the default context timeout value for requests",
			Destination: &timeout,
		},
	}
	app.Commands = []*cli.Command{
		executeStrategyFromFileCommand,
		executeStrategyFromConfigCommand,
		listAllTasksCommand,
		startTaskCommand,
		startAllTasksCommand,
		stopTaskCommand,
		stopAllTasksCommand,
		clearTaskCommand,
		clearAllTasksCommand,
	}

	rejectPositionalArguments(app.Commands)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		// Capture cancel for interrupt
		<-signaler.WaitForInterrupt()
		cancel()
		fmt.Println("rpc process interrupted")
		os.Exit(1)
	}()

	err := app.RunContext(ctx, os.Args)
	if err != nil {
		log.Fatal(err)
	}
}
