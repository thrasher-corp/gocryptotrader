package main

import (
	"io"
	"math"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"github.com/urfave/cli/v2"
	"google.golang.org/protobuf/proto"
)

const year = 365 * 24 * time.Hour

var systemCommandTests = []commandTest{
	{
		args:   "getinfo",
		method: "GetInfo",
		want:   &gctrpc.GetInfoRequest{},
	},
	{
		args:   "getsubsystems",
		method: "GetSubsystems",
		want:   &gctrpc.GetSubsystemsRequest{},
	},
	{
		args:   "enablesubsystem --subsystem=orders",
		method: "EnableSubsystem",
		want:   &gctrpc.GenericSubsystemRequest{Subsystem: "orders"},
	},
	{
		args:   "disablesubsystem --subsystem=orders",
		method: "DisableSubsystem",
		want:   &gctrpc.GenericSubsystemRequest{Subsystem: "orders"},
	},
	{
		args:   "getrpcendpoints",
		method: "GetRPCEndpoints",
		want:   &gctrpc.GetRPCEndpointsRequest{},
	},
	{
		args:   "getcommsrelayers",
		method: "GetCommunicationRelayers",
		want:   &gctrpc.GetCommunicationRelayersRequest{},
	},
	{
		args:   "getconfig",
		method: "GetConfig",
		want:   &gctrpc.GetConfigRequest{},
	},
	{
		args:   "getloggerdetails --logger=log",
		method: "GetLoggerDetails",
		want:   &gctrpc.GetLoggerDetailsRequest{Logger: "log"},
	},
	{
		args:   "setloggerdetails --logger=log --level=INFO|WARN",
		method: "SetLoggerDetails",
		want:   &gctrpc.SetLoggerDetailsRequest{Logger: "log", Level: "INFO|WARN"},
	},
	{
		args:   "shutdown",
		method: "Shutdown",
		want:   &gctrpc.ShutdownRequest{},
	},
}

func TestSystemCommands(t *testing.T) {
	testCommands(t, systemCommandTests)
}

var getAuditEventTests = []commandTest{
	{
		args:   "getauditevent" + dateFlags + " --order=desc --limit=8",
		method: "GetAuditEvent",
		want:   &gctrpc.GetAuditEventRequest{StartDate: startDate, EndDate: endDate, OrderBy: "desc", Limit: 8},
	},
	{
		name:   "getauditevent with the default order and limit",
		args:   "getauditevent" + dateFlags,
		method: "GetAuditEvent",
		want:   &gctrpc.GetAuditEventRequest{StartDate: startDate, EndDate: endDate, OrderBy: "asc", Limit: 100},
	},
}

func TestGetAuditEvent(t *testing.T) {
	testCommands(t, getAuditEventTests)
}

var exchangeCommandTests = []commandTest{
	{
		args:   "getexchanges --enabled",
		method: "GetExchanges",
		want:   &gctrpc.GetExchangesRequest{Enabled: true},
	},
	{
		args:   "enableexchange --exchange=Binance",
		method: "EnableExchange",
		want:   &gctrpc.GenericExchangeNameRequest{Exchange: "Binance"},
	},
	{
		args:   "disableexchange --exchange=Binance",
		method: "DisableExchange",
		want:   &gctrpc.GenericExchangeNameRequest{Exchange: "Binance"},
	},
	{
		args:   "getexchangeotp --exchange=Binance",
		method: "GetExchangeOTPCode",
		want:   &gctrpc.GenericExchangeNameRequest{Exchange: "Binance"},
	},
	{
		args:   "getexchangeotps",
		method: "GetExchangeOTPCodes",
		want:   &gctrpc.GetExchangeOTPsRequest{},
	},
	{
		args:   "getexchangeinfo --exchange=Binance",
		method: "GetExchangeInfo",
		want:   &gctrpc.GenericExchangeNameRequest{Exchange: "Binance"},
	},
}

func TestExchangeCommands(t *testing.T) {
	testCommands(t, exchangeCommandTests)
}

