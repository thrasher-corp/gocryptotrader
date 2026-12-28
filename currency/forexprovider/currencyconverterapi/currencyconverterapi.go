// Package currencyconverter package
// https://free.currencyconverterapi.com/
package currencyconverter

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency/forexprovider/base"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// Setup sets appropriate values for CurrencyLayer
func (c *CurrencyConverter) Setup(config base.Settings) error {
	c.Name = config.Name
	c.APIKey = config.APIKey
	c.APIKeyLvl = config.APIKeyLvl
	c.Enabled = config.Enabled
	c.Verbose = config.Verbose
	c.PrimaryProvider = config.PrimaryProvider
	var err error
	c.Requester, err = request.New(c.Name,
		common.NewHTTPClientWithTimeout(base.DefaultTimeOut),
		request.WithLimiter(request.NewBasicRateLimit(rateInterval, requestRate, 1)))
	return err
}

// GetRates returns the base currency's rate against each comma-separated symbol, named as the currency store reads it,
// such as USDAUD
func (c *CurrencyConverter) GetRates(baseCurrency, symbols string) (map[string]float64, error) {
	pairs := strings.Split(symbols, ",")
	for i := range pairs {
		pairs[i] = baseCurrency + "_" + pairs[i]
	}
	batchSize := len(pairs)
	if c.APIKey == "" || c.APIKey == defaultAPIKey {
		batchSize = 2 // ConvertMany takes no more without a key
	}
	rates := make(map[string]float64, len(pairs))
	for batch := range slices.Chunk(pairs, batchSize) {
		result, err := c.ConvertMany(batch)
		if err != nil {
			return nil, err
		}
		for pair, rate := range result {
			rates[strings.ReplaceAll(pair, "_", "")] = rate
		}
	}
	return rates, nil
}

// ConvertMany takes 2 or more currencies depending on if using the free
// or paid API
func (c *CurrencyConverter) ConvertMany(currencies []string) (map[string]float64, error) {
	if len(currencies) > 2 && (c.APIKey == "" || c.APIKey == defaultAPIKey) {
		return nil, errors.New("currency fetching is limited to two currencies per request")
	}

	result := make(map[string]float64)
	v := url.Values{}
	joined := strings.Join(currencies, ",")
	v.Set("q", joined)
	v.Set("compact", "ultra")

	err := c.SendHTTPRequest(APIEndpointConvert, v, &result)
	if err != nil {
		return nil, err
	}

	return result, nil
}

// Convert gets the conversion rate for the supplied currencies
func (c *CurrencyConverter) Convert(from, to string) (map[string]float64, error) {
	result := make(map[string]float64)
	v := url.Values{}
	v.Set("q", from+"_"+to)
	v.Set("compact", "ultra")

	err := c.SendHTTPRequest(APIEndpointConvert, v, &result)
	if err != nil {
		return nil, err
	}

	return result, nil
}

// GetSupportedCurrencies returns a list of the supported currencies
func (c *CurrencyConverter) GetSupportedCurrencies() ([]string, error) {
	var result Currencies

	err := c.SendHTTPRequest(APIEndpointCurrencies, url.Values{}, &result)
	if err != nil {
		return nil, err
	}

	return slices.AppendSeq(make([]string, 0, len(result.Results)), maps.Keys(result.Results)), nil
}

// GetCountries returns a list of the supported countries and
// their symbols
func (c *CurrencyConverter) GetCountries() (map[string]CountryItem, error) {
	var result Countries

	err := c.SendHTTPRequest(APIEndpointCountries, url.Values{}, &result)
	if err != nil {
		return nil, err
	}

	return result.Results, nil
}

// SendHTTPRequest sends a GET request to an endpoint of the paid API, or of the free API without a key
func (c *CurrencyConverter) SendHTTPRequest(endPoint string, values url.Values, result any) error {
	address, auth := APIEndpointFreeURL, request.AuthType(request.UnauthenticatedRequest)
	if c.APIKey != "" && c.APIKey != defaultAPIKey {
		address, auth = APIEndpointURL, request.AuthenticatedRequest
		values.Set("apiKey", c.APIKey)
	}
	item := &request.Item{
		Method:  http.MethodGet,
		Path:    common.EncodeURLValues(address+APIEndpointVersion+"/"+endPoint, values),
		Result:  result,
		Verbose: c.Verbose,
	}
	err := c.Requester.SendPayload(context.TODO(), request.Unset, func() (*request.Item, error) {
		return item, nil
	}, auth)
	if err != nil {
		return fmt.Errorf("currency converter API: %s request error: %w", endPoint, err)
	}
	return nil
}
