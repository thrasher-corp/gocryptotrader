package main

import (
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/urfave/cli/v2"
)

func TestCommandFlagValues(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		command  *cli.Command
		baseArgs []string
		args     []string
		defaults map[string]any
		values   map[string]any
	}{
		{
			name: "ticker required flags", command: getTickerCommand,
			values: map[string]any{"exchange": "Binance", "pair": "BTC-USDT", "asset": "spot"},
		},
		{
			name: "candle identity aliases", command: getHistoricCandlesExtendedCommand,
			baseArgs: []string{"-e=Binance", "-p=BTC-USDT", "-a=spot"},
			values:   map[string]any{"exchange": "Binance", "pair": "BTC-USDT", "asset": "spot"},
		},
		{
			name: "futures identity aliases", command: futuresCommands.Command("getleverage"),
			baseArgs: []string{"-e=Binance", "-p=BTC-USDT", "-a=futures"},
			values:   map[string]any{"exchange": "Binance", "pair": "BTC-USDT", "asset": "futures"},
		},
		{
			name: "cancel required side and optional pair", command: cancelOrderCommand,
			baseArgs: []string{"--exchange=Binance", "--asset=spot", "--order_id=123", "--side=buy"},
			args:     []string{"--pair=BTC-USDT"},
			defaults: map[string]any{"pair": ""},
			values:   map[string]any{"pair": "BTC-USDT", "side": "buy"},
		},
		{
			name: "open interest optional asset and pair", command: futuresCommands.Command("getopeninterest"),
			baseArgs: []string{"-e=Binance"},
			args:     []string{"-a=futures", "-p=BTC-USDT"},
			defaults: map[string]any{"asset": "", "pair": ""},
			values:   map[string]any{"asset": "futures", "pair": "BTC-USDT"},
		},
		{
			name: "modify optional amount", command: modifyOrderCommand,
			baseArgs: []string{"--exchange=Binance", "--asset=spot", "--pair=BTC-USDT", "--order_id=123"},
			args:     []string{"--amount=2.5"},
			defaults: map[string]any{"amount": float64(0)},
			values:   map[string]any{"amount": 2.5},
		},
		{
			name: "submit required side and amount", command: submitOrderCommand,
			baseArgs: []string{"--exchange=Binance", "--asset=spot", "--pair=BTC-USDT", "--side=buy", "--type=market", "--amount=2.5"},
			values:   map[string]any{"side": "buy", "amount": 2.5},
		},
		{
			name: "Bollinger bands", command: technicalAnalysisCommand.Command("bbands"),
			args:     []string{"--stddevdown=0", "--stddevup=2.5", "--period=0", "--movingaveragetype=ema", "-g=60"},
			defaults: map[string]any{"stddevdown": 1.5, "stddevup": 1.5, "period": int64(9), "movingaveragetype": "sma", "granularity": int64(86400)},
			values:   map[string]any{"stddevdown": float64(0), "stddevup": 2.5, "period": int64(0), "movingaveragetype": "ema", "granularity": int64(60)},
		},
		{
			name: "MACD", command: technicalAnalysisCommand.Command("macd"),
			args:     []string{"--fastperiod=0", "--slowperiod=30"},
			defaults: map[string]any{"fastperiod": int64(12), "slowperiod": int64(26), "period": int64(9)},
			values:   map[string]any{"fastperiod": int64(0), "slowperiod": int64(30), "period": int64(9)},
		},
		{
			name: "historic candles fill alias", command: getHistoricCandlesCommand,
			args:     []string{"--fill", "--rangesize=0", "-g=60"},
			defaults: map[string]any{"fillmissingdatawithtrades": false, "rangesize": int64(10), "granularity": int64(86400)},
			values:   map[string]any{"fillmissingdatawithtrades": true, "rangesize": int64(0), "granularity": int64(60)},
		},
		{
			name: "historic candles explicit false", command: getHistoricCandlesCommand,
			args:     []string{"--fillmissingdatawithtrades=false"},
			defaults: map[string]any{"fillmissingdatawithtrades": false},
			values:   map[string]any{"fillmissingdatawithtrades": false},
		},
		{
			name: "extended candles", command: getHistoricCandlesExtendedCommand,
			args:     []string{"--fill=false", "--sync=false", "--db=true", "-i=60", "--start=2020-01-01 00:00:00"},
			defaults: map[string]any{"fillmissingdatawithtrades": false, "sync": false, "db": false, "interval": int64(86400)},
			values:   map[string]any{"fillmissingdatawithtrades": false, "sync": false, "db": true, "interval": int64(60), "start": time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local)},
		},
		{
			name: "save candles", command: dataHistoryJobCommands.Command("savecandles"),
			args:     []string{"--request_size_limit=0", "--max_retry_attempts=0", "--batch_size=0", "--upsert=false", "--overwrite_existing_data=true"},
			defaults: map[string]any{"request_size_limit": uint64(500), "max_retry_attempts": uint64(3), "batch_size": uint64(3), "upsert": false, "overwrite_existing_data": false},
			values:   map[string]any{"request_size_limit": uint64(0), "max_retry_attempts": uint64(0), "batch_size": uint64(0), "upsert": false, "overwrite_existing_data": true},
		},
		{
			name: "save trades", command: dataHistoryJobCommands.Command("savetrades"),
			args:     []string{"--request_size_limit=20"},
			defaults: map[string]any{"request_size_limit": uint64(10)},
			values:   map[string]any{"request_size_limit": uint64(20), "interval": uint64(60)},
		},
		{
			name: "convert trades", command: dataHistoryJobCommands.Command("converttrades"),
			args:     []string{"--request_size_limit=20"},
			defaults: map[string]any{"request_size_limit": uint64(500)},
			values:   map[string]any{"request_size_limit": uint64(20), "interval": uint64(60)},
		},
		{
			name: "convert candles", command: dataHistoryJobCommands.Command("convertcandles"),
			args:     []string{"--conversion_interval=300", "--overwrite_existing_data=false"},
			defaults: map[string]any{"request_size_limit": uint64(500), "overwrite_existing_data": false},
			values:   map[string]any{"conversion_interval": uint64(300), "overwrite_existing_data": false},
		},
		{
			name: "validate candles replace", command: dataHistoryJobCommands.Command("validatecandles"),
			args:     []string{"--replace_on_issue=true", "--comparison_decimal_places=0"},
			defaults: map[string]any{"replace_on_issue": false, "request_size_limit": uint64(50), "comparison_decimal_places": uint64(3)},
			values:   map[string]any{"replace_on_issue": true, "comparison_decimal_places": uint64(0)},
		},
		{
			name: "validate candles explicit false", command: dataHistoryJobCommands.Command("validatecandles"),
			args:     []string{"--replace_on_issue=false"},
			defaults: map[string]any{"replace_on_issue": false},
			values:   map[string]any{"replace_on_issue": false},
		},
		{
			name: "validate candles bare boolean", command: dataHistoryJobCommands.Command("validatecandles"),
			args:     []string{"--replace_on_issue"},
			defaults: map[string]any{"replace_on_issue": false},
			values:   map[string]any{"replace_on_issue": true},
		},
		{
			name: "secondary validation", command: dataHistoryJobCommands.Command("secondaryvalidatecandles"),
			args:     []string{"--comparison_decimal_places=6"},
			defaults: map[string]any{"comparison_decimal_places": uint64(3), "request_size_limit": uint64(50)},
			values:   map[string]any{"comparison_decimal_places": uint64(6)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// cli mutates flag metadata during parsing; each subtest owns its definitions.
			flags := make([]cli.Flag, 0, len(tc.command.Flags))
			for _, f := range tc.command.Flags {
				switch f := f.(type) {
				case *cli.StringFlag:
					copyFlag := *f
					flags = append(flags, &copyFlag)
				case *cli.TimestampFlag:
					copyFlag, value := *f, *f.Value
					copyFlag.Value = &value
					flags = append(flags, &copyFlag)
				case *cli.Int64Flag:
					copyFlag := *f
					flags = append(flags, &copyFlag)
				case *cli.Uint64Flag:
					copyFlag := *f
					flags = append(flags, &copyFlag)
				case *cli.Float64Flag:
					copyFlag := *f
					flags = append(flags, &copyFlag)
				case *cli.BoolFlag:
					copyFlag := *f
					flags = append(flags, &copyFlag)
				default:
					require.FailNowf(t, "flag type must be supported", "unsupported flag type %T", f)
				}
			}

			baseArgs := []string{"gctcli", tc.command.Name}
			if tc.baseArgs != nil {
				baseArgs = append(baseArgs, tc.baseArgs...)
			} else {
				baseArgs = append(baseArgs, "--exchange=Binance", "--pair=BTC-USDT", "--asset=spot")
			}
			if tc.command.Name == "convertcandles" {
				baseArgs = append(baseArgs, "--conversion_interval=300")
			}
			if tc.command == dataHistoryJobCommands.Command(tc.command.Name) {
				baseArgs = append(baseArgs, "--nickname=job", "--interval=60")
			}
			if tc.command.Name == "secondaryvalidatecandles" {
				baseArgs = append(baseArgs, "--secondary_exchange=OKX")
			}

			var contexts []*cli.Context
			for _, args := range [][]string{tc.args, nil} {
				command := &cli.Command{Name: tc.command.Name, HideHelp: true, Flags: flags, Action: func(c *cli.Context) error {
					contexts = append(contexts, c)
					return nil
				}}
				app := &cli.App{HideHelp: true, Writer: io.Discard, ErrWriter: io.Discard, Commands: []*cli.Command{command}}
				require.NoError(t, app.Run(append(baseArgs, args...)), "command flags must parse")
			}

			require.Len(t, contexts, 2, "both invocations must reach the action")
			for name, want := range tc.values {
				got := contexts[0].Value(name)
				if date, ok := got.(cli.Timestamp); ok {
					got = *date.Value()
				}
				assert.Equal(t, want, got, "earlier command values should survive a subsequent parse")
			}
			for name, want := range tc.defaults {
				assert.Equal(t, want, contexts[1].Value(name), "omitted flags should retain their command defaults")
			}

			for omitted, arg := range baseArgs[2:] {
				missingName, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
				for _, f := range flags {
					if slices.Contains(f.Names(), missingName) {
						missingName = f.Names()[0]
						break
					}
				}
				args := append([]string{"gctcli", tc.command.Name}, baseArgs[2:omitted+2]...)
				args = append(args, baseArgs[omitted+3:]...)
				called := false
				command := &cli.Command{Name: tc.command.Name, HideHelp: true, Flags: flags, Action: func(*cli.Context) error {
					called = true
					return nil
				}}
				app := &cli.App{HideHelp: true, Writer: io.Discard, ErrWriter: io.Discard, Commands: []*cli.Command{command}}
				err := app.Run(args)
				require.Error(t, err, "omitting a required flag must fail after successful parses")
				assert.Contains(t, err.Error(), missingName, "error should identify the missing required flag")
				assert.False(t, called, "missing required flags should prevent the action")
			}
		})
	}
}