var marketDataCommandTests = []commandTest{
	{
		args:   "getticker --exchange=Binance --asset=spot --pair=BTC-USD",
		method: "GetTicker",
		want:   &gctrpc.GetTickerRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot"},
	},
	{
		args:   "gettickers",
		method: "GetTickers",
		want:   &gctrpc.GetTickersRequest{},
	},
	{
		args:    "gettickerstream --exchange=Binance --asset=spot --pair=BTC-USD",
		method:  "GetTickerStream",
		want:    &gctrpc.GetTickerStreamRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot"},
		wantErr: io.EOF,
		replies: []proto.Message{&gctrpc.TickerResponse{Last: 5}},
		prints:  []string{`"last": 5`},
	},
	{
		name:    "gettickerstream with a price it can't print",
		args:    "gettickerstream --exchange=Binance --asset=spot --pair=BTC-USD",
		method:  "GetTickerStream",
		want:    &gctrpc.GetTickerStreamRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot"},
		wantErr: errPrintResponse,
		replies: []proto.Message{&gctrpc.TickerResponse{Last: 5}, &gctrpc.TickerResponse{Last: 6}, &gctrpc.TickerResponse{Last: math.NaN()}, &gctrpc.TickerResponse{Last: 7}},
		prints:  []string{`"last": 5`, `"last": 6`},
		omits:   []string{`"last": 7`},
	},
	{
		args:    "getexchangetickerstream --exchange=Binance",
		method:  "GetExchangeTickerStream",
		want:    &gctrpc.GetExchangeTickerStreamRequest{Exchange: "Binance"},
		wantErr: io.EOF,
		replies: []proto.Message{&gctrpc.TickerResponse{Last: 5}},
		prints:  []string{`"last": 5`},
	},
	{
		name:    "getexchangetickerstream with a price it can't print",
		args:    "getexchangetickerstream --exchange=Binance",
		method:  "GetExchangeTickerStream",
		want:    &gctrpc.GetExchangeTickerStreamRequest{Exchange: "Binance"},
		wantErr: errPrintResponse,
		replies: []proto.Message{&gctrpc.TickerResponse{Last: 5}, &gctrpc.TickerResponse{Last: 6}, &gctrpc.TickerResponse{Last: math.NaN()}, &gctrpc.TickerResponse{Last: 7}},
		prints:  []string{`"last": 5`, `"last": 6`},
		omits:   []string{`"last": 7`},
	},
	{
		args:   "getforexproviders",
		method: "GetForexProviders",
		want:   &gctrpc.GetForexProvidersRequest{},
	},
	{
		args:   "getforexrates",
		method: "GetForexRates",
		want:   &gctrpc.GetForexRatesRequest{},
	},
	{
		args:   "getcurrencytradeurl --exchange=Binance --asset=spot --pair=BTC-USD",
		method: "GetCurrencyTradeURL",
		want:   &gctrpc.GetCurrencyTradeURLRequest{Exchange: "Binance", Asset: "spot", Pair: btcUSD},
	},
}

func TestMarketDataCommands(t *testing.T) {
	testCommands(t, marketDataCommandTests)
}

var getHistoricCandlesTests = []commandTest{
	{
		args:   "gethistoriccandles --exchange=Binance --asset=spot --pair=BTC-USD --rangesize=2 --granularity=31536000 --fillmissingdatawithtrades",
		method: "GetHistoricCandles",
		wantAt: func(now time.Time) proto.Message {
			end := now.UTC().Truncate(year)
			return &gctrpc.GetHistoricCandlesRequest{
				Exchange: "Binance", Pair: btcUSD, AssetType: "spot", TimeInterval: int64(year), FillMissingWithTrades: true,
				Start: end.Add(-2 * year).Format(common.SimpleTimeFormatWithTimezone), End: end.Format(common.SimpleTimeFormatWithTimezone),
			}
		},
	},
}

func TestGetHistoricCandles(t *testing.T) {
	testCommands(t, getHistoricCandlesTests)
}

