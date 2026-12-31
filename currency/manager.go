package currency

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

// Public errors
var (
	ErrAssetNotFound                    = errors.New("asset type not found in pair store")
	ErrPairAlreadyEnabled               = errors.New("pair already enabled")
	ErrPairFormatIsNil                  = errors.New("pair format is nil")
	ErrPairManagerNotInitialised        = errors.New("pair manager not initialised")
	ErrPairNotContainedInAvailablePairs = errors.New("pair not contained in available pairs")
	ErrPairNotEnabled                   = errors.New("pair not enabled")
	ErrPairNotFound                     = errors.New("pair not found")
	ErrSymbolStringEmpty                = errors.New("symbol string is empty")
)

var (
	errPairStoreIsNil      = errors.New("pair store is nil")
	errPairMatcherIsNil    = errors.New("pair matcher is nil")
	errPairConfigFormatNil = errors.New("pair config format is nil")
)

const (
	keyByteChanges  uint8 = 1 << iota // an upper case letter, which a matcher key holds lower cased, or a non-ASCII byte
	keyByteDelimits                   // punctuation, which a delimited symbol's key drops once
)

// keyBytes classifies each byte for matching a symbol, so that a symbol already in its key's form is found by one pass
var keyBytes = func() (classes [256]uint8) {
	for c := range classes {
		switch {
		case c >= utf8.RuneSelf, 'A' <= c && c <= 'Z':
			classes[c] = keyByteChanges
		case unicode.IsPunct(rune(c)):
			classes[c] = keyByteDelimits
		}
	}
	return classes
}()

// GetAssetTypes returns a list of stored asset types
func (p *PairsManager) GetAssetTypes(enabled bool) asset.Items {
	p.mutex.RLock()
	defer p.mutex.RUnlock()
	assetTypes := make(asset.Items, 0, len(p.Pairs))
	for k, ps := range p.Pairs {
		if enabled && !ps.AssetEnabled {
			continue
		}
		assetTypes = append(assetTypes, k)
	}
	return assetTypes
}

// Get gets the currency pair config based on the asset type
func (p *PairsManager) Get(a asset.Item) (*PairStore, error) {
	if !a.IsValid() {
		return nil, fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}

	p.mutex.RLock()
	defer p.mutex.RUnlock()
	c, ok := p.Pairs[a]
	if !ok {
		return nil, fmt.Errorf("cannot get pair store, %v %w", a, asset.ErrNotSupported)
	}
	return c.clone(), nil
}

// Match returns a currency pair based on the supplied symbol and asset type
func (p *PairsManager) Match(symbol string, a asset.Item) (Pair, error) {
	return p.matchSymbol(symbol, a, false)
}

// MatchDelimited returns a currency pair based on the supplied symbol and asset type, ignoring the symbol's first
// punctuation character, which separates its base and quote currencies
func (p *PairsManager) MatchDelimited(symbol string, a asset.Item) (Pair, error) {
	return p.matchSymbol(symbol, a, true)
}

func (p *PairsManager) matchSymbol(symbol string, a asset.Item, hasDelimiter bool) (Pair, error) {
	if symbol == "" {
		return EMPTYPAIR, ErrSymbolStringEmpty
	}
	p.mutex.RLock()
	defer p.mutex.RUnlock()
	symbols, indexed := p.matcher[a]
	if !indexed {
		var err error
		if symbols, err = p.indexForMatch(a); err != nil {
			return EMPTYPAIR, err
		}
	}
	mask := keyByteChanges
	if hasDelimiter {
		mask |= keyByteDelimits
	}
	for i := range len(symbol) {
		if keyBytes[symbol[i]]&mask != 0 {
			return matchKey(symbols, symbol, i, a, hasDelimiter)
		}
	}
	if pair, ok := symbols[symbol]; ok {
		return *pair, nil
	}
	return EMPTYPAIR, fmt.Errorf("%w for %v %v", ErrPairNotFound, symbol, a)
}