// flagHelp returns the help text of each flag which command shows, its default included, by the flag's name
func flagHelp(command *cli.Command) map[string]string {
	help := make(map[string]string)
	for _, f := range command.VisibleFlags() {
		help[f.Names()[0]] = f.String()
	}
	return help
}

func TestCommandFlagUsage(t *testing.T) {
	t.Parallel()

	commands := leafCommands("", testApp().Commands)

	t.Run("each flag has its own text", func(t *testing.T) {
		t.Parallel()
		for path, command := range commands {
			described := make(map[string]string)
			for _, f := range command.VisibleFlags() {
				name := f.Names()[0]
				flag, ok := f.(cli.DocGenerationFlag)
				require.Truef(t, ok, "%s --%s must have help text", path, name)
				usage := strings.TrimSpace(flag.GetUsage())
				assert.NotEmptyf(t, usage, "%s should describe --%s", path, name)
				assert.Emptyf(t, described[usage], "%s should not describe --%s as it does another flag", path, name)
				described[usage] = name
			}
		}
	})

	t.Run("dates", func(t *testing.T) {
		t.Parallel()
		var dates int
		for path, command := range commands {
			for _, f := range command.Flags {
				name := f.Names()[0]
				if !slices.Contains([]string{startFlagName, endFlagName, startDateFlagName, endDateFlagName}, name) {
					continue
				}
				dates++
				flag, ok := f.(*cli.TimestampFlag)
				require.Truef(t, ok, "%s --%s must take a date", path, name)
				assert.Equalf(t, path == "datahistory getjobsbetweendates", flag.Required, "%s --%s should be required only if it has no default", path, name)
				if !flag.Required {
					_, err := time.Parse(strconv.Quote(time.DateTime), flag.GetDefaultText())
					assert.NoErrorf(t, err, "%s --%s should show a default which can be pasted into a shell", path, name)
				}
				want := "the " + strings.TrimSuffix(name, "_date") + " date in local time"
				switch {
				case path == "trade findmissingsavedtradeintervals":
					want += ", rounded down to the nearest UTC hour"
				case path == "trade gethistoric" && name == endFlagName:
					want += ". WARNING: large date ranges may take considerable time"
				case strings.HasSuffix(name, "_date"):
					want += ", formatted as: " + time.DateTime
				}
				assert.Equalf(t, want, flag.GetUsage(), "%s should say which date --%s is, its zone and whether it is rounded", path, name)
			}
		}
		assert.NotZero(t, dates, "commands should have date flags")
	})

	for _, tc := range []struct{ command, flagName, want string }{
		{
			command: "datahistory addjob savetrades", flagName: intervalFlagName,
			want: "--interval value\tthe interval in seconds to split the job into, from 60(1min) to 14400(4h). The server refuses any other (default: 0)",
		},
		{
			command: "findmissingsavedcandleintervals", flagName: intervalFlagName,
			want: "--interval value, -i value\tthe interval in seconds of the candles to look for: 1, 60(1min), 3600(1h) or 86400(1d) (default: 86400)",
		},
		{
			command: "datahistory removeprerequisite", flagName: "nickname",
			want: "--nickname value\tbinance-spot-btc-usdt-2019-trades",
		},
		{
			command: "futures setcollateralmode", flagName: "collateralmode",
			want: "--collateralmode value, --collateral value, --cm value, -c value\tthe collateral mode type, such as 'single' or 'multi'",
		},
		{
			command: "getauditevent", flagName: "order",
			want: "--order value, -o value\tthe order of the results: 'asc' for oldest first or 'desc' for newest first (default: \"asc\")",
		},
		{
			command: "technicalanalysis coco", flagName: "comparisonasset",
			want: "--comparisonasset value, --ca value, --casset value, --oa value, --otherasset value\tthe other asset - if not supplied will default to initial asset",
		},
	} {
		t.Run(tc.command+" "+tc.flagName, func(t *testing.T) {
			t.Parallel()
			command := commands[tc.command]
			require.NotNil(t, command, "leafCommands must return the command")
			assert.Equal(t, tc.want, flagHelp(command)[tc.flagName], "help should describe the flag")
		})
	}

	t.Run("conversion interval", func(t *testing.T) {
		t.Parallel()
		command := commands["datahistory addjob convertcandles"]
		require.NotNil(t, command, "leafCommands must return the convertcandles command")
		help := flagHelp(command)
		require.Contains(t, help, intervalFlagName, "help must show the interval to convert from")
		assert.Contains(t, help["conversion_interval"], "Must be a longer whole multiple of --interval, and neither can be a calendar interval", "help should say which intervals the server accepts")
		for days := range 366 {
			if interval := kline.Interval(days) * kline.OneDay; interval.IsCalendar() {
				seconds := `\b` + strconv.FormatInt(int64(interval.Duration()/time.Second), 10) + `\b`
				assert.Regexp(t, seconds, help["conversion_interval"], "help should list each calendar interval, which the server refuses")
				assert.NotRegexp(t, seconds, help[intervalFlagName], "help should not offer a calendar interval to convert from")
			}
		}
	})
}