var getHistoricCandlesExtendedTests = []commandTest{
	{
		args:   "gethistoriccandlesextended --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --interval=60 --sync --force --db --fillmissingdatawithtrades",
		method: "GetHistoricCandles",
		want: &gctrpc.GetHistoricCandlesRequest{
			Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate, TimeInterval: int64(time.Minute),
			ExRequest: true, Sync: true, Force: true, UseDb: true, FillMissingWithTrades: true,
		},
		needs: map[string]string{"--sync": "without sync"},
	},
	{
		name:   "gethistoriccandlesextended with sync and force",
		args:   "gethistoriccandlesextended --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --interval=60 --sync --force",
		method: "GetHistoricCandles",
		want: &gctrpc.GetHistoricCandlesRequest{
			Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate, TimeInterval: int64(time.Minute), ExRequest: true, Sync: true, Force: true,
		},
		needs: map[string]string{"--sync": "without sync"},
	},
	{
		name:   "gethistoriccandlesextended with sync and db",
		args:   "gethistoriccandlesextended --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --interval=60 --sync --db",
		method: "GetHistoricCandles",
		want: &gctrpc.GetHistoricCandlesRequest{
			Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate, TimeInterval: int64(time.Minute), ExRequest: true, Sync: true, UseDb: true,
		},
	},
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	testCommands(t, getHistoricCandlesExtendedTests)
}

var findMissingSavedCandleIntervalsTests = []commandTest{
	{
		args:   "findmissingsavedcandleintervals --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --interval=60",
		method: "FindMissingSavedCandleIntervals",
		want:   &gctrpc.FindMissingCandlePeriodsRequest{ExchangeName: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate, Interval: int64(time.Minute)},
	},
}

func TestFindMissingSavedCandleIntervals(t *testing.T) {
	testCommands(t, findMissingSavedCandleIntervalsTests)
}

var getMarginRatesHistoryTests = []commandTest{
	{
		args:   "getmarginrateshistory --exchange=Binance --asset=spot" + dateFlags + " --currency=USDT --getpredictedrate --getlendingpayments --getborrowrates --getborrowcosts --includeallrates",
		method: "GetMarginRatesHistory",
		want: &gctrpc.GetMarginRatesHistoryRequest{
			Exchange: "Binance", Asset: "spot", Currency: "USDT", StartDate: startDate, EndDate: endDate,
			GetPredictedRate: true, GetLendingPayments: true, GetBorrowRates: true, GetBorrowCosts: true, IncludeAllRates: true,
		},
	},
	{
		name:   "getmarginrateshistory with lending payments",
		args:   "getmarginrateshistory --exchange=Binance --asset=spot" + dateFlags + " --currency=USDT --getlendingpayments --includeallrates",
		method: "GetMarginRatesHistory",
		want: &gctrpc.GetMarginRatesHistoryRequest{
			Exchange: "Binance", Asset: "spot", Currency: "USDT", StartDate: startDate, EndDate: endDate, GetLendingPayments: true, IncludeAllRates: true,
		},
	},
	{
		name:   "getmarginrateshistory with borrow rates",
		args:   "getmarginrateshistory --exchange=Binance --asset=spot" + dateFlags + " --currency=USDT --getborrowrates --includeallrates",
		method: "GetMarginRatesHistory",
		want: &gctrpc.GetMarginRatesHistoryRequest{
			Exchange: "Binance", Asset: "spot", Currency: "USDT", StartDate: startDate, EndDate: endDate, GetBorrowRates: true, IncludeAllRates: true,
		},
	},
	{
		name:   "getmarginrateshistory with borrow costs",
		args:   "getmarginrateshistory --exchange=Binance --asset=spot" + dateFlags + " --currency=USDT --getborrowcosts",
		method: "GetMarginRatesHistory",
		want: &gctrpc.GetMarginRatesHistoryRequest{
			Exchange: "Binance", Asset: "spot", Currency: "USDT", StartDate: startDate, EndDate: endDate, GetBorrowCosts: true,
		},
	},
}

func TestGetMarginRatesHistory(t *testing.T) {
	testCommands(t, getMarginRatesHistoryTests)
}

