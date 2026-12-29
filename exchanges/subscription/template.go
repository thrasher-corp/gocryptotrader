package subscription

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

const (
	deviceControl   = "\x11"
	groupSeparator  = "\x1D"
	recordSeparator = "\x1E"
)

var (
	errAssetRecords             = errors.New("subscription template did not generate the expected number of asset records")
	errPairRecords              = errors.New("subscription template did not generate the expected number of pair records")
	errTooManyBatchSizePerAsset = errors.New("more than one BatchSize directive inside an AssetSeparator")
	errNoTemplateContent        = errors.New("subscription template did not generate content")
	errInvalidTemplate          = errors.New("GetSubscriptionTemplate did not return a template")
	// ErrMixedExpansion reports a list which mixes expanded and unexpanded subscriptions
	ErrMixedExpansion = errors.New("subscription list mixes expanded and unexpanded entries")
)

// AuthenticatedSubscriptionGenerator optionally provides configured eligibility independently of login readiness.
// Existing IExchange implementations can continue to use their runtime authentication check.
type AuthenticatedSubscriptionGenerator interface {
	CanGenerateAuthenticatedSubscriptions() bool
}

type tplCtx struct {
	S              *Subscription
	AssetPairs     assetPairs
	PairSeparator  string
	AssetSeparator string
	BatchSize      string
}

// IsExpanded reports whether every subscription in the list has already been expanded.
// It returns true for an empty list, false when no entry is expanded, and ErrMixedExpansion
// when the list mixes the two, since a mixed list has no unambiguous expansion stage.
func (l List) IsExpanded() (bool, error) {
	if len(l) == 0 {
		return true, nil
	}
	expanded := 0
	for _, s := range l {
		if s == nil {
			return false, fmt.Errorf("%w: list contains a nil subscription", common.ErrNilPointer)
		}
		if s.QualifiedChannel != "" {
			expanded++
		}
	}
	switch expanded {
	case 0:
		return false, nil
	case len(l):
		return true, nil
	default:
		return false, ErrMixedExpansion
	}
}

// ExpandTemplates returns a list of Subscriptions with Template expanded
// May be called on already expanded subscriptions: Passes $s through unprocessed if QualifiedChannel is already populated
// Calls e.GetSubscriptionTemplate to find a template for each subscription
// Filters authenticated subscriptions using configured generation eligibility when available
// See README.md for more details
// The exchange can optionally implement ListValidator to have custom validation on subscriptions
//
// Ownership: no returned Subscription is the same value as, or shares its mutable state with, an
// input Subscription, so callers may modify the result freely. Entries which pass through unexpanded
// are copied along with their Key so that they still reconcile against a Store, whereas freshly
// expanded entries are new and unkeyed. Keys are opaque handles and are not deep copied; values
// nested inside Params remain shared with the input Subscription
func (l List) ExpandTemplates(e IExchange) (List, error) {
	expanded, err := l.IsExpanded()
	if err != nil {
		return nil, err
	}
	if expanded {
		// Empty list, or already processed
		return l.cloneWithKeys(), nil
	}

	authenticated := e.CanUseAuthenticatedWebsocketEndpoints()
	if generator, ok := e.(AuthenticatedSubscriptionGenerator); ok {
		authenticated = generator.CanGenerateAuthenticatedSubscriptions()
	}
	if !authenticated {
		n := List{}
		for _, s := range l {
			if !s.Authenticated {
				n = append(n, s)
			}
		}
		l = n
	}

	ap, err := l.assetPairs(e)
	if err != nil {
		return nil, err
	}

	assets := asset.Items(slices.Sorted(maps.Keys(ap))) // text/template ranges maps in sorted order

	subs := List{}
	for _, s := range l {
		expanded, err2 := expandTemplate(e, s, maps.Clone(ap), assets)
		if err2 != nil {
			err = common.AppendError(err, fmt.Errorf("%s: %w", s, err2))
			continue
		}

		subs = append(subs, expanded...)
	}

	// Validate the subscriptions after expansion to capture fields that will be used in the template
	if v, ok := e.(ListValidator); ok {
		// Need to check against the already stored subscriptions, as we add additional subscriptions
		storedSubs, err := e.GetSubscriptions()
		if err != nil {
			return nil, err
		}
		if err := v.ValidateSubscriptions(slices.Concat(subs, storedSubs)); err != nil {
			return nil, fmt.Errorf("error validating subscriptions: %w", err)
		}
	}

	return subs, err
}

