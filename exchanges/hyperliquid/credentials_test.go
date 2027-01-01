package hyperliquid

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

const (
	// testAgentPrivateKey signs as an API wallet in authority tests
	testAgentPrivateKey = "0x1123456789012345678901234567890123456789012345678901234567890123"
	// testSubAccountAddress is the vault address of the Python SDK's signing vectors, used as a subaccount or vault
	testSubAccountAddress = "0x1719884eb866cb12b2287399b15f7db5e7d775ea"
	testOtherAddress      = "0x2222222222222222222222222222222222222222"
)

// roleServerUnavailable, as a role or leader given to newRoleServerExchange, fails that address's lookup with HTTP 503
const roleServerUnavailable = "unavailable"

// newRoleServerExchange serves userRole requests from roles and vaultDetails requests from leaders, both keyed by
// address; an exchange endpoint request fails the test unless actions handles it, and every role lookup is counted
func newRoleServerExchange(t *testing.T, roles, leaders map[string]string, actions http.HandlerFunc) (*Exchange, *atomic.Int32) {
	t.Helper()
	var roleLookups atomic.Int32
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/info":
			var body InfoRequest
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "Decoding the info request should not error") {
				return
			}
			var response string
			switch body.Type {
			case "userRole":
				roleLookups.Add(1)
				response = cmp.Or(roles[body.User], `{"role":"missing"}`)
			case "vaultDetails":
				response = leaders[body.VaultAddress]
				if response != roleServerUnavailable {
					response = `{"vaultAddress":"` + body.VaultAddress + `","leader":"` + response + `"}`
				}
			default:
				http.Error(w, "unexpected info request "+body.Type, http.StatusBadRequest)
				return
			}
			if response == roleServerUnavailable {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			_, err := w.Write([]byte(response))
			assert.NoError(t, err, "Writing the info response should not error")
		case "/exchange":
			if actions == nil {
				t.Error("The exchange endpoint should not be reached")
				http.Error(w, "unexpected exchange request", http.StatusInternalServerError)
				return
			}
			actions(w, r)
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
		}
	})), &roleLookups
}

func testKeyAddress(t *testing.T, secret string) string {
	t.Helper()
	key, err := parsePrivateKey(secret)
	require.NoError(t, err, "parsePrivateKey must not error")
	defer key.Zero()
	return privateKeyAddress(key)
}

// configuredAuthorityKey returns the authority validation key of an exchange's configured credentials
func configuredAuthorityKey(t *testing.T, ex *Exchange) authorityValidationKey {
	t.Helper()
	credentials, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	key := authorityValidationKey{mainnet: ex.isMainnetEnvironment()}
	key.accountAddress, _, err = normaliseAddress(credentials.Key)
	require.NoError(t, err, "normaliseAddress must not error for the configured account")
	if credentials.SubAccount != "" {
		key.vaultAddress, _, err = normaliseAddress(credentials.SubAccount)
		require.NoError(t, err, "normaliseAddress must not error for the configured subaccount")
	}
	if strings.TrimSpace(credentials.Secret) != "" {
		key.signerAddress = testKeyAddress(t, credentials.Secret)
	}
	return key
}

// authorityCached reports whether the authority of an exchange's configured credentials is cached
func authorityCached(t *testing.T, ex *Exchange) bool {
	t.Helper()
	key := configuredAuthorityKey(t, ex)
	ex.authorityValidationMu.Lock()
	defer ex.authorityValidationMu.Unlock()
	_, cached := ex.authorityValidations[key]
	return cached
}

// lateCredentialsContext calls arrive as its credentials are asked for again
type lateCredentialsContext struct {
	context.Context //nolint:containedctx // lateCredentialsContext implements context.Context
	asked           atomic.Bool
	arrive          func()
}

// Value returns the context's own value, calling arrive first unless this is the first request for the credentials
func (c *lateCredentialsContext) Value(key any) any {
	if key == accounts.ContextCredentialsFlag && c.asked.Swap(true) {
		c.arrive()
	}
	return c.Context.Value(key)
}

