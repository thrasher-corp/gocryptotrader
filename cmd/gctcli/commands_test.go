package main

import (
	"io"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"github.com/urfave/cli/v2"
	"google.golang.org/protobuf/proto"
)

// year is a candle interval long enough for every candle to start on the same date throughout a test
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
		args:   "getauditevent" + dateFlags + " --order=desc --limit=8",
		method: "GetAuditEvent",
		want:   &gctrpc.GetAuditEventRequest{StartDate: startDate, EndDate: endDate, OrderBy: "desc", Limit: 8},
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
		args:    "getexchangetickerstream --exchange=Binance",
		method:  "GetExchangeTickerStream",
		want:    &gctrpc.GetExchangeTickerStreamRequest{Exchange: "Binance"},
		wantErr: io.EOF,
		replies: []proto.Message{&gctrpc.TickerResponse{Last: 5}},
		prints:  []string{`"last": 5`},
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
		args:   "gethistoriccandles --exchange=Binance --asset=spot --pair=BTC-USD --rangesize=2 --granularity=31536000 --fillmissingdatawithtrades",
		method: "GetHistoricCandles",
		want: &gctrpc.GetHistoricCandlesRequest{
			Exchange: "Binance", Pair: btcUSD, AssetType: "spot", TimeInterval: int64(year), FillMissingWithTrades: true,
			Start: time.Now().Truncate(year).Add(-2 * year).Format(common.SimpleTimeFormatWithTimezone), End: time.Now().Truncate(year).Format(common.SimpleTimeFormatWithTimezone),
		},
	},
	{
		args:   "gethistoriccandlesextended --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --interval=60 --sync --force --db --fillmissingdatawithtrades",
		method: "GetHistoricCandles",
		want: &gctrpc.GetHistoricCandlesRequest{
			Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate, TimeInterval: int64(time.Minute),
			ExRequest: true, Sync: true, Force: true, UseDb: true, FillMissingWithTrades: true,
		},
	},
	{
		args:   "findmissingsavedcandleintervals --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --interval=60",
		method: "FindMissingSavedCandleIntervals",
		want:   &gctrpc.FindMissingCandlePeriodsRequest{ExchangeName: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate, Interval: int64(time.Minute)},
	},
	{
		args:   "getmarginrateshistory --exchange=Binance --asset=spot" + dateFlags + " --currency=USDT --getpredictedrate --getlendingpayments --getborrowrates --getborrowcosts --includeallrates",
		method: "GetMarginRatesHistory",
		want: &gctrpc.GetMarginRatesHistoryRequest{
			Exchange: "Binance", Asset: "spot", Currency: "USDT", StartDate: startDate, EndDate: endDate,
			GetPredictedRate: true, GetLendingPayments: true, GetBorrowRates: true, GetBorrowCosts: true, IncludeAllRates: true,
		},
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
		replies: []proto.Message{&gctrpc.GetAccountBalancesResponse{Accounts: []*gctrpc.Account{{Id: "main"}}}},
		prints:  []string{"Binance", `id:"main"`},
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
		args:   "getorders --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags,
		method: "GetOrders",
		want:   &gctrpc.GetOrdersRequest{Exchange: "Binance", AssetType: "spot", Pair: btcUSD, StartDate: startDate, EndDate: endDate},
	},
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
		args:   "removeevent --event_id=7",
		method: "RemoveEvent",
		want:   &gctrpc.RemoveEventRequest{Id: 7},
	},
}

func TestEventCommands(t *testing.T) {
	testCommands(t, eventCommandTests)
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
	{
		args:   "withdrawalrequesthistory bydate --exchange=Binance" + dateFlags + " --limit=8",
		method: "WithdrawalEventsByDate",
		want:   &gctrpc.WithdrawalEventsByDateRequest{Exchange: "Binance", Start: startDate, End: endDate, Limit: 8},
	},
}

func TestTransferCommands(t *testing.T) {
	testCommands(t, transferCommandTests)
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
