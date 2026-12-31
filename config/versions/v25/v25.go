// Package v25 adds the NanoNode portfolio provider, which reads Nano (XNO) address balances from a public Nano node.
package v25

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/buger/jsonparser"
	"github.com/thrasher-corp/gocryptotrader/common"
)

// ProviderName is the name of the provider this version adds
const ProviderName = "NanoNode"

// Provider is the provider entry the upgrade appends
var Provider = []byte(`{"name":"NanoNode","enabled":true}`)

// Version implements ConfigVersion to add the NanoNode portfolio provider
type Version struct{}

// UpgradeConfig appends the NanoNode provider to portfolioAddresses.providers unless a provider of that name is
// already listed. A config without a providers list is left alone, and so is one whose Ethplorer or XRPScan, which version
// 6 enables, was removed or turned off, to preserve its owner's choice
func (*Version) UpgradeConfig(_ context.Context, config []byte) ([]byte, error) {
	entries, ok, err := providers(config)
	if err != nil || !ok {
		return config, err
	}
	if slices.ContainsFunc(entries, isNanoNode) {
		return config, nil
	}
	for _, name := range []string{"Ethplorer", "XRPScan"} {
		listed := slices.IndexFunc(entries, func(entry []byte) bool {
			entryName, _ := jsonparser.GetString(entry, "name")
			return strings.EqualFold(entryName, name)
		})
		if listed == -1 {
			return config, nil
		}
		if enabled, _ := jsonparser.GetBoolean(entries[listed], "enabled"); !enabled {
			return config, nil
		}
	}
	return setProviders(config, append(entries, Provider))
}

// DowngradeConfig removes the NanoNode provider, which earlier versions do not know
func (*Version) DowngradeConfig(_ context.Context, config []byte) ([]byte, error) {
	entries, ok, err := providers(config)
	if err != nil || !ok {
		return config, err
	}
	kept := make([][]byte, 0, len(entries))
	for _, entry := range entries {
		if !isNanoNode(entry) {
			kept = append(kept, entry)
		}
	}
	if len(kept) == len(entries) {
		return config, nil
	}
	return setProviders(config, kept)
}

// providers returns the entries of portfolioAddresses.providers, and false when the config has no such list
func providers(config []byte) (entries [][]byte, ok bool, err error) {
	_, valueType, _, err := jsonparser.Get(config, "portfolioAddresses", "providers")
	switch {
	case errors.Is(err, jsonparser.KeyPathNotFoundError):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("%w portfolio providers: %w", common.ErrGettingField, err)
	case valueType != jsonparser.Array:
		return nil, false, nil
	}
	if _, err := jsonparser.ArrayEach(config, func(value []byte, _ jsonparser.ValueType, _ int, _ error) {
		entries = append(entries, bytes.Clone(value))
	}, "portfolioAddresses", "providers"); err != nil {
		return nil, false, fmt.Errorf("%w portfolio providers: %w", common.ErrGettingField, err)
	}
	return entries, true, nil
}

// isNanoNode reports whether a provider entry is the NanoNode provider, matching names as the portfolio does
func isNanoNode(entry []byte) bool {
	name, err := jsonparser.GetString(entry, "name")
	return err == nil && strings.EqualFold(name, ProviderName)
}

func setProviders(config []byte, entries [][]byte) ([]byte, error) {
	list := append(append([]byte{'['}, bytes.Join(entries, []byte{','})...), ']')
	updated, err := jsonparser.Set(config, list, "portfolioAddresses", "providers")
	if err != nil {
		return config, fmt.Errorf("%w portfolio providers: %w", common.ErrSettingField, err)
	}
	return updated, nil
}