func TestContextWithCredentials(t *testing.T) {
	t.Parallel()
	t.Run("without credentials", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		ctx := t.Context()
		kept, err := ex.contextWithCredentials(ctx)
		require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "contextWithCredentials must report that it finds no credentials")
		assert.Same(t, ctx, kept, "contextWithCredentials should return the context it was given when it finds no credentials")
	})
	// An account can be read without a private key, and a context can name its subaccount
	for name, exp := range map[string]*accounts.Credentials{
		"a signing account": {Key: testAccountAddress, Secret: testPrivateKey},
		"an address and the subaccount its context names": {Key: testAccountAddress, SubAccount: testSubAccountAddress},
	} {
		t.Run("keeps "+name+", and the caller's cancellation", func(t *testing.T) {
			t.Parallel()
			ex := newUnavailableServerExchange(t)
			sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: exp.Key, Secret: exp.Secret})
			ctx, cancel := context.WithCancel(t.Context())
			if exp.SubAccount != "" {
				ctx = accounts.DeploySubAccountOverrideToContext(ctx, exp.SubAccount)
			}
			kept, err := ex.contextWithCredentials(ctx)
			require.NoError(t, err, "contextWithCredentials must not error")
			ex.SetCredentials(&accounts.Credentials{Key: testWithdrawalAddress})
			credentials, err := ex.GetCredentials(kept)
			require.NoError(t, err, "GetCredentials must not error")
			assert.Equal(t, exp, credentials, "contextWithCredentials should keep the credentials it finds")
			cancel()
			assert.ErrorIs(t, kept.Err(), context.Canceled, "cancelling the caller's context should cancel the one returned")
		})
	}

	first := subAccountCredentials()
	second := &accounts.Credentials{Key: testKeyAddress(t, testAgentPrivateKey), Secret: testAgentPrivateKey, SubAccount: testVaultAddress}
	watchOnly := &accounts.Credentials{Key: second.Key, SubAccount: second.SubAccount}
	const (
		openOrder       = `{"coin":"BTC","side":"B","limitPx":"85000","sz":"1","origSz":"1","oid":87,"timestamp":1791281008463,"cloid":"` + websocketOrderClientID + `","orderType":"Limit","tif":"Gtc"}`
		metadata        = `{"universe":[{"name":"BTC","szDecimals":5,"maxLeverage":40}]}`
		builderMetadata = `{"universe":[{"name":"xyz:XYZ100","szDecimals":4,"maxLeverage":30}]}`
	)
	answers := map[string]string{
		"activeAssetData":        `{"leverage":{"type":"cross","value":20}}`,
		"allMids":                `{"BTC":"85000"}`,
		"allPerpMetas":           `[` + metadata + `,` + builderMetadata + `]`,
		"clearinghouseState":     `{"marginSummary":{"accountValue":"100"},"withdrawable":"100"}`,
		"frontendOpenOrders":     `[` + openOrder + `]`,
		"frontendOpenOrders:xyz": `[]`,
		"historicalOrders":       `[{"order":` + openOrder + `,"status":"open","statusTimestamp":1791281008463}]`,
		"meta":                   metadata,
		"meta:xyz":               builderMetadata,
		"openOrders":             `[` + openOrder + `]`,
		"openOrders:xyz":         `[]`,
		"orderStatus":            `{"status":"order","order":{"order":` + openOrder + `,"status":"open","statusTimestamp":1791281008463}}`,
		"perpDexs":               `[null,{"name":"xyz"}]`,
		"spotClearinghouseState": `{"balances":[{"coin":"USDC","token":0,"hold":"0","total":"100"}]}`,
		"spotMeta":               `{"universe":[],"tokens":[{"name":"USDC","index":0,"weiDecimals":8,"szDecimals":8,"tokenId":"0x6d1e7cde53ba9467b783cb7c530ce054"}]}`,
		"userAbstraction":        `"disabled"`,
		"userFees":               `{"userCrossRate":"0.00045","userAddRate":"0.00015"}`,

		"userNonFundingLedgerUpdates": `[]`,

		"agentSendAsset":         `{"status":"ok","response":{"type":"default"}}`,
		"batchModify":            statusesResponse("order", `{"resting":{"oid":88}}`),
		"cancel":                 statusesResponse("cancel", `"success"`),
		"cancelByCloid":          statusesResponse("cancel", `"success"`),
		"hip3LiquidatorTransfer": `{"status":"ok","response":{"type":"default"}}`,
		"order":                  statusesResponse("order", `{"filled":{"totalSz":"1","avgPx":"85000","oid":87}}`),
		"updateLeverage":         `{"status":"ok","response":{"type":"default"}}`,
	}
	// send returns the requests a call makes, whose nonces start ahead of the clock, so that two calls for one account sign
	// alike. The call begins with the first account, which its first request changes for the second when way says where the
	// account is kept. Else way configures the second without a private key and puts the first in the context, has the
	// account arrive only as the call looks for one again, or gives it an invalid address
	send := func(t *testing.T, way string, replies map[string]string, call func(context.Context, *Exchange) error) (requests []map[string]any, ex *Exchange, err error) {
		t.Helper()
		change := func() {}
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if !assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "Decoding the request should not error") {
				return
			}
			if len(requests) == 0 {
				change()
			}
			kind, ok := body["type"].(string)
			if action, isAction := body["action"].(map[string]any); isAction {
				kind, ok = action["type"].(string)
			}
			assert.True(t, ok, "The request should have a type")
			requests = append(requests, body)
			answer := cmp.Or(replies[kind], answers[kind])
			if dex, isBuilder := body["dex"].(string); isBuilder {
				answer = cmp.Or(answers[kind+":"+dex], answer)
			}
			if kind == "userRole" {
				answer = map[any]string{
					first.Key: `{"role":"user"}`, first.SubAccount: `{"role":"subAccount","data":{"master":"` + first.Key + `"}}`,
					second.Key: `{"role":"user"}`, second.SubAccount: `{"role":"subAccount","data":{"master":"` + second.Key + `"}}`,
				}[body["user"]]
			}
			if answer == "" {
				http.Error(w, "unexpected request "+kind, http.StatusBadRequest)
				return
			}
			_, err := w.Write([]byte(answer))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		ex.Name = t.Name()
		ex.lastNonce.Store(1 << 52)
		sharedtestvalues.SetTestCredentials(ex, first)
		ctx := t.Context()
		switch way {
		case "configured":
			change = func() { ex.SetCredentials(second) }
		case "loaded into the context's store":
			store := new(accounts.ContextCredentialsStore)
			store.Load(first)
			ex.SetCredentials(second)
			ctx = context.WithValue(ctx, accounts.ContextCredentialsFlag, store)
			change = func() { store.Load(second) }
		case "configured without a private key":
			ex.SetCredentials(watchOnly)
			ctx = accounts.DeployCredentialsToContext(ctx, first)
		case "that arrives as it runs":
			ex.SetCredentials(nil)
			ctx = &lateCredentialsContext{Context: ctx, arrive: func() { ex.SetCredentials(first) }}
		case "whose address is invalid":
			ex.SetCredentials(&accounts.Credentials{Key: "invalid", Secret: first.Secret})
		}
		err = call(ctx, ex)
		return requests, ex, err
	}
	withSpotDisabled := func(ctx context.Context, ex *Exchange) error {
		if err := ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false); err != nil {
			return err
		}
		_, err := ex.UpdateAccountBalances(ctx, asset.PerpetualContract)
		return err
	}
	for _, tc := range []struct {
		name     string
		call     func(context.Context, *Exchange) error
		replies  map[string]string
		stored   bool
		optional bool // The call does without an account
	}{
		{name: "SubmitOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, Pair: perpetualPair, AssetType: asset.PerpetualContract, Side: order.Buy, Type: order.Market, Amount: 1})
			return err
		}},
		{name: "ModifyOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ModifyOrder(ctx, &order.Modify{Pair: perpetualPair, AssetType: asset.PerpetualContract, OrderID: "87", Price: 84000})
			return err
		}},
		{name: "CancelOrder", call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelOrder(ctx, &order.Cancel{Pair: perpetualPair, AssetType: asset.PerpetualContract, OrderID: "87"})
		}},
		{name: "CancelBatchOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelBatchOrders(ctx, []order.Cancel{{Pair: perpetualPair, AssetType: asset.PerpetualContract, OrderID: "87"}, {Pair: perpetualPair, AssetType: asset.PerpetualContract, ClientOrderID: websocketOrderClientID}})
			return err
		}},
		{name: "CancelAllOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.PerpetualContract})
			return err
		}},
		{name: "GetOrderInfo", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderInfo(ctx, "87", perpetualPair, asset.PerpetualContract)
			return err
		}},
		{name: "GetOrderInfo of an order orderStatus does not know", replies: map[string]string{"orderStatus": `{"status":"unknownOid"}`}, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderInfo(ctx, "87", perpetualPair, asset.PerpetualContract)
			return err
		}},
		{name: "GetActiveOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetActiveOrders(ctx, &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: order.AnySide, Type: order.AnyType})
			return err
		}},
		{name: "GetOrderHistory", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.PerpetualContract, Side: order.AnySide, Type: order.AnyType})
			return err
		}},
		{name: "GetAccountFundingHistory", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetAccountFundingHistory(ctx)
			return err
		}},
		{name: "GetWithdrawalsHistory", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetWithdrawalsHistory(ctx, currency.USDC, asset.Spot)
			return err
		}},
		{name: "spot UpdateAccountBalances", stored: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UpdateAccountBalances(ctx, asset.Spot)
			return err
		}},
		{name: "perpetual UpdateAccountBalances", stored: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UpdateAccountBalances(ctx, asset.PerpetualContract)
			return err
		}},
		{name: "perpetual UpdateAccountBalances with spot disabled", stored: true, call: withSpotDisabled},
		{name: "perpetual UpdateAccountBalances of a shared balance with spot disabled", replies: map[string]string{"userAbstraction": `"unifiedAccount"`}, stored: true, call: withSpotDisabled},
		{name: "GetFeeByType", optional: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetFeeByType(ctx, &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: perpetualPair, PurchasePrice: 1, Amount: 1})
			return err
		}},
		{name: "SetLeverage", call: func(ctx context.Context, ex *Exchange) error {
			return ex.SetLeverage(ctx, asset.PerpetualContract, perpetualPair, margin.Multi, 3, order.UnknownSide)
		}},
		{name: "GetLeverage", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetLeverage(ctx, asset.PerpetualContract, perpetualPair, margin.Multi, order.UnknownSide)
			return err
		}},
		{name: "AgentSendAsset", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AgentSendAsset(ctx, &AgentSendAssetRequest{Destination: testWithdrawalAddress, DestinationDEX: "spot", Token: currency.USDC, Amount: 2})
			return err
		}},
		{name: "TransferHIP3BackstopLiquidator", call: func(ctx context.Context, ex *Exchange) error {
			return ex.TransferHIP3BackstopLiquidator(ctx, &HIP3LiquidatorTransferRequest{DEX: "xyz", NotionalInMicroQuoteTokens: liquidatorTransferStep})
		}},
		{name: "ValidateAPICredentials", call: func(ctx context.Context, ex *Exchange) error {
			return ex.ValidateAPICredentials(ctx, asset.PerpetualContract)
		}},
	} {
		for way, other := range map[string]*accounts.Credentials{"configured": second, "loaded into the context's store": second, "configured without a private key": watchOnly} {
			t.Run(tc.name+" with another account "+way, func(t *testing.T) {
				t.Parallel()
				exp, _, err := send(t, "", tc.replies, tc.call)
				require.NoError(t, err, "the call must not error")
				for _, request := range exp {
					if user := request["user"]; user != nil && request["type"] != "userRole" {
						assert.Equalf(t, first.SubAccount, user, "the %s request should be for the subaccount", request["type"])
					}
				}
				got, ex, err := send(t, way, tc.replies, tc.call)
				require.NoError(t, err, "the call must not error with another account")
				assert.Equal(t, exp, got, "every request should be for, and signed by, the account the call began with")
				_, err = ex.Accounts.SubAccounts(other, asset.All)
				assert.ErrorIs(t, err, accounts.ErrNoSubAccounts, "no balances should be stored for the other account")
				if tc.stored {
					_, err = ex.Accounts.SubAccounts(first, asset.All)
					assert.NoError(t, err, "the balances should be stored for the account they were read for")
				}
			})
		}
		t.Run(tc.name+" with an account that arrives as it runs", func(t *testing.T) {
			t.Parallel()
			got, _, err := send(t, "that arrives as it runs", tc.replies, tc.call)
			if tc.optional {
				require.NoError(t, err, "the call must not need an account")
				assert.False(t, slices.ContainsFunc(got, func(r map[string]any) bool { return r["user"] != nil }), "the call should not read for an account it began without")
				return
			}
			require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "the call must fail when it begins without an account")
			assert.Empty(t, got, "the call should send nothing without an account")
		})
		t.Run(tc.name+" with an account whose address is invalid", func(t *testing.T) {
			t.Parallel()
			got, _, err := send(t, "whose address is invalid", tc.replies, tc.call)
			require.ErrorIs(t, err, errInvalidAddress, "the call must refuse an account whose address is invalid")
			assert.False(t, slices.ContainsFunc(got, func(r map[string]any) bool { return r["user"] != nil || r["action"] != nil }), "the call should neither read nor act for an account whose address is invalid")
		})
	}
}

