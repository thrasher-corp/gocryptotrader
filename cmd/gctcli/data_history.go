package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"github.com/urfave/cli/v2"
)

var dataHistoryCommands = &cli.Command{
	Name:      "datahistory",
	Usage:     "manage data history jobs to retrieve historic trade or candle data over time",
	ArgsUsage: commandArgsUsage,
	Subcommands: []*cli.Command{
		{
			Name:   "getactivejobs",
			Usage:  "returns all jobs that are currently active",
			Flags:  []cli.Flag{},
			Action: getActiveDataHistoryJobs,
		},
		{
			Name:  "getjobsbetweendates",
			Usage: "returns all jobs with creation dates between the two provided dates",
			Flags: []cli.Flag{
				&cli.StringFlag{
					Name:     startDateFlagName,
					Required: true,
					Usage:    startDateUsage,
				},
				&cli.StringFlag{
					Name:     endDateFlagName,
					Required: true,
					Usage:    endDateUsage,
				},
			},
			Action: getDataHistoryJobsBetween,
		},
		{
			Name:        "getajob",
			Usage:       "returns a job by either its id or nickname",
			Description: "na-na, why don't you get a job?",
			Action:      getDataHistoryJob,
			Flags:       specificJobSubCommands,
		},
		{
			Name:        "getjobwithdetailedresults",
			Usage:       "returns a job by either its nickname along with all its data retrieval results",
			Description: "results may be large",
			Action:      getDataHistoryJob,
			Flags: []cli.Flag{
				requiredNicknameFlag,
			},
		},
		{
			Name:   "getjobstatussummary",
			Usage:  "returns a job with human readable summary of its status",
			Action: getDataHistoryJobSummary,
			Flags: []cli.Flag{
				requiredNicknameFlag,
			},
		},
		dataHistoryJobCommands,
		{
			Name:   "deletejob",
			Usage:  "sets a jobs status to deleted so it no longer is processed",
			Flags:  specificJobSubCommands,
			Action: setDataHistoryJobStatus,
		},
		{
			Name:   "pausejob",
			Usage:  "sets a jobs status to paused so it no longer is processed",
			Flags:  specificJobSubCommands,
			Action: setDataHistoryJobStatus,
		},
		{
			Name:   "unpausejob",
			Usage:  "sets a jobs status to active so it can be processed",
			Flags:  specificJobSubCommands,
			Action: setDataHistoryJobStatus,
		},
		{
			Name:   "updateprerequisite",
			Usage:  "adds or updates a prerequisite job to the job referenced - if the job is active, it will be set as 'paused'",
			Flags:  prerequisiteJobSubCommands,
			Action: setPrerequisiteJob,
		},
		{
			Name:  "removeprerequisite",
			Usage: "removes a prerequisite job from the job referenced - if the job is 'paused', it will be set as 'active'",
			Flags: []cli.Flag{
				requiredNicknameFlag,
			},
			Action: setPrerequisiteJob,
		},
	},
}

var (
	errDataHistoryJobIdentifierRequired  = errors.New("a job ID or nickname must be set")
	errDataHistoryJobIdentifiersConflict = errors.New("set a job ID or nickname, not both")
	errPrerequisiteRequired              = errors.New("prerequisite required")
)

var dataHistoryJobCommands = &cli.Command{
	Name:      "addjob",
	Usage:     "add or update data history jobs",
	ArgsUsage: commandArgsUsage,
	Subcommands: []*cli.Command{
		{
			Name:   "savecandles",
			Usage:  "will fetch candle data from an exchange and save it to the database",
			Flags:  append(baseJobSubCommands, dataHandlingJobSubCommands...),
			Action: upsertDataHistoryJob,
		},
		{
			Name:   "convertcandles",
			Usage:  "convert candles saved to the database to a new resolution eg 1min -> 5min",
			Flags:  append(baseJobSubCommands, candleConvertJobJobSubCommands...),
			Action: upsertDataHistoryJob,
		},
		{
			Name:   "savetrades",
			Usage:  "will fetch trade data from an exchange and save it to the database",
			Flags:  append(baseJobSubCommands, tradeHandlingJobSubCommands...),
			Action: upsertDataHistoryJob,
		},
		{
			Name:   "converttrades",
			Usage:  "convert trades saved to the database to any candle resolution eg 30min",
			Flags:  append(baseJobSubCommands, dataHandlingJobSubCommands...),
			Action: upsertDataHistoryJob,
		},
		{
			Name:   "validatecandles",
			Usage:  "will compare database candle data with API candle data - useful for validating converted trades and candles",
			Flags:  append(baseJobSubCommands, validationJobSubCommands...),
			Action: upsertDataHistoryJob,
		},
		{
			Name:   "secondaryvalidatecandles",
			Usage:  "will compare database candle data with a different exchange's API candle data - ",
			Flags:  append(baseJobSubCommands, secondaryValidationJobSubCommands...),
			Action: upsertDataHistoryJob,
		},
	},
}