// ExpandTemplatesIfNeeded expands subscription templates for any entries which are not qualified yet
// The manager expands subscriptions before calling an exchange's Subscribe or Unsubscribe and, once
// subscribed, reconciles that same list against the exchange's websocket subscription store
// (exchange/websocket/manager.go). Re-expanding an already qualified list would hand back copies of
// the manager's subscriptions, so the keys and states the exchange sets would land on the copies.
// Passing already qualified lists through untouched keeps those changes on the manager's subscriptions
// while leaving direct callers, which subscribe with unqualified lists, unchanged.
// See #2372
func (l List) ExpandTemplatesIfNeeded(e IExchange) (List, error) {
	expanded, err := l.IsExpanded()
	if err != nil {
		return nil, err
	}
	if expanded {
		return l, nil
	}
	return l.ExpandTemplates(e)
}

func expandTemplate(e IExchange, s *Subscription, ap assetPairs, assets asset.Items) (List, error) {
	if s.QualifiedChannel != "" {
		// Already qualified: hand back a copy which keeps the Key so the caller can still reconcile it
		return List{s.cloneWithKey()}, nil
	}

	t, err := e.GetSubscriptionTemplate(s)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, errInvalidTemplate
	}

	subCtx := &tplCtx{
		S:              s,
		PairSeparator:  recordSeparator,
		AssetSeparator: groupSeparator,
		BatchSize:      deviceControl + "BS",
	}

	subs := List{}

	if len(s.Pairs) != 0 {
		// We deliberately do not check Availability of sub Pairs because users have edge cases to subscribe to non-existent pairs
		for a := range ap {
			ap[a] = s.Pairs
		}
	}

	switch s.Asset {
	case asset.All:
		if len(ap) == 0 {
			return List{}, nil // No assets enabled; only asset.Empty subs may continue
		}
		subCtx.AssetPairs = ap
	default:
		if s.Asset != asset.Empty && len(ap[s.Asset]) == 0 {
			return List{}, nil // No pairs enabled for this sub asset
		}
		// This deliberately includes asset.Empty to harmonise handling
		subCtx.AssetPairs = assetPairs{
			s.Asset: ap[s.Asset],
		}
		assets = asset.Items{s.Asset}
	}

	buf := &bytes.Buffer{}
	if err := t.Execute(buf, subCtx); err != nil {
		return nil, err
	}

	out := strings.TrimSpace(buf.String())

	// Remove a single trailing AssetSeparator; don't use a cutset to avoid removing 2 or more
	out = strings.TrimSpace(strings.TrimSuffix(out, subCtx.AssetSeparator))

	assetRecords := strings.Split(out, subCtx.AssetSeparator)
	if len(assetRecords) != len(assets) {
		return nil, fmt.Errorf("%w: Got %d; Expected %d", errAssetRecords, len(assetRecords), len(assets))
	}

	for i, assetChannels := range assetRecords {
		a := assets[i]
		pairs := subCtx.AssetPairs[a]

		xpandPairs := strings.Contains(assetChannels, subCtx.PairSeparator)

		/* Batching:
		- We start by assuming we'll get 1 batch sized to contain all pairs. Maybe a comma-separated list, or just the asset name
		- If a BatchSize directive is found, we expect it to come right at the end, and be followed by the batch size as a number
		- We'll then split into N batches of that size
		- If no batchSize was declared, but we saw a PairSeparator, then we expect to see one line per pair, so batchSize is 1
		*/
		batchSize := len(pairs)
		if b := strings.Split(assetChannels, subCtx.BatchSize); len(b) > 2 {
			return nil, fmt.Errorf("%w for %s", errTooManyBatchSizePerAsset, a)
		} else if len(b) == 2 {
			assetChannels = b[0]
			if batchSize, err = strconv.Atoi(strings.TrimSpace(b[1])); err != nil {
				return nil, fmt.Errorf("%s: %w", s, common.GetTypeAssertError("int", b[1], "batchSize"))
			}
		} else if xpandPairs {
			batchSize = 1
		}

		// Trim space, then only one pair separator, then any more space.
		assetChannels = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(assetChannels), subCtx.PairSeparator))

		if assetChannels == "" {
			continue
		}

		batches := common.Batch(pairs, batchSize)

		pairLines := strings.Split(assetChannels, subCtx.PairSeparator)

		if s.Asset != asset.Empty && len(pairLines) != len(batches) {
			// The number of lines we get generated must match the number of pair batches we expect
			return nil, fmt.Errorf("%w for %s: Got %d; Expected %d", errPairRecords, a, len(pairLines), len(batches))
		}

		for j, channel := range pairLines {
			c := s.Clone()
			c.Asset = a
			channel = strings.TrimSpace(channel)
			if channel == "" {
				return nil, fmt.Errorf("%w for %s: %s", errNoTemplateContent, a, s)
			}
			c.QualifiedChannel = channel
			if s.Asset != asset.Empty {
				c.Pairs = batches[j]
			}
			subs = append(subs, c)
		}
	}

	return subs, nil
}