//nolint:tparallel // The cases share ex in order
func TestGetWatchAddress(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	_, err := ex.getWatchAddress(t.Context())
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "getWatchAddress should error without credentials")

	// The cases share ex in order, so each also checks that getWatchAddress keeps nothing from the last credentials
	for _, tc := range []struct {
		name        string
		credentials *accounts.Credentials
		exp         string
		err         error
	}{
		{name: "upper-case account", credentials: &accounts.Credentials{Key: strings.ToUpper(testAccountAddress)}, exp: testAccountAddress},
		{name: "upper-case subaccount", credentials: &accounts.Credentials{Key: testAccountAddress, SubAccount: strings.ToUpper(testSubAccountAddress)}, exp: testSubAccountAddress},
		{name: "subaccount of an invalid account", credentials: &accounts.Credentials{Key: "invalid", SubAccount: testSubAccountAddress}, exp: testSubAccountAddress},
		{name: "invalid account", credentials: &accounts.Credentials{Key: "invalid"}, err: errInvalidAddress},
		{name: "invalid subaccount", credentials: &accounts.Credentials{Key: testAccountAddress, SubAccount: "invalid"}, err: errInvalidAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sharedtestvalues.SetTestCredentials(ex, tc.credentials)
			address, err := ex.getWatchAddress(t.Context())
			require.ErrorIsf(t, err, tc.err, "getWatchAddress must return the expected error for %+v", tc.credentials)
			assert.Equalf(t, tc.exp, address, "getWatchAddress should return the watched address for %+v", tc.credentials)
		})
	}
}