var (
	guidExample       = "deadbeef-dead-beef-dead-beef13371337"
	nicknameExample   = "binance-spot-btc-usdt-2019-trades"
	overwriteDataFlag = &cli.BoolFlag{
		Name:  "overwrite_existing_data",
		Usage: "will process and overwrite data if matching data exists at an interval period. if false, will not process or save data",
	}
	comparisonDecimalPlacesFlag = &cli.Uint64Flag{
		Name:  "comparison_decimal_places",
		Usage: "the number of decimal places used to compare against API data for accuracy",
		Value: 3,
	}
	intolerancePercentageFlag = &cli.Float64Flag{
		Name:  "intolerance_percentage",
		Usage: "the percentage by which saved candle data can differ from the API data before it is reported as an issue",
	}
	requestSize500Flag = &cli.Uint64Flag{
		Name:  requestSizeLimitFlagName,
		Usage: "the number of candle intervals to retrieve per request. eg if interval is 1d and request_size_limit is 500, then retrieve 500 intervals per batch",
		Value: 500,
	}
	requestSize50Flag = &cli.Uint64Flag{
		Name:  requestSizeLimitFlagName,
		Usage: "the number of intervals to retrieve per request. eg if interval is 1d and request_size_limit is 50, then retrieve 50 intervals per batch",
		Value: 50,
	}
	requestSize10Flag = &cli.Uint64Flag{
		Name:  requestSizeLimitFlagName,
		Usage: "the number of intervals worth of trades to retrieve per API request. eg if interval is 1m and request_size_limit is 10, then retrieve 10 minutes of trades per batch",
		Value: 10,
	}
	nicknameFlag = &cli.StringFlag{
		Name:  "nickname",
		Usage: nicknameExample,
	}
	requiredNicknameFlag = &cli.StringFlag{
		Name:     "nickname",
		Usage:    nicknameExample,
		Required: true,
	}
	prerequisiteJobSubCommands = []cli.Flag{
		requiredNicknameFlag,
		&cli.StringFlag{
			Name:     prerequisiteJobNicknameFlagName,
			Usage:    prerequisiteJobNicknameUsage,
			Required: true,
		},
	}
	specificJobSubCommands = []cli.Flag{
		&cli.StringFlag{
			Name:  idFlagName,
			Usage: guidExample,
		},
		nicknameFlag,
	}
	jobIntervalFlag = &cli.Uint64Flag{
		Name:     intervalFlagName,
		Usage:    klineMessage,
		Required: true,
	}
	baseJobSubCommands = []cli.Flag{
		requiredNicknameFlag,
		requiredExchangeFlag,
		requiredAssetFlag,
		requiredPairFlag,
		&cli.StringFlag{
			Name:  startDateFlagName,
			Usage: startDateUsage,
			Value: time.Now().AddDate(-1, 0, 0).Format(time.DateTime),
		},
		&cli.StringFlag{
			Name:  endDateFlagName,
			Usage: endDateUsage,
			Value: time.Now().AddDate(0, -1, 0).Format(time.DateTime),
		},
		&cli.Uint64Flag{
			Name:  "max_retry_attempts",
			Usage: "the maximum retry attempts for an interval period before giving up",
			Value: 3,
		},
		&cli.Uint64Flag{
			Name:  "batch_size",
			Usage: "when a job is processed, the number of processing cycles to run. eg a batch size of 3, an interval of 1m and a request_size_limit of 3 will retrieve 3 batches of 3m per cycle",
			Value: 3,
		},
		&cli.StringFlag{
			Name:  prerequisiteJobNicknameFlagName,
			Usage: prerequisiteJobNicknameUsage,
		},
		&cli.BoolFlag{
			Name:  "upsert",
			Usage: "if true, will update an existing job if the nickname is shared. if false, will reject a job if the nickname already exists",
		},
	}
	dataHandlingJobSubCommands = []cli.Flag{
		jobIntervalFlag,
		requestSize500Flag,
		overwriteDataFlag,
	}
	tradeHandlingJobSubCommands = []cli.Flag{
		&cli.Uint64Flag{
			Name:     intervalFlagName,
			Usage:    "the interval in seconds to split the job into, from 60(1min) to 14400(4h). The server replaces any other with 900(15min)",
			Required: true,
		},
		requestSize10Flag,
		overwriteDataFlag,
	}
	candleConvertJobJobSubCommands = []cli.Flag{
		&cli.Uint64Flag{
			Name:     intervalFlagName,
			Usage:    "the interval in seconds of the candles to convert",
			Required: true,
		},
		&cli.Uint64Flag{
			Name:     "conversion_interval",
			Usage:    "the resulting candle interval in seconds. Must be a longer whole multiple of --interval, and neither can be a calendar interval: 2592000(1M), 7776000(3M), 15552000(6M), 23328000(9M) or 31536000(1Y)",
			Required: true,
		},
		requestSize500Flag,
		overwriteDataFlag,
	}
	validationJobSubCommands = []cli.Flag{
		jobIntervalFlag,
		requestSize50Flag,
		comparisonDecimalPlacesFlag,
		intolerancePercentageFlag,
		&cli.BoolFlag{
			Name:  "replace_on_issue",
			Usage: "if true, when the intolerance percentage is exceeded, then the comparison API candle will replace the database candle",
		},
	}
	secondaryValidationJobSubCommands = []cli.Flag{
		jobIntervalFlag,
		&cli.StringFlag{
			Name:     "secondary_exchange",
			Usage:    "the exchange to compare candles data to",
			Required: true,
		},
		requestSize50Flag,
		comparisonDecimalPlacesFlag,
		intolerancePercentageFlag,
	}
)