// indexForMatch returns an asset's match index, indexing its pairs first if no match has. The caller holds the read
// lock, which is released while indexing. Kept out of matchSymbol, where this loop slows every match
func (p *PairsManager) indexForMatch(a asset.Item) (map[string]*Pair, error) {
	for {
		if p.matcher == nil {
			return nil, errPairMatcherIsNil
		}
		if p.Pairs[a] == nil {
			return nil, nil // Nothing to index, so the symbol is not found
		}
		p.mutex.RUnlock()
		p.indexOnFirstMatch(a)
		p.mutex.RLock()
		if symbols, indexed := p.matcher[a]; indexed {
			return symbols, nil
		}
	}
}

// indexOnFirstMatch indexes an asset's pairs unless another match has done so; pairs are indexed when first matched
// rather than whenever they are stored, since most stored pairs, including every pair the config keeps, are never matched
func (p *PairsManager) indexOnFirstMatch(a asset.Item) {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	if _, indexed := p.matcher[a]; !indexed && p.matcher != nil && p.Pairs[a] != nil {
		p.indexAsset(a)
	}
}

// matchKey matches a symbol whose bytes from i on need lower casing or its delimiter dropping. It builds an ASCII
// symbol's key on the stack when the key fits in 64 bytes, since a map lookup by string(key) does not allocate
func matchKey(symbols map[string]*Pair, symbol string, i int, a asset.Item, hasDelimiter bool) (Pair, error) {
	var buf [64]byte
	key := append(buf[:0], symbol[:i]...)
	for skipDelimiter := hasDelimiter; i < len(symbol); i++ {
		c := symbol[i]
		switch keyBytes[c] {
		case keyByteChanges:
			if c >= utf8.RuneSelf {
				lower := strings.ToLower(withoutDelimiter(symbol, hasDelimiter))
				if pair, ok := symbols[lower]; ok {
					return *pair, nil
				}
				return EMPTYPAIR, fmt.Errorf("%w for %v %v", ErrPairNotFound, lower, a)
			}
			c += 'a' - 'A'
		case keyByteDelimits:
			if skipDelimiter {
				skipDelimiter = false
				continue
			}
		}
		key = append(key, c)
	}
	if pair, ok := symbols[string(key)]; ok {
		return *pair, nil
	}
	return EMPTYPAIR, fmt.Errorf("%w for %v %v", ErrPairNotFound, string(key), a)
}

// withoutDelimiter returns symbol without its first punctuation character if hasDelimiter is true
func withoutDelimiter(symbol string, hasDelimiter bool) string {
	if hasDelimiter {
		for x := range symbol {
			if unicode.IsPunct(rune(symbol[x])) {
				return symbol[:x] + symbol[x+1:]
			}
		}
	}
	return symbol
}

// Store stores a new currency pair config based on its asset type
func (p *PairsManager) Store(a asset.Item, ps *PairStore) error {
	if !a.IsValid() {
		return fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}
	if ps == nil {
		return errPairStoreIsNil
	}
	p.mutex.Lock()
	defer p.mutex.Unlock()
	if p.Pairs == nil {
		p.Pairs = FullStore{}
	}
	p.Pairs[a] = ps.clone()
	p.clearIndex(a)
	return nil
}

// Delete deletes a map entry based on the supplied asset type
func (p *PairsManager) Delete(a asset.Item) {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	delete(p.matcher, a)
	delete(p.Pairs, a)
}

// GetPairs gets a list of stored pairs based on the asset type and whether
// they're enabled or not
func (p *PairsManager) GetPairs(a asset.Item, enabled bool) (Pairs, error) {
	if !a.IsValid() {
		return nil, fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}

	p.mutex.RLock()
	defer p.mutex.RUnlock()
	pairStore, ok := p.Pairs[a]
	if !ok {
		return nil, nil
	}

	if !enabled {
		return slices.Clone(pairStore.Available), nil
	}

	lenCheck := len(pairStore.Enabled)
	if lenCheck == 0 {
		return nil, nil
	}

	// NOTE: enabledPairs is declared before the next check for comparison
	// reasons within exchange update pairs functionality.
	enabledPairs := slices.Clone(pairStore.Enabled)

	err := pairStore.Available.ContainsAll(pairStore.Enabled, true)
	if err != nil {
		err = fmt.Errorf("%w of asset type %s", err, a)
	}
	return enabledPairs, err
}