func TestGetSigningCredentials(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	_, _, err := ex.getSigningCredentials(t.Context())
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "getSigningCredentials should error without credentials")

	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress})
	_, _, err = ex.getSigningCredentials(t.Context())
	assert.ErrorIs(t, err, errPrivateKeyRequired, "getSigningCredentials should require a private key")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "getSigningCredentials should report a missing private key as an authentication failure")

	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "invalid", Secret: testPrivateKey})
	_, _, err = ex.getSigningCredentials(t.Context())
	assert.ErrorIs(t, err, errInvalidAddress, "getSigningCredentials should reject an invalid account address")

	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey, SubAccount: "invalid"})
	_, _, err = ex.getSigningCredentials(t.Context())
	assert.ErrorIs(t, err, errInvalidAddress, "getSigningCredentials should reject an invalid subaccount address")

	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
	credentials, vaultAddress, err := ex.getSigningCredentials(t.Context())
	require.NoError(t, err, "getSigningCredentials must not error for an account")
	assert.Equal(t, testPrivateKey, credentials.Secret, "getSigningCredentials should return the private key")
	assert.Empty(t, vaultAddress, "getSigningCredentials should not set a vault for an account")

	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: strings.ToUpper(testAccountAddress), Secret: testPrivateKey, SubAccount: strings.ToUpper(testSubAccountAddress)})
	credentials, vaultAddress, err = ex.getSigningCredentials(t.Context())
	require.NoError(t, err, "getSigningCredentials must not error for a subaccount")
	assert.Equal(t, testAccountAddress, credentials.Key, "getSigningCredentials should normalise the account address")
	assert.Equal(t, testSubAccountAddress, vaultAddress, "getSigningCredentials should normalise the subaccount address")
	stored, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	assert.Equal(t, strings.ToUpper(testAccountAddress), stored.Key, "getSigningCredentials should leave the stored account address as configured")
}