var accountCommandTests = []commandTest{
	{
		args:   "getaccountbalances --exchange=Binance --asset=spot",
		method: "GetAccountBalances",
		want:   &gctrpc.GetAccountBalancesRequest{Exchange: "Binance", AssetType: "spot"},
	},
	{
		args:    "getaccountbalancesstream --exchange=Binance --asset=spot",
		method:  "GetAccountBalancesStream",
		want:    &gctrpc.GetAccountBalancesRequest{Exchange: "Binance", AssetType: "spot"},
		wantErr: io.EOF,
		replies: []proto.Message{
			&gctrpc.GetAccountBalancesResponse{Accounts: []*gctrpc.Account{{Id: "main"}}},
			&gctrpc.GetAccountBalancesResponse{Accounts: []*gctrpc.Account{{Id: "sub"}}},
		},
		prints: []string{"Binance", `id:"main"`, "Binance", `id:"sub"`},
	},
	{
		args:   "updateaccountbalances --exchange=Binance --asset=spot",
		method: "UpdateAccountBalances",
		want:   &gctrpc.GetAccountBalancesRequest{Exchange: "Binance", AssetType: "spot"},
	},
	{
		args:   "getportfolio",
		method: "GetPortfolio",
		want:   &gctrpc.GetPortfolioRequest{},
	},
	{
		args:   "getportfoliosummary",
		method: "GetPortfolioSummary",
		want:   &gctrpc.GetPortfolioSummaryRequest{},
	},
	{
		args:   "addportfolioaddress --address=addr --coin_type=BTC --description=savings --balance=1.5 --cold_storage --supported_exchanges=Binance,OKX",
		method: "AddPortfolioAddress",
		want:   &gctrpc.AddPortfolioAddressRequest{Address: "addr", CoinType: "BTC", Description: "savings", Balance: 1.5, ColdStorage: true, SupportedExchanges: "Binance,OKX"},
	},
	{
		args:   "removeportfolioaddress --address=addr --coin_type=BTC --description=savings",
		method: "RemovePortfolioAddress",
		want:   &gctrpc.RemovePortfolioAddressRequest{Address: "addr", CoinType: "BTC", Description: "savings"},
	},
}

func TestAccountCommands(t *testing.T) {
	testCommands(t, accountCommandTests)
}