// StoreFormat stores a new format for request or config format.
func (p *PairsManager) StoreFormat(a asset.Item, pFmt *PairFormat, config bool) error {
	if !a.IsValid() {
		return fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}
	if pFmt == nil {
		return ErrPairFormatIsNil
	}

	p.mutex.Lock()
	defer p.mutex.Unlock()

	if p.Pairs == nil {
		p.Pairs = make(map[asset.Item]*PairStore)
	}

	pairStore, ok := p.Pairs[a]
	if !ok {
		pairStore = new(PairStore)
		p.Pairs[a] = pairStore
	}

	if config {
		pairStore.ConfigFormat = pFmt.clone()
	} else {
		pairStore.RequestFormat = pFmt.clone()
	}
	return nil
}

// GetFormat returns the pair format in a concurrent safe manner
func (p *PairsManager) GetFormat(a asset.Item, request bool) (PairFormat, error) {
	p.mutex.RLock()
	defer p.mutex.RUnlock()

	var pFmt *PairFormat
	if p.UseGlobalFormat {
		if request {
			pFmt = p.RequestFormat
		} else {
			pFmt = p.ConfigFormat
		}
	} else {
		ps, err := p.getPairStoreRequiresLock(a)
		if err != nil {
			return EMPTYFORMAT, err
		}
		if request {
			pFmt = ps.RequestFormat
		} else {
			pFmt = ps.ConfigFormat
		}
	}
	if pFmt == nil {
		return EMPTYFORMAT, ErrPairFormatIsNil
	}
	return *pFmt, nil
}

// StorePairs stores a list of pairs for an asset type
// If enabled is true:
// * AssetEnabled is set true if the pair list is not empty
// * pairs replace the Enabled pairs without being added to the Available pairs, so GetPairs reports any enabled pair
// that is not available
// If enabled is false, pairs replace the Available pairs
func (p *PairsManager) StorePairs(a asset.Item, pairs Pairs, enabled bool) error {
	if !a.IsValid() {
		return fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}

	p.mutex.Lock()
	defer p.mutex.Unlock()

	if p.Pairs == nil {
		p.Pairs = make(map[asset.Item]*PairStore)
	}

	pairStore, ok := p.Pairs[a]
	if !ok {
		pairStore = new(PairStore)
		p.Pairs[a] = pairStore
	}

	if enabled {
		if len(pairs) != 0 {
			pairStore.AssetEnabled = true
		}
		pairStore.Enabled = slices.Clone(pairs)
	} else {
		pairStore.Available = slices.Clone(pairs)
		p.clearIndex(a)
	}

	return nil
}

// CopyAssetPairsFrom stores an asset's available and enabled pairs from src without changing its formats, and enables
// or disables the asset as src has it
func (p *PairsManager) CopyAssetPairsFrom(src *PairsManager, a asset.Item) error {
	if src == nil {
		return ErrPairManagerNotInitialised
	}
	ps, err := src.Get(a)
	if err != nil {
		return err
	}
	if ps == nil {
		return errPairStoreIsNil
	}
	// Storing enabled pairs enables their asset, as StorePairs does, which a config sharing this manager relies on
	enabled := ps.AssetEnabled || (p == src && len(ps.Enabled) != 0)
	p.mutex.Lock()
	defer p.mutex.Unlock()
	if p.Pairs == nil {
		p.Pairs = make(FullStore)
	}
	dst := p.Pairs[a]
	if dst == nil {
		dst = new(PairStore)
		p.Pairs[a] = dst
	}
	dst.Available, dst.Enabled, dst.AssetEnabled = ps.Available, ps.Enabled, enabled
	p.clearIndex(a)
	return nil
}