func TestGetUserSigningCredentials(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	_, _, err := ex.getUserSigningCredentials(t.Context())
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "getUserSigningCredentials should error without credentials")

	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress, Secret: "invalid"})
	_, _, err = ex.getUserSigningCredentials(t.Context())
	assert.ErrorIs(t, err, errInvalidPrivateKey, "getUserSigningCredentials should reject an invalid private key")

	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress, Secret: testAgentPrivateKey})
	_, _, err = ex.getUserSigningCredentials(t.Context())
	assert.ErrorIs(t, err, errUserSignedMasterRequired, "getUserSigningCredentials should reject an API wallet key")

	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: strings.ToUpper(testAccountAddress), Secret: testPrivateKey, SubAccount: strings.ToUpper(testSubAccountAddress)})
	credentials, subAccount, err := ex.getUserSigningCredentials(t.Context())
	require.NoError(t, err, "getUserSigningCredentials must not error for the account's own key")
	assert.Equal(t, testPrivateKey, credentials.Secret, "getUserSigningCredentials should return the private key")
	assert.Equal(t, testSubAccountAddress, subAccount, "getUserSigningCredentials should normalise the subaccount address")
}

//nolint:tparallel // The cases share ex and its role lookup count in order
func TestValidateCachedAuthority(t *testing.T) {
	t.Parallel()
	ex, roleLookups := newRoleServerExchange(t, map[string]string{testAccountAddress: `{"role":"user"}`}, nil, nil)
	// The cases share ex and its role server in order, as the lookup count after them covers them all
	for _, tc := range []struct {
		name        string
		credentials *accounts.Credentials
		err         error
	}{
		{name: "invalid account", credentials: &accounts.Credentials{Key: "invalid"}, err: errInvalidAddress},
		{name: "invalid subaccount", credentials: &accounts.Credentials{Key: testAccountAddress, SubAccount: "invalid"}, err: errInvalidAddress},
		{name: "invalid private key", credentials: &accounts.Credentials{Key: testAccountAddress, Secret: "invalid"}, err: errInvalidPrivateKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ex.validateCachedAuthority(t.Context(), tc.credentials, false)
			assert.ErrorIsf(t, err, tc.err, "validateCachedAuthority should reject %+v", tc.credentials)
		})
	}
	assert.Zero(t, roleLookups.Load(), "validateCachedAuthority should not look up roles for invalid credentials")

	credentials := &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey}
	validationKey, err := ex.validateCachedAuthority(t.Context(), credentials, false)
	require.NoError(t, err, "validateCachedAuthority must not error for the account's own key")
	exp := authorityValidationKey{accountAddress: testAccountAddress, signerAddress: testAccountAddress, mainnet: true}
	assert.Equal(t, exp, validationKey, "validateCachedAuthority should key the account, signer and environment")
	assert.Equal(t, int32(1), roleLookups.Load(), "validateCachedAuthority should look up the account role once")

	cachedKey, err := ex.validateCachedAuthority(t.Context(), credentials, false)
	require.NoError(t, err, "validateCachedAuthority must not error for cached authority")
	assert.Equal(t, validationKey, cachedKey, "validateCachedAuthority should return the cached key")
	assert.Equal(t, int32(1), roleLookups.Load(), "validateCachedAuthority should not repeat a cached validation")

	_, err = ex.validateCachedAuthority(t.Context(), credentials, true)
	require.NoError(t, err, "validateCachedAuthority must not error when forced")
	assert.Equal(t, int32(2), roleLookups.Load(), "validateCachedAuthority should revalidate when forced")

	watchOnly := &accounts.Credentials{Key: testAccountAddress}
	_, err = ex.validateCachedAuthority(t.Context(), watchOnly, false)
	require.NoError(t, err, "validateCachedAuthority must not error for a watch-only account")
	assert.Equal(t, int32(3), roleLookups.Load(), "validateCachedAuthority should revalidate a different signer")

	// The cases alternate the credentials on ex in order, each checking that the other's validation stays cached
	for _, alternate := range []struct {
		name        string
		credentials *accounts.Credentials
	}{
		{name: "signing account", credentials: credentials},
		{name: "watch-only account", credentials: watchOnly},
	} {
		t.Run(alternate.name, func(t *testing.T) {
			_, err = ex.validateCachedAuthority(t.Context(), alternate.credentials, false)
			require.NoError(t, err, "validateCachedAuthority must not error for alternating credentials")
			assert.Equal(t, int32(3), roleLookups.Load(), "validateCachedAuthority should keep a validation while other credentials are validated")
		})
	}

	ex.SetDefaults()
	assert.Empty(t, ex.authorityValidations, "SetDefaults should clear the cached validations")
	assert.NotNil(t, ex.authorityValidations, "SetDefaults should make the validation cache")

	subAccounts, subAccountLookups := newRoleServerExchange(t, map[string]string{
		testAccountAddress:    `{"role":"user"}`,
		testSubAccountAddress: `{"role":"subAccount","data":{"master":"` + testAccountAddress + `"}}`,
		testOtherAddress:      `{"role":"subAccount","data":{"master":"` + testAccountAddress + `"}}`,
	}, nil, nil)
	// The cases share subAccounts in order, alternating its subaccounts, as the lookups counted after them show
	for pass := range 2 {
		for _, subAccount := range []string{testSubAccountAddress, testOtherAddress} {
			t.Run("pass "+strconv.Itoa(pass+1)+" of "+subAccount, func(t *testing.T) {
				_, err := subAccounts.validateCachedAuthority(t.Context(), &accounts.Credentials{Key: testAccountAddress, SubAccount: subAccount}, false)
				require.NoErrorf(t, err, "validateCachedAuthority must not error for subaccount %s", subAccount)
			})
		}
	}
	assert.Equal(t, int32(4), subAccountLookups.Load(), "validateCachedAuthority should validate each alternating subaccount once")

	// The role server reads roles on each request, so the account can lose its role between validations
	roles := map[string]string{testAccountAddress: `{"role":"user"}`}
	revoked, revokedLookups := newRoleServerExchange(t, roles, nil, nil)
	_, err = revoked.validateCachedAuthority(t.Context(), credentials, false)
	require.NoError(t, err, "validateCachedAuthority must not error before the account loses its role")
	roles[testAccountAddress] = `{"role":"missing"}`
	_, err = revoked.validateCachedAuthority(t.Context(), credentials, true)
	require.ErrorIs(t, err, errConfiguredAccountMissing, "validateCachedAuthority must return a failed forced revalidation")
	_, err = revoked.validateCachedAuthority(t.Context(), credentials, false)
	assert.ErrorIs(t, err, errConfiguredAccountMissing, "validateCachedAuthority should not keep a validation that a forced revalidation failed")
	assert.Equal(t, int32(3), revokedLookups.Load(), "validateCachedAuthority should look the account up again after a failed forced revalidation")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	configured, err := e.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	validationKey, err = e.validateCachedAuthority(t.Context(), configured, true)
	require.NoError(t, err, "validateCachedAuthority must not error for the configured credentials")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, exp, validationKey, "validateCachedAuthority should key the mock account, its own signer and mainnet")
	} else {
		assert.Equal(t, configuredAuthorityKey(t, e), validationKey, "validateCachedAuthority should key the configured account, vault, signer and environment")
	}
}