func TestDateFlag(t *testing.T) {
	t.Parallel()

	given := time.Date(2020, 1, 2, 3, 4, 5, 0, time.Local)
	for _, tc := range []struct {
		name    string
		args    []string
		want    time.Time
		wantErr string
	}{
		{name: "default in whole seconds", want: time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local)},
		{name: "local time", args: []string{"--start=2020-01-02 03:04:05"}, want: given},
		{name: "alias", args: []string{"-s=2020-01-02 03:04:05"}, want: given},
		{name: "date without a time", args: []string{"--start=2020-01-02"}, wantErr: `invalid value "2020-01-02" for flag -start`},
		{name: "empty", args: []string{"--start="}, wantErr: `invalid value "" for flag -start`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			date := dateFlag(startFlagName, startUsage, time.Date(2026, 1, 2, 3, 4, 5, 6, time.Local), "s")
			assert.Equal(t, "--start value, -s value\t"+startUsage+" (default: \"2026-01-02 03:04:05\")", date.String(), "help should show the default as a shell takes it")
			var got *time.Time
			app := &cli.App{HideHelp: true, Writer: io.Discard, ErrWriter: io.Discard, Flags: []cli.Flag{date}, Action: func(c *cli.Context) error {
				got = c.Timestamp(startFlagName)
				return nil
			}}
			err := app.Run(append([]string{"gctcli"}, tc.args...))
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr, "Run should refuse the date")
				assert.Nil(t, got, "a refused date should not reach the command")
				return
			}
			require.NoError(t, err, "Run must not error")
			require.NotNil(t, got, "Timestamp must return a date")
			assert.Equal(t, tc.want, *got, "Timestamp should return the date")
		})
	}

	t.Run("required without a default", func(t *testing.T) {
		t.Parallel()
		date := dateFlag(startFlagName, startUsage, time.Time{})
		assert.Equal(t, "--start value\t"+startUsage, date.String(), "help should show no default")
		app := &cli.App{HideHelp: true, Writer: io.Discard, ErrWriter: io.Discard, Flags: []cli.Flag{date}}
		assert.ErrorContains(t, app.Run([]string{"gctcli"}), `Required flag "start" not set`, "Run should refuse to go without the date")
	})
}