func getDataHistoryJob(c *cli.Context) error {
	if c.NumFlags() == 0 {
		return cli.ShowSubcommandHelp(c)
	}
	request, err := dataHistoryJobRequest(c)
	if err != nil {
		return err
	}
	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetDataHistoryJobDetails(c.Context, request)
	if err != nil {
		return err
	}
	return jsonOutput(result)
}

func dataHistoryJobRequest(c *cli.Context) (*gctrpc.GetDataHistoryJobDetailsRequest, error) {
	id, nickname, err := dataHistoryJobIdentifier(c)
	if err != nil {
		return nil, err
	}
	request := &gctrpc.GetDataHistoryJobDetailsRequest{
		Id:       id,
		Nickname: nickname,
	}
	if strings.EqualFold(c.Command.Name, "getjobwithdetailedresults") {
		request.FullDetails = true
	}

	return request, nil
}

// dataHistoryJobIdentifier selects one job identifier for commands that accept an ID or nickname.
func dataHistoryJobIdentifier(c *cli.Context) (id, nickname string, err error) {
	if c.IsSet(idFlagName) && c.IsSet("nickname") {
		return "", "", errDataHistoryJobIdentifiersConflict
	}
	id, nickname = c.String(idFlagName), c.String("nickname")
	if id == "" && nickname == "" {
		return "", "", errDataHistoryJobIdentifierRequired
	}
	return id, nickname, nil
}

func getActiveDataHistoryJobs(c *cli.Context) error {
	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetActiveDataHistoryJobs(c.Context,
		&gctrpc.GetInfoRequest{})
	if err != nil {
		return err
	}

	return jsonOutput(result)
}