//nolint:tparallel // The cases share ex in order while a validation is held
func TestAuthorityLock(t *testing.T) {
	t.Parallel()
	// newHeldRoleServer answers the subaccount's role lookups only once release is called, and signals each on held
	newHeldRoleServer := func(t *testing.T) (ex *Exchange, held <-chan struct{}, release func(), lookups *atomic.Int32) {
		t.Helper()
		heldLookups, released := make(chan struct{}, 8), make(chan struct{})
		var once sync.Once
		release = func() { once.Do(func() { close(released) }) }
		lookups = new(atomic.Int32)
		ex = newInfoAnswerExchange(t, func(body *InfoRequest) string {
			response := `{"role":"user"}`
			if body.User == testSubAccountAddress {
				lookups.Add(1)
				heldLookups <- struct{}{}
				<-released
				response = `{"role":"subAccount","data":{"master":"` + testAccountAddress + `"}}`
			}
			return response
		})
		// Cleanups run last registered first, so a failed test releases the held lookups before the server waits for them
		t.Cleanup(release)
		return ex, heldLookups, release, lookups
	}
	validate := func(ex *Exchange, credentials *accounts.Credentials, force bool) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := ex.validateCachedAuthority(t.Context(), credentials, force)
			done <- err
		}()
		return done
	}
	// The waits are bounded only so that a validation that never returns fails the test rather than hanging it; the
	// bound is long, as a process frozen past it would otherwise fail a test whose result is ready
	const hangBound = 30 * time.Second
	waitHeld := func(t *testing.T, held <-chan struct{}) {
		t.Helper()
		select {
		case <-held:
		case <-time.After(hangBound):
			require.FailNow(t, "The subaccount's role lookup must reach the venue")
		}
	}
	waitDone := func(t *testing.T, done <-chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(hangBound):
			require.FailNow(t, "validateCachedAuthority must return once the venue answers")
			return nil
		}
	}
	account := &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey}
	subAccount := &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey, SubAccount: testSubAccountAddress}

	ex, held, release, lookups := newHeldRoleServer(t)
	_, err := ex.validateCachedAuthority(t.Context(), account, false)
	require.NoError(t, err, "validateCachedAuthority must not error for the account")
	first := validate(ex, subAccount, false)
	waitHeld(t, held)
	require.True(t, ex.authorityValidationMu.TryLock(), "validateCachedAuthority must not hold the shared lock across an authority's lookups")
	ex.authorityValidationMu.Unlock()
	// Authorities differing from the subaccount's in any part have locks of their own; the cases share ex in order
	// while the subaccount's lookup is held
	for _, tc := range []struct {
		name string
		key  authorityValidationKey
	}{
		{name: "no vault", key: authorityValidationKey{accountAddress: testAccountAddress, signerAddress: testAccountAddress, mainnet: true}},
		{name: "another signer", key: authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress, signerAddress: testOtherAddress, mainnet: true}},
		{name: "testnet", key: authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress, signerAddress: testAccountAddress}},
		{name: "another account", key: authorityValidationKey{accountAddress: testOtherAddress, vaultAddress: testSubAccountAddress, signerAddress: testAccountAddress, mainnet: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := tc.key
			otherLock := ex.authorityLock(&other)
			require.Truef(t, otherLock.TryLock(), "validateCachedAuthority must not hold the lock of authority %+v across another authority's lookups", other)
			otherLock.Unlock()
		})
	}
	select {
	case err := <-validate(ex, account, false):
		assert.NoError(t, err, "validateCachedAuthority should return a cached authority while another is validated")
	case <-time.After(hangBound):
		release()
		require.FailNow(t, "validateCachedAuthority must not hold a cached authority up behind another authority's lookups")
	}
	// A second validation of the same authority waits for the first and takes its result
	second := validate(ex, subAccount, false)
	select {
	case <-held:
		assert.Fail(t, "validateCachedAuthority should wait for the same authority's validation under way")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	require.NoError(t, waitDone(t, first), "validateCachedAuthority must not error for the subaccount")
	require.NoError(t, waitDone(t, second), "validateCachedAuthority must not error while the same authority is validated")
	assert.Equal(t, int32(1), lookups.Load(), "validateCachedAuthority should look an authority up once while it is validated")

	// An invalidation waits for the authority's validation under way, which would otherwise cache the authority after it
	invalidating, held, release, _ := newHeldRoleServer(t)
	forced := validate(invalidating, subAccount, true)
	waitHeld(t, held)
	subAccountKey := authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress, signerAddress: testAccountAddress, mainnet: true}
	invalidated := make(chan struct{})
	go func() {
		invalidating.invalidateAuthority(&subAccountKey)
		close(invalidated)
	}()
	select {
	case <-invalidated:
		assert.Fail(t, "invalidateAuthority should wait for the authority's validation under way")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	require.NoError(t, waitDone(t, forced), "validateCachedAuthority must not error once the venue answers")
	select {
	case <-invalidated:
	case <-time.After(hangBound):
		require.FailNow(t, "invalidateAuthority must return once the validation under way finishes")
	}
	invalidating.authorityValidationMu.Lock()
	_, cached := invalidating.authorityValidations[subAccountKey]
	invalidating.authorityValidationMu.Unlock()
	assert.False(t, cached, "invalidateAuthority should clear the validation under way when it was called")
}