var orderCommandTests = []commandTest{
	{
		args:   "getmanagedorders --exchange=Binance --asset=spot --pair=BTC-USD",
		method: "GetManagedOrders",
		want:   &gctrpc.GetOrdersRequest{Exchange: "Binance", AssetType: "spot", Pair: btcUSD},
	},
	{
		args:   "getorder --exchange=Binance --asset=spot --pair=BTC-USD --order_id=7",
		method: "GetOrder",
		want:   &gctrpc.GetOrderRequest{Exchange: "Binance", OrderId: "7", Pair: btcUSD, Asset: "spot"},
	},
	{
		args:   "submitorder --exchange=Binance --asset=spot --pair=BTC-USD --side=buy --type=limit --amount=2 --price=3 --client_id=account --client_order_id=order --margintype=isolated",
		method: "SubmitOrder",
		want:   &gctrpc.SubmitOrderRequest{Exchange: "Binance", Pair: btcUSD, Side: "buy", OrderType: "limit", Amount: 2, Price: 3, ClientId: "account", ClientOrderId: "order", AssetType: "spot", MarginType: "isolated"},
	},
	{
		args:   "simulateorder --exchange=Binance --pair=BTC-USD --side=buy --amount=2",
		method: "SimulateOrder",
		want:   &gctrpc.SimulateOrderRequest{Exchange: "Binance", Pair: btcUSD, Side: "buy", Amount: 2},
	},
	{
		args:   "cancelorder --exchange=Binance --asset=spot --pair=BTC-USD --account_id=account --order_id=7 --side=buy",
		method: "CancelOrder",
		want:   &gctrpc.CancelOrderRequest{Exchange: "Binance", AccountId: "account", OrderId: "7", Pair: btcUSD, AssetType: "spot", Side: "buy"},
	},
	{
		args:   "cancelbatchorders --exchange=Binance --asset=spot --pair=BTC-USD --account_id=account --order_ids=7,8 --side=buy",
		method: "CancelBatchOrders",
		want:   &gctrpc.CancelBatchOrdersRequest{Exchange: "Binance", AccountId: "account", OrdersId: "7,8", Pair: btcUSD, AssetType: "spot", Side: "buy"},
	},
	{
		args:   "cancelbatchorders --exchange=Binance --asset=spot --pair=BTC-USD --account_id=account --order_ids=7,8 --side=buy --split_batch",
		method: "CancelBatchOrders",
		want:   &gctrpc.CancelBatchOrdersRequest{Exchange: "Binance", AccountId: "account", OrdersId: "7,8", Pair: btcUSD, AssetType: "spot", Side: "buy", SplitBatch: true},
	},
	{
		args:   "cancelbatchorders --exchange=Binance --asset=spot --pair=BTC-USD --account_id=account --order_ids=7,8 --side=buy --single_fallback",
		method: "CancelBatchOrders",
		want:   &gctrpc.CancelBatchOrdersRequest{Exchange: "Binance", AccountId: "account", OrdersId: "7,8", Pair: btcUSD, AssetType: "spot", Side: "buy", SingleFallback: true},
	},
	{
		args:   "cancelbatchorders --exchange=Binance --asset=spot --pair=BTC-USD --account_id=account --order_ids=7,8 --side=buy --split_batch --single_fallback",
		method: "CancelBatchOrders",
		want:   &gctrpc.CancelBatchOrdersRequest{Exchange: "Binance", AccountId: "account", OrdersId: "7,8", Pair: btcUSD, AssetType: "spot", Side: "buy", SplitBatch: true, SingleFallback: true},
	},
	{
		args:   "cancelallorders --exchange=Binance",
		method: "CancelAllOrders",
		want:   &gctrpc.CancelAllOrdersRequest{Exchange: "Binance"},
	},
	{
		args:   "modifyorder --exchange=Binance --asset=spot --pair=BTC-USD --order_id=7 --price=3 --amount=2",
		method: "ModifyOrder",
		want:   &gctrpc.ModifyOrderRequest{Exchange: "Binance", OrderId: "7", Pair: btcUSD, Asset: "spot", Amount: 2, Price: 3},
	},
}

func TestOrderCommands(t *testing.T) {
	testCommands(t, orderCommandTests)
}

var getOrdersTests = []commandTest{
	{
		args:   "getorders --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags,
		method: "GetOrders",
		want:   &gctrpc.GetOrdersRequest{Exchange: "Binance", AssetType: "spot", Pair: btcUSD, StartDate: startDate, EndDate: endDate},
	},
}

func TestGetOrders(t *testing.T) {
	testCommands(t, getOrdersTests)
}

var eventCommandTests = []commandTest{
	{
		args:   "getevents",
		method: "GetEvents",
		want:   &gctrpc.GetEventsRequest{},
	},
	{
		args:   "addevent --exchange=Binance --asset=spot --pair=BTC-USD --item=PRICE --condition=> --price=3 --check_bids --check_asks --orderbook_amount=4 --action=SMS",
		method: "AddEvent",
		want: &gctrpc.AddEventRequest{
			Exchange: "Binance", Item: "PRICE", Pair: btcUSD, AssetType: "spot", Action: "SMS",
			ConditionParams: &gctrpc.ConditionParams{Condition: ">", Price: 3, CheckBids: true, CheckAsks: true, OrderbookAmount: 4},
		},
	},
	{
		name:   "addevent for bids",
		args:   "addevent --exchange=Binance --asset=spot --pair=BTC-USD --item=ORDERBOOK --condition=> --price=3 --check_bids --orderbook_amount=4 --action=SMS",
		method: "AddEvent",
		want: &gctrpc.AddEventRequest{
			Exchange: "Binance", Item: "ORDERBOOK", Pair: btcUSD, AssetType: "spot", Action: "SMS",
			ConditionParams: &gctrpc.ConditionParams{Condition: ">", Price: 3, CheckBids: true, OrderbookAmount: 4},
		},
	},
}