// EnsureOnePairEnabled not all assets have pairs, eg options
// search for an asset that does and enable one if none are enabled
// error if no currency pairs found for an entire exchange
// returns the asset and pair of a pair if it has been enabled
func (p *PairsManager) EnsureOnePairEnabled() (Pair, asset.Item, error) {
	if p == nil {
		return EMPTYPAIR, asset.Empty, common.ErrNilPointer
	}
	p.mutex.Lock()
	defer p.mutex.Unlock()
	for _, v := range p.Pairs {
		if !v.AssetEnabled || len(v.Available) == 0 {
			continue
		}
		if len(v.Enabled) > 0 {
			return EMPTYPAIR, asset.Empty, nil
		}
	}
	for k, v := range p.Pairs {
		if !v.AssetEnabled || len(v.Available) == 0 {
			continue
		}
		rp, err := v.Available.GetRandomPair()
		if err != nil {
			return EMPTYPAIR, asset.Empty, err
		}
		p.Pairs[k].Enabled = v.Enabled.Add(rp)
		return rp, k, nil
	}
	return EMPTYPAIR, asset.Empty, ErrCurrencyPairsEmpty
}

// DisablePair removes the pair from the enabled pairs list if found
func (p *PairsManager) DisablePair(a asset.Item, pair Pair) error {
	if !a.IsValid() {
		return fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}

	if pair.IsEmpty() {
		return ErrCurrencyPairEmpty
	}

	p.mutex.Lock()
	defer p.mutex.Unlock()

	pairStore, err := p.getPairStoreRequiresLock(a)
	if err != nil {
		return err
	}

	enabledLen := len(pairStore.Enabled)

	pairStore.Enabled = pairStore.Enabled.Remove(pair)

	if enabledLen == len(pairStore.Enabled) {
		return fmt.Errorf("%w %s", ErrPairNotFound, pair)
	}

	return nil
}

// EnablePair adds a pair to the list of enabled pairs if it exists in the list
// of available pairs and isn't already added
func (p *PairsManager) EnablePair(a asset.Item, pair Pair) error {
	if !a.IsValid() {
		return fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}

	if pair.IsEmpty() {
		return ErrCurrencyPairEmpty
	}

	p.mutex.Lock()
	defer p.mutex.Unlock()

	pairStore, err := p.getPairStoreRequiresLock(a)
	if err != nil {
		return err
	}

	if pairStore.Enabled.Contains(pair, true) {
		return fmt.Errorf("%s %w", pair, ErrPairAlreadyEnabled)
	}

	if !pairStore.Available.Contains(pair, true) {
		return fmt.Errorf("%s %w in the list of available pairs", pair, ErrPairNotFound)
	}
	pairStore.Enabled = pairStore.Enabled.Add(pair)
	return nil
}

// IsPairAvailable checks if a pair is available for a given asset type
func (p *PairsManager) IsPairAvailable(pair Pair, a asset.Item) (bool, error) {
	if !a.IsValid() {
		return false, fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}

	if pair.IsEmpty() {
		return false, ErrCurrencyPairEmpty
	}

	p.mutex.RLock()
	defer p.mutex.RUnlock()

	pairStore, err := p.getPairStoreRequiresLock(a)
	if err != nil {
		return false, err
	}
	return pairStore.AssetEnabled && pairStore.Available.Contains(pair, true), nil
}

// IsPairEnabled checks if a pair is enabled for an enabled asset type
func (p *PairsManager) IsPairEnabled(pair Pair, a asset.Item) (bool, error) {
	if !a.IsValid() {
		return false, fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}

	if pair.IsEmpty() {
		return false, ErrCurrencyPairEmpty
	}

	p.mutex.RLock()
	defer p.mutex.RUnlock()

	pairStore, err := p.getPairStoreRequiresLock(a)
	if err != nil {
		return false, err
	}
	return pairStore.AssetEnabled && p.enabledContains(a, pairStore.Enabled, pair), nil
}

// enabledLinearMax is the most enabled pairs that are compared in turn, rather than indexed
const enabledLinearMax = 20

// enabledIndex holds the currencies of an asset's enabled pairs, along with the list they came from. Changing the enabled
// pairs replaces that list, so an index of any other is out of date
type enabledIndex struct {
	pairs      Pairs
	currencies map[equalKey]struct{}
}