func TestInvalidateAuthority(t *testing.T) {
	t.Parallel()
	validationKey := authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress, signerAddress: testAccountAddress, mainnet: true}
	otherSubAccountKey := authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testOtherAddress, signerAddress: testAccountAddress, mainnet: true}
	for _, tc := range []struct {
		name         string
		key          authorityValidationKey
		expValidated bool
	}{
		{name: "matching authority", key: validationKey},
		{name: "another account", key: authorityValidationKey{accountAddress: testOtherAddress, vaultAddress: testSubAccountAddress, signerAddress: testAccountAddress, mainnet: true}, expValidated: true},
		{name: "no vault", key: authorityValidationKey{accountAddress: testAccountAddress, signerAddress: testAccountAddress, mainnet: true}, expValidated: true},
		{name: "no signer", key: authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress, mainnet: true}, expValidated: true},
		{name: "testnet", key: authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress, signerAddress: testAccountAddress}, expValidated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := &Exchange{authorityValidations: map[authorityValidationKey]struct{}{validationKey: {}, otherSubAccountKey: {}}}
			ex.invalidateAuthority(&tc.key)
			_, validated := ex.authorityValidations[validationKey]
			assert.Equalf(t, tc.expValidated, validated, "invalidateAuthority should clear only a matching validation, given %+v", tc.key)
			assert.Containsf(t, ex.authorityValidations, otherSubAccountKey, "invalidateAuthority should keep other validations, given %+v", tc.key)
		})
	}
}