func TestEventCommands(t *testing.T) {
	testCommands(t, eventCommandTests)
}

var removeEventTests = []commandTest{
	{
		args:   "removeevent --event_id=7",
		method: "RemoveEvent",
		want:   &gctrpc.RemoveEventRequest{Id: 7},
	},
	{
		name:   "removeevent for the first event",
		args:   "removeevent --event_id=0",
		method: "RemoveEvent",
		want:   &gctrpc.RemoveEventRequest{Id: 0},
	},
}

func TestRemoveEvent(t *testing.T) {
	testCommands(t, removeEventTests)
}

var transferCommandTests = []commandTest{
	{
		args:   "getcryptocurrencydepositaddresses --exchange=Binance",
		method: "GetCryptocurrencyDepositAddresses",
		want:   &gctrpc.GetCryptocurrencyDepositAddressesRequest{Exchange: "Binance"},
	},
	{
		args:   "getcryptocurrencydepositaddress --exchange=Binance --cryptocurrency=USDT --chain=trx --bypass",
		method: "GetCryptocurrencyDepositAddress",
		want:   &gctrpc.GetCryptocurrencyDepositAddressRequest{Exchange: "Binance", Cryptocurrency: "USDT", Chain: "trx", Bypass: true},
	},
	{
		args:   "getavailabletransferchains --exchange=Binance --cryptocurrency=USDT",
		method: "GetAvailableTransferChains",
		want:   &gctrpc.GetAvailableTransferChainsRequest{Exchange: "Binance", Cryptocurrency: "USDT"},
	},
	{
		args:   "withdrawcryptofunds --exchange=Binance --currency=USDT --address=addr --addresstag=memo --amount=2 --fee=0.5 --description=rent --chain=trx",
		method: "WithdrawCryptocurrencyFunds",
		want:   &gctrpc.WithdrawCryptoRequest{Exchange: "Binance", Currency: "USDT", Address: "addr", AddressTag: "memo", Amount: 2, Fee: 0.5, Description: "rent", Chain: "trx"},
	},
	{
		args:   "withdrawfiatfunds --exchange=Binance --currency=USD --amount=2 --bankaccountid=bank --description=rent",
		method: "WithdrawFiatFunds",
		want:   &gctrpc.WithdrawFiatRequest{Exchange: "Binance", Currency: "USD", Amount: 2, BankAccountId: "bank", Description: "rent"},
	},
	{
		args:   "withdrawalrequesthistory byid --id=7",
		method: "WithdrawalEventByID",
		want:   &gctrpc.WithdrawalEventByIDRequest{Id: "7"},
	},
	{
		args:   "withdrawalrequesthistory byexchangeid --exchange=Binance --id=7",
		method: "WithdrawalEventsByExchange",
		want:   &gctrpc.WithdrawalEventsByExchangeRequest{Exchange: "Binance", Id: "7", Limit: 1},
	},
	{
		args:   "withdrawalrequesthistory byexchange --exchange=Binance --asset=spot --limit=8 --currency=USDT",
		method: "WithdrawalEventsByExchange",
		want:   &gctrpc.WithdrawalEventsByExchangeRequest{Exchange: "Binance", Limit: 8, Currency: "USDT", AssetType: "spot"},
	},
}

func TestTransferCommands(t *testing.T) {
	testCommands(t, transferCommandTests)
}

func TestWithdrawalRequestByExchangeID(t *testing.T) {
	// app.Run writes urfave/cli's package-level help flag, so these cases run in order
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

var withdrawalRequestByDateTests = []commandTest{
	{
		args:   "withdrawalrequesthistory bydate --exchange=Binance" + dateFlags + " --limit=8",
		method: "WithdrawalEventsByDate",
		want:   &gctrpc.WithdrawalEventsByDateRequest{Exchange: "Binance", Start: startDate, End: endDate, Limit: 8},
	},
}

func TestWithdrawalRequestByDate(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		testCommands(t, withdrawalRequestByDateTests)
	})
	// app.Run writes urfave/cli's package-level help flag, so these cases run in order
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