// enabledContains reports whether an asset's enabled pairs hold a pair. The caller holds the read lock
func (p *PairsManager) enabledContains(a asset.Item, enabled Pairs, pair Pair) bool {
	if len(enabled) <= enabledLinearMax {
		return enabled.Contains(pair, true)
	}
	stored, _ := p.enabledIndexes.Load(a)
	index, ok := stored.(*enabledIndex)
	if !ok || len(index.pairs) != len(enabled) || &index.pairs[0] != &enabled[0] {
		index = &enabledIndex{pairs: enabled, currencies: make(map[equalKey]struct{}, len(enabled))}
		for i := range enabled {
			index.currencies[equalKey{Base: enabled[i].Base.Item, Quote: enabled[i].Quote.Item}] = struct{}{}
		}
		p.enabledIndexes.Store(a, index)
	}
	_, ok = index.currencies[equalKey{Base: pair.Base.Item, Quote: pair.Quote.Item}]
	return ok
}

// IsAssetEnabled checks to see if an asset is enabled
func (p *PairsManager) IsAssetEnabled(a asset.Item) error {
	if !a.IsValid() {
		return fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}

	p.mutex.RLock()
	defer p.mutex.RUnlock()

	pairStore, err := p.getPairStoreRequiresLock(a)
	if err != nil {
		return err
	}

	if !pairStore.AssetEnabled {
		return fmt.Errorf("%s %w", a, asset.ErrNotEnabled)
	}
	return nil
}

// IsAssetSupported returns if the asset is supported by an exchange
// Does not imply that the Asset is enabled
func (p *PairsManager) IsAssetSupported(a asset.Item) bool {
	p.mutex.RLock()
	defer p.mutex.RUnlock()
	_, ok := p.Pairs[a]
	return ok
}

// SetAssetEnabled sets if an asset is enabled or disabled for first run
func (p *PairsManager) SetAssetEnabled(a asset.Item, enabled bool) error {
	if !a.IsValid() {
		return fmt.Errorf("%s %w", a, asset.ErrNotSupported)
	}

	p.mutex.Lock()
	defer p.mutex.Unlock()

	pairStore, err := p.getPairStoreRequiresLock(a)
	if err != nil {
		return err
	}

	pairStore.AssetEnabled = enabled

	return nil
}

// Load sets the pair manager from a seed without copying mutexes
func (p *PairsManager) Load(seed *PairsManager) {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	seed.mutex.RLock()
	defer seed.mutex.RUnlock()

	p.BypassConfigFormatUpgrades = seed.BypassConfigFormatUpgrades
	p.UseGlobalFormat = seed.UseGlobalFormat
	p.LastUpdated = seed.LastUpdated
	p.Pairs = seed.Pairs.clone()
	p.RequestFormat = seed.RequestFormat.clone()
	p.ConfigFormat = seed.ConfigFormat.clone()
	p.matcher = make(map[asset.Item]map[string]*Pair, len(p.Pairs))
}

// clearIndex drops an asset's index, so that its next match indexes its pairs again
// This method does not lock for concurrency
func (p *PairsManager) clearIndex(a asset.Item) {
	if p.matcher == nil {
		p.matcher = make(map[asset.Item]map[string]*Pair)
	}
	delete(p.matcher, a)
}

// indexAsset indexes an asset's Available pairs by their lower case symbols, leaving other assets' entries untouched
// This method does not lock for concurrency
func (p *PairsManager) indexAsset(a asset.Item) {
	fs := p.Pairs[a]
	if fs == nil {
		delete(p.matcher, a)
		return
	}
	symbols := make(map[string]*Pair, len(fs.Available))
	for i, pair := range fs.Available {
		symbols[pair.Base.Lower().String()+pair.Quote.Lower().String()] = &fs.Available[i]
	}
	p.matcher[a] = symbols
}