func TestValidateAuthority(t *testing.T) {
	t.Parallel()
	agentAddress := testKeyAddress(t, testAgentPrivateKey)
	user := `{"role":"user"}`
	for _, tc := range []struct {
		name    string
		key     authorityValidationKey
		roles   map[string]string
		leaders map[string]string
		err     error
	}{
		{name: "account", key: authorityValidationKey{accountAddress: testAccountAddress}, roles: map[string]string{testAccountAddress: user}},
		{name: "account role lookup fails", key: authorityValidationKey{accountAddress: testAccountAddress}, roles: map[string]string{testAccountAddress: roleServerUnavailable}, err: request.ErrBadStatus},
		{name: "missing account", key: authorityValidationKey{accountAddress: testAccountAddress}, err: errConfiguredAccountMissing},
		{name: "account is an agent", key: authorityValidationKey{accountAddress: testAccountAddress}, roles: map[string]string{testAccountAddress: `{"role":"agent","data":{"user":"` + testOtherAddress + `"}}`}, err: errConfiguredAccountNotUser},
		{name: "account is a subaccount", key: authorityValidationKey{accountAddress: testAccountAddress}, roles: map[string]string{testAccountAddress: `{"role":"subAccount","data":{"master":"` + testOtherAddress + `"}}`}, err: errConfiguredAccountNotUser},
		{name: "account is a vault", key: authorityValidationKey{accountAddress: testAccountAddress}, roles: map[string]string{testAccountAddress: `{"role":"vault"}`}, err: errConfiguredAccountNotUser},
		{
			name:  "owned subaccount",
			key:   authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress},
			roles: map[string]string{testAccountAddress: user, testSubAccountAddress: `{"role":"subAccount","data":{"master":"` + testAccountAddress + `"}}`},
		},
		{
			name:  "foreign subaccount",
			key:   authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress},
			roles: map[string]string{testAccountAddress: user, testSubAccountAddress: `{"role":"subAccount","data":{"master":"` + testOtherAddress + `"}}`},
			err:   errVaultNotAuthorised,
		},
		{
			name:  "vault role lookup fails",
			key:   authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress},
			roles: map[string]string{testAccountAddress: user, testSubAccountAddress: roleServerUnavailable},
			err:   request.ErrBadStatus,
		},
		{
			name:    "led vault",
			key:     authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress},
			roles:   map[string]string{testAccountAddress: user, testSubAccountAddress: `{"role":"vault"}`},
			leaders: map[string]string{testSubAccountAddress: strings.ToUpper(testAccountAddress)},
		},
		{
			name:    "foreign vault",
			key:     authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress},
			roles:   map[string]string{testAccountAddress: user, testSubAccountAddress: `{"role":"vault"}`},
			leaders: map[string]string{testSubAccountAddress: testOtherAddress},
			err:     errVaultNotAuthorised,
		},
		{
			name:    "vault details lookup fails",
			key:     authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress},
			roles:   map[string]string{testAccountAddress: user, testSubAccountAddress: `{"role":"vault"}`},
			leaders: map[string]string{testSubAccountAddress: roleServerUnavailable},
			err:     request.ErrBadStatus,
		},
		{
			name:  "vault address is a user",
			key:   authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress},
			roles: map[string]string{testAccountAddress: user, testSubAccountAddress: user},
			err:   errVaultNotAuthorised,
		},
		{
			name:  "account signs",
			key:   authorityValidationKey{accountAddress: testAccountAddress, signerAddress: testAccountAddress},
			roles: map[string]string{testAccountAddress: user},
		},
		{
			name:  "approved API wallet",
			key:   authorityValidationKey{accountAddress: testAccountAddress, signerAddress: agentAddress},
			roles: map[string]string{testAccountAddress: user, agentAddress: `{"role":"agent","data":{"user":"` + testAccountAddress + `"}}`},
		},
		{
			name:  "another account's API wallet",
			key:   authorityValidationKey{accountAddress: testAccountAddress, signerAddress: agentAddress},
			roles: map[string]string{testAccountAddress: user, agentAddress: `{"role":"agent","data":{"user":"` + testOtherAddress + `"}}`},
			err:   errSignerNotAuthorised,
		},
		{
			name:  "unapproved signer",
			key:   authorityValidationKey{accountAddress: testAccountAddress, signerAddress: agentAddress},
			roles: map[string]string{testAccountAddress: user, agentAddress: user},
			err:   errSignerNotAuthorised,
		},
		{
			name:  "signer role lookup fails",
			key:   authorityValidationKey{accountAddress: testAccountAddress, signerAddress: agentAddress},
			roles: map[string]string{testAccountAddress: user, agentAddress: roleServerUnavailable},
			err:   request.ErrBadStatus,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newRoleServerExchange(t, tc.roles, tc.leaders, nil)
			assert.ErrorIs(t, ex.validateAuthority(t.Context(), &tc.key), tc.err, "validateAuthority should return the expected error")
		})
	}

	t.Run("configured account", func(t *testing.T) {
		t.Parallel()
		// The mock responses link the test agent and subaccount to the mock account
		key := authorityValidationKey{accountAddress: testAccountAddress, vaultAddress: testSubAccountAddress, signerAddress: testAgentAddress, mainnet: true}
		if mockTests && e.HTTPRecording {
			t.Skip("The mock responses alone link the test agent and subaccount to the mock account")
		}
		if !mockTests {
			sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
			key = configuredAuthorityKey(t, e)
		}
		assert.NoError(t, e.validateAuthority(t.Context(), &key), "validateAuthority should accept the configured account, vault and signer")
	})
}

func TestIsMainnetEnvironment(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	assert.True(t, ex.isMainnetEnvironment(), "isMainnetEnvironment should default to mainnet without a config")
	ex.Config = &config.Exchange{}
	assert.True(t, ex.isMainnetEnvironment(), "isMainnetEnvironment should be mainnet when sandbox is off")
	ex.Config.UseSandbox = true
	assert.False(t, ex.isMainnetEnvironment(), "isMainnetEnvironment should be testnet when sandbox is on")
}

func TestNextNonce(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	first := ex.nextNonce()
	assert.InDelta(t, time.Now().UnixMilli(), first, float64(time.Minute.Milliseconds()), "nextNonce should follow the clock in milliseconds")
	assert.Greater(t, ex.nextNonce(), first, "nextNonce should strictly increase")

	ex.lastNonce.Store(1 << 62)
	assert.Equal(t, uint64(1<<62+1), ex.nextNonce(), "nextNonce should step past a nonce ahead of the clock")

	// Each goroutine takes many nonces, to make it likely that two ask at the same moment
	const goroutines, each = 32, 10000
	var mu sync.Mutex
	seen := make(map[uint64]struct{}, goroutines*each)
	var wg sync.WaitGroup
	for range goroutines {
		wg.Go(func() {
			nonces := make([]uint64, each)
			for i := range nonces {
				nonces[i] = ex.nextNonce()
			}
			mu.Lock()
			defer mu.Unlock()
			for _, nonce := range nonces {
				seen[nonce] = struct{}{}
			}
		})
	}
	// Bounded, so a nextNonce that never returns under contention fails the test rather than hanging it
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		require.FailNow(t, "nextNonce must return to every concurrent caller")
	}
	assert.Len(t, seen, goroutines*each, "nextNonce should return a unique nonce to every concurrent caller")
}