func upsertDataHistoryJob(c *cli.Context) error {
	var (
		err      error
		dataType int64
	)

	assetType := c.String(assetFlagName)
	if !validAsset(assetType) {
		return errInvalidAsset
	}

	pair := c.String(pairFlagName)
	if !validPair(pair) {
		return errInvalidPair
	}
	p, err := currency.NewPairDelimiter(pair, pairDelimiter)
	if err != nil {
		return fmt.Errorf("cannot process pair: %w", err)
	}

	var s, e time.Time
	s, err = time.ParseInLocation(time.DateTime, c.String(startDateFlagName), time.Local)
	if err != nil {
		return fmt.Errorf("invalid time format for start: %w", err)
	}
	e, err = time.ParseInLocation(time.DateTime, c.String(endDateFlagName), time.Local)
	if err != nil {
		return fmt.Errorf("invalid time format for end: %w", err)
	}

	candleInterval := time.Duration(c.Int64(intervalFlagName)) * time.Second

	switch c.Command.Name {
	case "savecandles":
		dataType = 0
	case "savetrades":
		dataType = 1
	case "convertcandles":
		dataType = 3
	case "converttrades":
		dataType = 2
	case "validatecandles":
		dataType = 4
	case "secondaryvalidatecandles":
		dataType = 5
	default:
		return errors.New("unrecognised command, cannot set data type")
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	request := &gctrpc.UpsertDataHistoryJobRequest{
		Nickname: c.String("nickname"),
		Exchange: c.String(exchangeFlagName),
		Asset:    assetType,
		Pair: &gctrpc.CurrencyPair{
			Delimiter: p.Delimiter,
			Base:      p.Base.String(),
			Quote:     p.Quote.String(),
		},
		StartDate:                formatDate(s),
		EndDate:                  formatDate(e),
		Interval:                 int64(candleInterval),
		RequestSizeLimit:         c.Uint64(requestSizeLimitFlagName),
		DataType:                 dataType,
		MaxRetryAttempts:         c.Uint64("max_retry_attempts"),
		BatchSize:                c.Uint64("batch_size"),
		ConversionInterval:       int64(time.Duration(c.Int64("conversion_interval")) * time.Second),
		OverwriteExistingData:    c.Bool("overwrite_existing_data"),
		PrerequisiteJobNickname:  c.String(prerequisiteJobNicknameFlagName),
		InsertOnly:               !c.Bool("upsert"),
		DecimalPlaceComparison:   c.Uint64("comparison_decimal_places"),
		SecondaryExchangeName:    c.String("secondary_exchange"),
		IssueTolerancePercentage: c.Float64("intolerance_percentage"),
		ReplaceOnIssue:           c.Bool("replace_on_issue"),
	}

	result, err := client.UpsertDataHistoryJob(c.Context, request)
	if err != nil {
		return err
	}
	return jsonOutput(result)
}

func getDataHistoryJobsBetween(c *cli.Context) error {
	s, err := time.ParseInLocation(time.DateTime, c.String(startDateFlagName), time.Local)
	if err != nil {
		return fmt.Errorf("invalid time format for start: %w", err)
	}
	e, err := time.ParseInLocation(time.DateTime, c.String(endDateFlagName), time.Local)
	if err != nil {
		return fmt.Errorf("invalid time format for end: %w", err)
	}

	if e.Before(s) {
		return common.ErrStartAfterEnd
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetDataHistoryJobsBetween(c.Context,
		&gctrpc.GetDataHistoryJobsBetweenRequest{
			StartDate: formatDate(s),
			EndDate:   formatDate(e),
		})
	if err != nil {
		return err
	}
	return jsonOutput(result)
}

func setDataHistoryJobStatus(c *cli.Context) error {
	if c.NumFlags() == 0 {
		return cli.ShowSubcommandHelp(c)
	}
	id, nickname, err := dataHistoryJobIdentifier(c)
	if err != nil {
		return err
	}

	var status int64
	switch c.Command.Name {
	case "deletejob":
		status = 3
	case "pausejob":
		status = 5
	case "unpausejob":
		status = 0
	default:
		return fmt.Errorf("unable to modify data history job status, unrecognised command '%v'", c.Command.Name)
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	request := &gctrpc.SetDataHistoryJobStatusRequest{
		Id:       id,
		Nickname: nickname,
		Status:   status,
	}

	result, err := client.SetDataHistoryJobStatus(c.Context, request)
	if err != nil {
		return err
	}
	return jsonOutput(result)
}

func getDataHistoryJobSummary(c *cli.Context) error {
	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	request := &gctrpc.GetDataHistoryJobDetailsRequest{
		Nickname: c.String("nickname"),
	}

	result, err := client.GetDataHistoryJobSummary(c.Context, request)
	if err != nil {
		return err
	}
	return jsonOutput(result)
}

func setPrerequisiteJob(c *cli.Context) error {
	prerequisite := c.String(prerequisiteJobNicknameFlagName)

	if c.Command.Name == "updateprerequisite" && prerequisite == "" {
		return errPrerequisiteRequired
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	request := &gctrpc.UpdateDataHistoryJobPrerequisiteRequest{
		PrerequisiteJobNickname: prerequisite,
		Nickname:                c.String("nickname"),
	}

	result, err := client.UpdateDataHistoryJobPrerequisite(c.Context, request)
	if err != nil {
		return err
	}
	return jsonOutput(result)
}