func (p *PairsManager) getPairStoreRequiresLock(a asset.Item) (*PairStore, error) {
	if p.Pairs == nil {
		return nil, fmt.Errorf("%w when requesting %v pairs", ErrPairManagerNotInitialised, a)
	}

	pairStore, ok := p.Pairs[a]
	if !ok {
		return nil, fmt.Errorf("%w %w %q", ErrAssetNotFound, asset.ErrNotSupported, a)
	}

	if pairStore == nil {
		return nil, errors.New("currency store is nil")
	}

	return pairStore, nil
}

// SetDelimitersFromConfig ensures that the pairs adhere to the configured delimiters
// Pairs.Unmarshal doesn't know what the delimiter is, so uses the first punctuation rune
func (p *PairsManager) SetDelimitersFromConfig() error {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	for a, s := range p.Pairs {
		cf := s.ConfigFormat
		if cf == nil {
			cf = p.ConfigFormat
		}
		if cf == nil {
			return errPairConfigFormatNil
		}
		// The configured delimiter can split a pair into other currencies, so its next match or check indexes it again
		delete(p.matcher, a)
		p.enabledIndexes.Delete(a)
		for i, pairs := range []Pairs{s.Enabled, s.Available} {
			for j := range pairs {
				if cf.Delimiter == "" || pairs[j].Delimiter == cf.Delimiter {
					continue
				}
				nP, err := NewPairDelimiter(pairs[j].String(), cf.Delimiter)
				if err != nil {
					return fmt.Errorf("%s.%s.%s: %w", a, []string{"enabled", "available"}[i], pairs[j], err)
				}
				pairs[j] = nP
			}
		}
	}
	return nil
}

// SortAvailablePairs sorts available pairs per asset to ensure deterministic output
func (p *PairsManager) SortAvailablePairs() {
	if p == nil {
		return
	}

	p.mutex.Lock()
	defer p.mutex.Unlock()

	cmp := func(a, b Pair) int {
		return strings.Compare(a.Lower().String(), b.Lower().String())
	}

	for a, pairStore := range p.Pairs {
		if pairStore == nil || len(pairStore.Available) < 2 {
			continue
		}
		if slices.IsSortedFunc(pairStore.Available, cmp) {
			continue
		}
		slices.SortFunc(pairStore.Available, cmp)
		p.clearIndex(a)
	}
}

type pairsManagerJSON PairsManager

// MarshalJSON returns a stable JSON snapshot of pair manager data under read lock.
func (p *PairsManager) MarshalJSON() ([]byte, error) {
	if p == nil {
		return []byte("null"), nil
	}

	p.mutex.RLock()
	defer p.mutex.RUnlock()
	return json.Marshal((*pairsManagerJSON)(p))
}

// UnmarshalJSON implements the unmarshal json interface so that the key can be
// correctly unmarshalled from a string into a uint.
func (fs *FullStore) UnmarshalJSON(d []byte) error {
	var temp map[string]*PairStore
	err := json.Unmarshal(d, &temp)
	if err != nil {
		return err
	}

	*fs = make(FullStore, len(temp))
	for key, val := range temp {
		ai, err := asset.New(key)
		if err != nil {
			return err
		}
		(*fs)[ai] = val
	}
	return nil
}

// MarshalJSON implements the marshal json interface so that the key can be
// correctly marshalled from a uint.
func (fs FullStore) MarshalJSON() ([]byte, error) {
	temp := make(map[string]*PairStore, len(fs))
	for key, val := range fs {
		temp[key.String()] = val
	}
	return json.Marshal(temp)
}

// clone returns a deep clone of the PairStore
func (ps *PairStore) clone() *PairStore {
	if ps == nil {
		return nil
	}

	return &PairStore{
		AssetEnabled:  ps.AssetEnabled,
		Enabled:       slices.Clone(ps.Enabled),
		Available:     slices.Clone(ps.Available),
		RequestFormat: ps.RequestFormat.clone(),
		ConfigFormat:  ps.ConfigFormat.clone(),
	}
}

func (fs FullStore) clone() FullStore {
	c := FullStore{}
	for a, pairStore := range fs {
		c[a] = pairStore.clone()
	}
	return c
}
