package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"github.com/urfave/cli/v2"
	"golang.org/x/text/width"
)

var orderbookCommonFlags = []cli.Flag{
	requiredExchangeFlag,
	requiredPairFlag,
	requiredAssetFlag,
}

var orderbookCommand = &cli.Command{
	Name:      "orderbook",
	Usage:     "orderbook system simulations and analytics command",
	ArgsUsage: commandArgsUsage,
	Subcommands: []*cli.Command{
		{
			Name:        "sell",
			Usage:       "simulates sell to derive orderbook liquidity impact information",
			ArgsUsage:   commandArgsUsage,
			Subcommands: []*cli.Command{nominal, impact, base, quoteRequired},
			Flags: []cli.Flag{&cli.BoolFlag{
				Name: "sell", Hidden: true, Value: true,
			}},
		},
		{
			Name:        "buy",
			Usage:       "simulates buy to derive orderbook liquidity impact information",
			ArgsUsage:   commandArgsUsage,
			Subcommands: []*cli.Command{nominal, impact, quote, baseRequired},
		},
		getOrderbookCommand,
		getOrderbooksCommand,
		getOrderbookStreamCommand,
		getExchangeOrderbookStreamCommand,
		whaleBombCommand,
	},
}

var nominal = &cli.Command{
	Name:   "nominal",
	Usage:  "simulates a buy or sell based off the percentage between the reference price and the average order cost",
	Action: getNominal,
	Flags: append(orderbookCommonFlags, &cli.Float64Flag{
		Name:  percentFlagName,
		Usage: percentUsage,
	}),
}

func getNominal(c *cli.Context) error {
	currencyPair := c.String(pairFlagName)

	if !validPair(currencyPair) {
		return errInvalidPair
	}

	assetType := strings.ToLower(c.String(assetFlagName))
	if !validAsset(assetType) {
		return errInvalidAsset
	}

	p, err := currency.NewPairDelimiter(currencyPair, pairDelimiter)
	if err != nil {
		return err
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetOrderbookAmountByNominal(c.Context,
		&gctrpc.GetOrderbookAmountByNominalRequest{
			Exchange: c.String(exchangeFlagName),
			Pair: &gctrpc.CurrencyPair{
				Base:  p.Base.String(),
				Quote: p.Quote.String(),
			},
			Asset:             assetType,
			Sell:              c.Bool("sell"),
			NominalPercentage: c.Float64(percentFlagName),
		})
	if err != nil {
		return err
	}

	return jsonOutput(result)
}

var impact = &cli.Command{
	Name:   "impact",
	Usage:  "simulates a buy or sell based off the reference price and the orderbook impact slippage",
	Action: getImpact,
	Flags: append(orderbookCommonFlags, &cli.Float64Flag{
		Name:     percentFlagName,
		Required: true,
		Usage:    percentUsage,
	}),
}

func getImpact(c *cli.Context) error {
	currencyPair := c.String(pairFlagName)

	if !validPair(currencyPair) {
		return errInvalidPair
	}

	assetType := strings.ToLower(c.String(assetFlagName))
	if !validAsset(assetType) {
		return errInvalidAsset
	}

	p, err := currency.NewPairDelimiter(currencyPair, pairDelimiter)
	if err != nil {
		return err
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetOrderbookAmountByImpact(c.Context,
		&gctrpc.GetOrderbookAmountByImpactRequest{
			Exchange: c.String(exchangeFlagName),
			Pair: &gctrpc.CurrencyPair{
				Base:  p.Base.String(),
				Quote: p.Quote.String(),
			},
			Asset:            assetType,
			Sell:             c.Bool("sell"),
			ImpactPercentage: c.Float64(percentFlagName),
		})
	if err != nil {
		return err
	}

	return jsonOutput(result)
}

var purchase = &cli.BoolFlag{
	Name:   "purchase",
	Hidden: true,
	Value:  true,
}

var quote = &cli.Command{
	Name:   "quote",
	Usage:  "simulates a buy using quotation amount",
	Action: getMovement,
	Flags: append(orderbookCommonFlags, &cli.Float64Flag{
		Name:     amountFlagName,
		Required: true,
		Usage:    "the amount of quotation currency lifting the asks",
	}),
}

var baseRequired = &cli.Command{
	Name:   "baserequired",
	Usage:  "simulates a buy with a required base amount to be purchased",
	Action: getMovement,
	Flags: append(orderbookCommonFlags, &cli.Float64Flag{
		Name:     amountFlagName,
		Required: true,
		Usage:    "the amount of base currency required to be purchased when lifting the asks",
	}, purchase),
}

var base = &cli.Command{
	Name:   "base",
	Usage:  "simulates a sell using base amount",
	Action: getMovement,
	Flags: append(orderbookCommonFlags, &cli.Float64Flag{
		Name:     amountFlagName,
		Required: true,
		Usage:    "the amount of base currency hitting the bids",
	}),
}

var quoteRequired = &cli.Command{
	Name:   "quoterequired",
	Usage:  "simulates a sell with a required quote amount to be purchased",
	Action: getMovement,
	Flags: append(orderbookCommonFlags, &cli.Float64Flag{
		Name:     amountFlagName,
		Required: true,
		Usage:    "the amount of quotation currency required to be purchased when hitting the bids",
	}, purchase),
}

func getMovement(c *cli.Context) error {
	currencyPair := c.String(pairFlagName)

	if !validPair(currencyPair) {
		return errInvalidPair
	}

	assetType := strings.ToLower(c.String(assetFlagName))
	if !validAsset(assetType) {
		return errInvalidAsset
	}

	p, err := currency.NewPairDelimiter(currencyPair, pairDelimiter)
	if err != nil {
		return err
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetOrderbookMovement(c.Context, &gctrpc.GetOrderbookMovementRequest{
		Exchange: c.String(exchangeFlagName),
		Pair: &gctrpc.CurrencyPair{
			Base:  p.Base.String(),
			Quote: p.Quote.String(),
		},
		Asset:    assetType,
		Sell:     c.Bool("sell"),
		Amount:   c.Float64(amountFlagName),
		Purchase: c.Bool("purchase"),
	})
	if err != nil {
		return err
	}

	return jsonOutput(result)
}

var getOrderbookCommand = &cli.Command{
	Name:   "getorderbook",
	Usage:  "gets the orderbook for a specific currency pair and exchange",
	Action: getOrderbook,
	Flags: append(orderbookCommonFlags,
		&cli.BoolFlag{
			Name:  exchangeStyleFlagName,
			Usage: exchangeStyleUsage,
		},
		&cli.UintFlag{
			Name:  depthLimitFlagName,
			Usage: "optional - limit how deep the book rendering is, max 100 - only works if exchangestyle is true",
		}),
}

func getOrderbook(c *cli.Context) error {
	exchangeName := c.String(exchangeFlagName)
	pair := c.String(pairFlagName)

	if !validPair(pair) {
		return errInvalidPair
	}

	assetType := c.String(assetFlagName)

	const depthCeiling = 100                                // The maximum the depth can be regardless of user entry
	depthLimit := int(orderbookDepthLimit(c, depthCeiling)) // Clamped to 100 before converting for slice-based rendering.

	assetType = strings.ToLower(assetType)
	if !validAsset(assetType) {
		return errInvalidAsset
	}

	p, err := currency.NewPairDelimiter(pair, pairDelimiter)
	if err != nil {
		return err
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetOrderbook(c.Context,
		&gctrpc.GetOrderbookRequest{
			Exchange: exchangeName,
			Pair: &gctrpc.CurrencyPair{
				Delimiter: p.Delimiter,
				Base:      p.Base.String(),
				Quote:     p.Quote.String(),
			},
			AssetType: assetType,
		},
	)
	if err != nil {
		return err
	}

	if c.Bool(exchangeStyleFlagName) {
		return renderOrderbookExchangeStyle(os.Stdout, result, exchangeName, assetType, depthLimit)
	}
	return jsonOutput(result)
}

var getOrderbooksCommand = &cli.Command{
	Name:   "getorderbooks",
	Usage:  "gets all orderbooks for all enabled exchanges and currency pairs",
	Action: getOrderbooks,
}

func getOrderbooks(c *cli.Context) error {
	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetOrderbooks(c.Context, &gctrpc.GetOrderbooksRequest{})
	if err != nil {
		return err
	}

	return jsonOutput(result)
}

var getOrderbookStreamCommand = &cli.Command{
	Name:   "getorderbookstream",
	Usage:  "gets the orderbook stream for a specific currency pair and exchange",
	Action: getOrderbookStream,
	Flags: append(orderbookCommonFlags,
		&cli.BoolFlag{
			Name:  exchangeStyleFlagName,
			Usage: exchangeStyleUsage,
		},
		&cli.UintFlag{
			Name:  depthLimitFlagName,
			Usage: "optional - limit how deep the book rendering is, max 50",
		}),
}

func getOrderbookStream(c *cli.Context) error {
	exchangeName := c.String(exchangeFlagName)
	pair := c.String(pairFlagName)

	if !validPair(pair) {
		return errInvalidPair
	}

	assetType := c.String(assetFlagName)

	const depthCeiling = 50                                 // The maximum the depth can be regardless of user entry
	depthLimit := int(orderbookDepthLimit(c, depthCeiling)) // Clamped to 50 before converting for slice-based rendering.

	assetType = strings.ToLower(assetType)

	if !validAsset(assetType) {
		return errInvalidAsset
	}

	p, err := currency.NewPairDelimiter(pair, pairDelimiter)
	if err != nil {
		return err
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetOrderbookStream(c.Context,
		&gctrpc.GetOrderbookStreamRequest{
			Exchange: exchangeName,
			Pair: &gctrpc.CurrencyPair{
				Base:      p.Base.String(),
				Quote:     p.Quote.String(),
				Delimiter: p.Delimiter,
			},
			AssetType: assetType,
		},
	)
	if err != nil {
		return err
	}

	for {
		resp, err := result.Recv()
		if err != nil {
			return err
		}

		if err := clearScreen(); err != nil {
			return err
		}

		if resp.Error != "" {
			fmt.Printf("%s\n", resp.Error)
			continue
		}

		if c.Bool(exchangeStyleFlagName) {
			err = renderOrderbookExchangeStyle(os.Stdout, resp, exchangeName, assetType, depthLimit)
		} else {
			err = renderOrderbookStream(os.Stdout, resp, exchangeName, depthLimit)
		}
		if err != nil {
			return err
		}
	}
}

func orderbookDepthLimit(c *cli.Context, ceiling uint) uint {
	if d := c.Uint(depthLimitFlagName); d > 0 && d < ceiling {
		return d
	}
	return ceiling
}

const (
	orderbookStackMaxLevels = 100
	orderbookStackMaxSmall  = 16
	orderbookHasDotFlag     = 1 << 14
	orderbookZeroBuf        = "0000000000000000000000000000000000000000000000000000000000000000"
	orderbookSpaceBuf       = "                                                                "
)

var orderbookFixedChar = func() [256]uint8 {
	var tbl [256]uint8
	for c := '0'; c <= '9'; c++ {
		tbl[c] = 1
	}
	tbl['-'] = 1
	tbl['+'] = 1
	tbl['.'] = 2
	return tbl
}()

// orderbookTextWidth measures terminal columns rather than bytes or runes.
// Exchange currency codes can contain wide glyphs and combining marks.
func orderbookTextWidth(text string) int {
	var columns int
	for i := range len(text) {
		if text[i] < 128 {
			columns++
			continue
		}
		return columns + orderbookTextWidthSlow(text[i:])
	}
	return columns
}

//go:noinline
func orderbookTextWidthSlow(text string) int {
	var columns int
	for _, char := range text {
		if char < 128 {
			columns++
			continue
		}
		if unicode.Is(unicode.M, char) || unicode.Is(unicode.Cf, char) {
			continue
		}
		switch width.LookupRune(char).Kind() {
		case width.EastAsianWide, width.EastAsianFullwidth:
			columns += 2
		default:
			columns++
		}
	}
	return columns
}

type orderbookDisplayLevel struct {
	price, amount string
}

// orderbookValueMeta is a pointer-free 8-byte descriptor for a formatted or proto-supplied level value.
// When n == 0, the value comes directly from the proto string field; otherwise it lives at arena[off:off+n].
type orderbookValueMeta struct {
	off      uint16
	n        uint16
	width    uint16
	decimals int16 // non-negative values store (places | orderbookHasDotFlag when '.')
}

type orderbookRowMeta struct {
	price, amount orderbookValueMeta
}

func appendOrderbookFloat(dst []byte, v float64) []byte {
	if v == 0 {
		if math.Signbit(v) {
			return append(dst, "-0"...)
		}
		return append(dst, '0')
	}
	if v > -1e15 && v < 1e15 {
		iv := int64(v)
		if float64(iv) == v {
			return strconv.AppendInt(dst, iv, 10)
		}
	}
	return strconv.AppendFloat(dst, v, 'f', -1, 64)
}

func inspectOrderbookValue(value string) (colWidth int, decimals int16) {
	if value == "" {
		return 0, -1
	}
	dot := -1
	for i := range len(value) {
		k := orderbookFixedChar[value[i]]
		if k == 0 {
			return inspectOrderbookValueSlow(value)
		}
		if k == 2 {
			dot = i
		}
	}
	if dot >= 0 {
		p16, ok := orderbookDecInt16(len(value) - dot - 1)
		if !ok {
			return inspectOrderbookValueSlow(value)
		}
		return len(value), p16 | orderbookHasDotFlag
	}
	return len(value), 0
}

//go:noinline
func inspectOrderbookValueSlow(value string) (colWidth int, decimals int16) {
	return orderbookTextWidth(value), -1
}

func orderbookUint16(v int) (uint16, bool) {
	if v < 0 || v > math.MaxUint16 {
		return 0, false
	}
	return uint16(v), true
}

func orderbookDecInt16(places int) (int16, bool) {
	if places < 0 || places > math.MaxInt16&^orderbookHasDotFlag {
		return 0, false
	}
	return int16(places), true
}

func appendOrderbookFloatMeta(arena []byte, v float64) (orderbookValueMeta, []byte, bool) {
	off := len(arena)
	if v == 0 {
		if math.Signbit(v) {
			arena = append(arena, "-0"...)
		} else {
			arena = append(arena, '0')
		}
		n := len(arena) - off
		off16, ok := orderbookUint16(off)
		n16, ok2 := orderbookUint16(n)
		if !ok || !ok2 {
			return orderbookValueMeta{}, arena, false
		}
		return orderbookValueMeta{off: off16, n: n16, width: n16}, arena, true
	}
	if v > -1e15 && v < 1e15 {
		iv := int64(v)
		if float64(iv) == v {
			arena = strconv.AppendInt(arena, iv, 10)
			n := len(arena) - off
			off16, ok := orderbookUint16(off)
			n16, ok2 := orderbookUint16(n)
			if !ok || !ok2 {
				return orderbookValueMeta{}, arena, false
			}
			return orderbookValueMeta{off: off16, n: n16, width: n16}, arena, true
		}
	}
	arena = strconv.AppendFloat(arena, v, 'f', -1, 64)
	n := len(arena) - off
	off16, ok := orderbookUint16(off)
	n16, ok2 := orderbookUint16(n)
	if !ok || !ok2 {
		return orderbookValueMeta{}, arena, false
	}
	dot := -1
	nonFixed := false
	for i := off; i < len(arena); i++ {
		k := orderbookFixedChar[arena[i]]
		if k == 1 {
			continue
		}
		if k == 2 {
			dot = i - off
			continue
		}
		nonFixed = true
		break
	}
	var dec int16
	if nonFixed {
		dec = -1
	} else if dot >= 0 {
		p16, ok3 := orderbookDecInt16(n - dot - 1)
		if !ok3 {
			return orderbookValueMeta{}, arena, false
		}
		dec = p16 | orderbookHasDotFlag
	}
	return orderbookValueMeta{
		off:      off16,
		n:        n16,
		width:    n16,
		decimals: dec,
	}, arena, true
}

type orderbookColumnStats struct {
	priceMaxWidth, amtMaxWidth int
	priceMaxDec, amtMaxDec     int
	priceNeedsPad, amtNeedsPad bool
}

func prepareOrderbookSide(
	items []*gctrpc.OrderbookItem,
	limit int,
	rows []orderbookRowMeta,
	arena []byte,
	stats *orderbookColumnStats,
) ([]byte, bool) {
	for i := range limit {
		item := items[i]
		if item.StrPrice != "" {
			w, dec := inspectOrderbookValue(item.StrPrice)
			w16, ok := orderbookUint16(w)
			if !ok {
				return arena, false
			}
			rows[i].price = orderbookValueMeta{width: w16, decimals: dec}
			stats.priceMaxWidth = max(stats.priceMaxWidth, w)
			if dec >= 0 {
				p := int(dec &^ orderbookHasDotFlag)
				if p > stats.priceMaxDec {
					if stats.priceMaxDec > 0 || p > 0 {
						stats.priceNeedsPad = true
					}
					stats.priceMaxDec = p
				} else if p < stats.priceMaxDec {
					stats.priceNeedsPad = true
				}
			}
		} else {
			meta, nextArena, ok := appendOrderbookFloatMeta(arena, item.Price)
			if !ok {
				return arena, false
			}
			arena = nextArena
			rows[i].price = meta
			stats.priceMaxWidth = max(stats.priceMaxWidth, int(meta.width))
			if meta.decimals >= 0 {
				p := int(meta.decimals &^ orderbookHasDotFlag)
				if p > stats.priceMaxDec {
					if stats.priceMaxDec > 0 || p > 0 {
						stats.priceNeedsPad = true
					}
					stats.priceMaxDec = p
				} else if p < stats.priceMaxDec {
					stats.priceNeedsPad = true
				}
			}
		}
		if item.StrAmount != "" {
			w, dec := inspectOrderbookValue(item.StrAmount)
			w16, ok := orderbookUint16(w)
			if !ok {
				return arena, false
			}
			rows[i].amount = orderbookValueMeta{width: w16, decimals: dec}
			stats.amtMaxWidth = max(stats.amtMaxWidth, w)
			if dec >= 0 {
				p := int(dec &^ orderbookHasDotFlag)
				if p > stats.amtMaxDec {
					if stats.amtMaxDec > 0 || p > 0 {
						stats.amtNeedsPad = true
					}
					stats.amtMaxDec = p
				} else if p < stats.amtMaxDec {
					stats.amtNeedsPad = true
				}
			}
		} else {
			meta, nextArena, ok := appendOrderbookFloatMeta(arena, item.Amount)
			if !ok {
				return arena, false
			}
			arena = nextArena
			rows[i].amount = meta
			stats.amtMaxWidth = max(stats.amtMaxWidth, int(meta.width))
			if meta.decimals >= 0 {
				p := int(meta.decimals &^ orderbookHasDotFlag)
				if p > stats.amtMaxDec {
					if stats.amtMaxDec > 0 || p > 0 {
						stats.amtNeedsPad = true
					}
					stats.amtMaxDec = p
				} else if p < stats.amtMaxDec {
					stats.amtNeedsPad = true
				}
			}
		}
	}
	return arena, true
}

func appendSpaces(dst []byte, count int) []byte {
	for count > 0 {
		n := min(count, len(orderbookSpaceBuf))
		dst = append(dst, orderbookSpaceBuf[:n]...)
		count -= n
	}
	return dst
}

func appendZeros(dst []byte, count int) []byte {
	for count > 0 {
		n := min(count, len(orderbookZeroBuf))
		dst = append(dst, orderbookZeroBuf[:n]...)
		count -= n
	}
	return dst
}

func appendUpperASCII(dst []byte, s string) []byte {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return append(dst, strings.ToUpper(s)...)
		}
	}
	for i := range len(s) {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		dst = append(dst, c)
	}
	return dst
}

func orderbookUpperWidth(s string) int {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return orderbookTextWidth(strings.ToUpper(s))
		}
	}
	return len(s)
}

func orderbookPaddedExtra(dec int16, precision int) int {
	if dec < 0 {
		return 0
	}
	places := int(dec &^ orderbookHasDotFlag)
	if places >= precision {
		return 0
	}
	if dec&orderbookHasDotFlag == 0 {
		return 1 + (precision - places)
	}
	return precision - places
}

//go:noinline
func appendOrderbookDecimalPadSlow(dst []byte, dec int16, precision int) []byte {
	places := int(dec &^ orderbookHasDotFlag)
	if dec&orderbookHasDotFlag == 0 {
		dst = append(dst, '.')
	}
	return appendZeros(dst, precision-places)
}

func appendOrderbookPaddedValue(
	dst []byte,
	raw string,
	meta orderbookValueMeta,
	arena []byte,
	colWidth, precision int,
) []byte {
	dec := meta.decimals
	extra := 0
	if dec >= 0 {
		if places := int(dec &^ orderbookHasDotFlag); places < precision {
			extra = precision - places
			if dec&orderbookHasDotFlag == 0 {
				extra++
			}
		}
	}
	if pad := colWidth - (int(meta.width) + extra); pad > 0 {
		dst = appendSpaces(dst, pad)
	}
	if meta.n != 0 {
		off := int(meta.off)
		dst = append(dst, arena[off:off+int(meta.n)]...)
	} else if raw != "" {
		dst = append(dst, raw...)
	}
	if extra > 0 {
		dst = appendOrderbookDecimalPadSlow(dst, dec, precision)
	}
	return dst
}

func exactOrderbookPaddedExtraBytes(
	metas []orderbookRowMeta,
	colPriceW, colAmtW int,
	stats orderbookColumnStats,
) int {
	if !stats.priceNeedsPad && !stats.amtNeedsPad {
		return 0
	}
	extra := 0
	for i := range metas {
		if stats.priceNeedsPad {
			if pw := int(metas[i].price.width) + orderbookPaddedExtra(metas[i].price.decimals, stats.priceMaxDec); pw > colPriceW {
				extra += pw - colPriceW
			}
		}
		if stats.amtNeedsPad {
			if aw := int(metas[i].amount.width) + orderbookPaddedExtra(metas[i].amount.decimals, stats.amtMaxDec); aw > colAmtW {
				extra += aw - colAmtW
			}
		}
	}
	return extra
}

func orderbookDisplayLevels(items []*gctrpc.OrderbookItem, depthLimit int) []orderbookDisplayLevel {
	levels := make([]orderbookDisplayLevel, min(len(items), max(0, depthLimit)))
	var scratch [32]byte
	for i := range levels {
		if items[i].StrPrice != "" {
			levels[i].price = items[i].StrPrice
		} else {
			levels[i].price = string(appendOrderbookFloat(scratch[:0], items[i].Price))
		}
		if items[i].StrAmount != "" {
			levels[i].amount = items[i].StrAmount
		} else {
			levels[i].amount = string(appendOrderbookFloat(scratch[:0], items[i].Amount))
		}
	}
	return levels
}

func orderbookColumnWidths(bids, asks []orderbookDisplayLevel, priceHeader, amountHeader string) (priceWidth, amountWidth int) {
	priceWidth, amountWidth = orderbookTextWidth(priceHeader), orderbookTextWidth(amountHeader)
	for _, side := range [][]orderbookDisplayLevel{bids, asks} {
		for _, level := range side {
			priceWidth = max(priceWidth, orderbookTextWidth(level.price))
			amountWidth = max(amountWidth, orderbookTextWidth(level.amount))
		}
	}
	return priceWidth, amountWidth
}

func orderbookDecimalPlaces(value string) int {
	_, dec := inspectOrderbookValue(value)
	if dec < 0 {
		return -1
	}
	return int(dec &^ orderbookHasDotFlag)
}

func padOrderbookDecimals(value string, precision int) string {
	places := orderbookDecimalPlaces(value)
	// Preserve missing values and non-fixed-point representations rather than
	// appending zeros that would change their meaning.
	if places < 0 || places >= precision {
		return value
	}
	var b strings.Builder
	zeros := precision - places
	if strings.IndexByte(value, '.') < 0 {
		b.Grow(len(value) + 1 + zeros)
		b.WriteString(value)
		b.WriteByte('.')
	} else {
		b.Grow(len(value) + zeros)
		b.WriteString(value)
	}
	for range zeros {
		b.WriteByte('0')
	}
	return b.String()
}

func normaliseOrderbookPrecision(bids, asks []orderbookDisplayLevel) {
	var pricePrecision, amountPrecision int
	for _, side := range [][]orderbookDisplayLevel{bids, asks} {
		for _, level := range side {
			pricePrecision = max(pricePrecision, orderbookDecimalPlaces(level.price))
			amountPrecision = max(amountPrecision, orderbookDecimalPlaces(level.amount))
		}
	}
	for _, side := range [][]orderbookDisplayLevel{bids, asks} {
		for i := range side {
			side[i].price = padOrderbookDecimals(side[i].price, pricePrecision)
			side[i].amount = padOrderbookDecimals(side[i].amount, amountPrecision)
		}
	}
}

func appendOrderbookColumns(dst []byte, level orderbookDisplayLevel, priceWidth, amountWidth int) []byte {
	if pad := priceWidth - orderbookTextWidth(level.price); pad > 0 {
		dst = appendSpaces(dst, pad)
	}
	dst = append(dst, level.price...)
	dst = append(dst, ' ', ' ')
	if pad := amountWidth - orderbookTextWidth(level.amount); pad > 0 {
		dst = appendSpaces(dst, pad)
	}
	return append(dst, level.amount...)
}

func writeOrderbookFrameBytes(w io.Writer, frame []byte) error {
	n, err := w.Write(frame)
	if err != nil {
		return err
	}
	if n != len(frame) {
		return io.ErrShortWrite
	}
	return nil
}

func renderOrderbookStreamFallback(w io.Writer, resp *gctrpc.OrderbookResponse, exchangeName string, depthLimit int) error {
	bids, asks := orderbookDisplayLevels(resp.Bids, depthLimit), orderbookDisplayLevels(resp.Asks, depthLimit)
	normaliseOrderbookPrecision(bids, asks)
	priceHeader, amountHeader := "Price("+strings.ToUpper(resp.Pair.Quote)+")", "Amount("+strings.ToUpper(resp.Pair.Base)+")"
	priceWidth, amountWidth := orderbookColumnWidths(bids, asks, priceHeader, amountHeader)
	frame := make([]byte, 0, 256+(2*(priceWidth+amountWidth+4)+7)*max(len(bids), len(asks)))
	frame = append(frame, "Orderbook stream for "...)
	frame = append(frame, exchangeName...)
	frame = append(frame, ' ')
	frame = appendUpperASCII(frame, resp.Pair.Base)
	frame = append(frame, '-')
	frame = appendUpperASCII(frame, resp.Pair.Quote)
	frame = append(frame, ":\n\n"...)
	frame = append(frame, "Bids"...)
	frame = appendSpaces(frame, max(0, priceWidth+amountWidth-2))
	frame = append(frame, " | Asks\n"...)
	headings := orderbookDisplayLevel{price: priceHeader, amount: amountHeader}
	frame = appendOrderbookColumns(frame, headings, priceWidth, amountWidth)
	frame = append(frame, " | "...)
	frame = appendOrderbookColumns(frame, headings, priceWidth, amountWidth)
	frame = append(frame, '\n')
	for i := range max(len(bids), len(asks)) {
		var bid, ask orderbookDisplayLevel
		if i < len(bids) {
			bid = bids[i]
		}
		if i < len(asks) {
			ask = asks[i]
		}
		frame = appendOrderbookColumns(frame, bid, priceWidth, amountWidth)
		frame = append(frame, " | "...)
		frame = appendOrderbookColumns(frame, ask, priceWidth, amountWidth)
		frame = append(frame, '\n')
	}
	return writeOrderbookFrameBytes(w, frame)
}

// renderOrderbookStreamWithArena renders the side-by-side stream layout using caller-provided scratch buffers.
func renderOrderbookStreamWithArena(
	w io.Writer,
	resp *gctrpc.OrderbookResponse,
	exchangeName string,
	bidCount, askCount int,
	bidsRows, asksRows []orderbookRowMeta,
	arena []byte,
	stats orderbookColumnStats,
) error {
	quoteHeaderW := 7 + orderbookUpperWidth(resp.Pair.Quote)
	baseHeaderW := 8 + orderbookUpperWidth(resp.Pair.Base)
	priceWidth := max(quoteHeaderW, stats.priceMaxWidth)
	amountWidth := max(baseHeaderW, stats.amtMaxWidth)

	rows := max(bidCount, askCount)
	// Compute the exact output byte length (plus any rare non-ASCII upper-case expansion)
	// so one allocation holds the full frame with no growth and minimal wasted capacity.
	frameCap := 64 + len(exchangeName) + 4*(len(resp.Pair.Base)+len(resp.Pair.Quote)) +
		(priceWidth + amountWidth + 7) + 2*(priceWidth+amountWidth+2) + 1 +
		rows*(2*(priceWidth+amountWidth+2)+4) +
		exactOrderbookPaddedExtraBytes(bidsRows, priceWidth, amountWidth, stats) +
		exactOrderbookPaddedExtraBytes(asksRows, priceWidth, amountWidth, stats)
	frame := make([]byte, 0, frameCap)

	frame = append(frame, "Orderbook stream for "...)
	frame = append(frame, exchangeName...)
	frame = append(frame, ' ')
	frame = appendUpperASCII(frame, resp.Pair.Base)
	frame = append(frame, '-')
	frame = appendUpperASCII(frame, resp.Pair.Quote)
	frame = append(frame, ":\n\n"...)

	frame = append(frame, "Bids"...)
	frame = appendSpaces(frame, max(0, priceWidth+amountWidth-2))
	frame = append(frame, " | Asks\n"...)

	priceHeadPad := priceWidth - quoteHeaderW
	amtHeadPad := amountWidth - baseHeaderW
	for side := range 2 {
		if side == 1 {
			frame = append(frame, " | "...)
		}
		frame = appendSpaces(frame, priceHeadPad)
		frame = append(frame, "Price("...)
		frame = appendUpperASCII(frame, resp.Pair.Quote)
		frame = append(frame, ")  "...)
		frame = appendSpaces(frame, amtHeadPad)
		frame = append(frame, "Amount("...)
		frame = appendUpperASCII(frame, resp.Pair.Base)
		frame = append(frame, ')')
	}
	frame = append(frame, '\n')

	blankWidth := priceWidth + 2 + amountWidth
	for i := range rows {
		if i < bidCount {
			frame = appendOrderbookPaddedValue(frame, resp.Bids[i].StrPrice, bidsRows[i].price, arena, priceWidth, stats.priceMaxDec)
			frame = append(frame, ' ', ' ')
			frame = appendOrderbookPaddedValue(frame, resp.Bids[i].StrAmount, bidsRows[i].amount, arena, amountWidth, stats.amtMaxDec)
		} else {
			frame = appendSpaces(frame, blankWidth)
		}
		frame = append(frame, ' ', '|', ' ')
		if i < askCount {
			frame = appendOrderbookPaddedValue(frame, resp.Asks[i].StrPrice, asksRows[i].price, arena, priceWidth, stats.priceMaxDec)
			frame = append(frame, ' ', ' ')
			frame = appendOrderbookPaddedValue(frame, resp.Asks[i].StrAmount, asksRows[i].amount, arena, amountWidth, stats.amtMaxDec)
		} else {
			frame = appendSpaces(frame, blankWidth)
		}
		frame = append(frame, '\n')
	}
	return writeOrderbookFrameBytes(w, frame)
}

func renderOrderbookStream(w io.Writer, resp *gctrpc.OrderbookResponse, exchangeName string, depthLimit int) error {
	if depthLimit <= 0 {
		return renderOrderbookStreamFallback(w, resp, exchangeName, 0)
	}
	bidCount := min(len(resp.Bids), depthLimit)
	askCount := min(len(resp.Asks), depthLimit)
	if bidCount > orderbookStackMaxLevels || askCount > orderbookStackMaxLevels {
		return renderOrderbookStreamFallback(w, resp, exchangeName, depthLimit)
	}

	var stats orderbookColumnStats
	if bidCount <= orderbookStackMaxSmall && askCount <= orderbookStackMaxSmall {
		var rowsBuf [orderbookStackMaxSmall * 2]orderbookRowMeta
		var arenaBuf [512]byte
		arena, ok := prepareOrderbookSide(resp.Bids, bidCount, rowsBuf[:bidCount], arenaBuf[:0], &stats)
		if ok {
			arena, ok = prepareOrderbookSide(resp.Asks, askCount, rowsBuf[orderbookStackMaxSmall:orderbookStackMaxSmall+askCount], arena, &stats)
		}
		if !ok {
			return renderOrderbookStreamFallback(w, resp, exchangeName, depthLimit)
		}
		return renderOrderbookStreamWithArena(w, resp, exchangeName, bidCount, askCount, rowsBuf[:bidCount], rowsBuf[orderbookStackMaxSmall:orderbookStackMaxSmall+askCount], arena, stats)
	}

	var rowsBuf [orderbookStackMaxLevels * 2]orderbookRowMeta
	var arenaBuf [2560]byte
	arena, ok := prepareOrderbookSide(resp.Bids, bidCount, rowsBuf[:bidCount], arenaBuf[:0], &stats)
	if ok {
		arena, ok = prepareOrderbookSide(resp.Asks, askCount, rowsBuf[orderbookStackMaxLevels:orderbookStackMaxLevels+askCount], arena, &stats)
	}
	if !ok {
		return renderOrderbookStreamFallback(w, resp, exchangeName, depthLimit)
	}
	return renderOrderbookStreamWithArena(w, resp, exchangeName, bidCount, askCount, rowsBuf[:bidCount], rowsBuf[orderbookStackMaxLevels:orderbookStackMaxLevels+askCount], arena, stats)
}

func renderOrderbookExchangeStyleFallback(w io.Writer, resp *gctrpc.OrderbookResponse, exchangeName, assetType string, depthLimit int) error {
	bids, asks := orderbookDisplayLevels(resp.Bids, depthLimit), orderbookDisplayLevels(resp.Asks, depthLimit)
	normaliseOrderbookPrecision(bids, asks)
	upperBase, upperQuote := strings.ToUpper(resp.Pair.Base), strings.ToUpper(resp.Pair.Quote)
	priceHeader, amountHeader := "Price("+upperQuote+")", "Amount("+upperBase+")"
	priceWidth, amountWidth := orderbookColumnWidths(bids, asks, priceHeader, amountHeader)
	frame := make([]byte, 0, 256+(len(redText)+priceWidth+amountWidth+4)*(len(bids)+len(asks)))
	frame = append(frame, whiteText...)
	frame = append(frame, "Orderbook stream for "...)
	frame = appendUpperASCII(frame, exchangeName)
	frame = append(frame, ' ')
	frame = append(frame, assetType...)
	frame = append(frame, ' ')
	frame = appendUpperASCII(frame, resp.Pair.Base)
	frame = append(frame, '-')
	frame = appendUpperASCII(frame, resp.Pair.Quote)
	if resp.LastUpdated != nil {
		var tsBuf [40]byte
		frame = append(frame, " - Last updated "...)
		frame = append(frame, resp.LastUpdated.AsTime().AppendFormat(tsBuf[:0], common.SimpleTimeFormatWithTimezone)...)
	}
	frame = append(frame, '\n')
	frame = append(frame, grayText...)
	frame = appendOrderbookColumns(frame, orderbookDisplayLevel{price: priceHeader, amount: amountHeader}, priceWidth, amountWidth)
	frame = append(frame, '\n')
	for i := len(asks); i > 0; i-- {
		frame = append(frame, redText...)
		frame = appendOrderbookColumns(frame, asks[i-1], priceWidth, amountWidth)
		frame = append(frame, '\n')
	}
	frame = append(frame, '\n')
	for _, bid := range bids {
		frame = append(frame, greenText...)
		frame = appendOrderbookColumns(frame, bid, priceWidth, amountWidth)
		frame = append(frame, '\n')
	}
	frame = append(frame, defaultText...)
	frame = append(frame, '\n')
	return writeOrderbookFrameBytes(w, frame)
}

func renderOrderbookExchangeStyleWithArena(
	w io.Writer,
	resp *gctrpc.OrderbookResponse,
	exchangeName, assetType string,
	bidCount, askCount int,
	bidsRows, asksRows []orderbookRowMeta,
	arena []byte,
	stats orderbookColumnStats,
) error {
	quoteHeaderW := 7 + orderbookUpperWidth(resp.Pair.Quote)
	baseHeaderW := 8 + orderbookUpperWidth(resp.Pair.Base)
	priceWidth := max(quoteHeaderW, stats.priceMaxWidth)
	amountWidth := max(baseHeaderW, stats.amtMaxWidth)

	totalLevels := bidCount + askCount
	frameCap := 192 + len(exchangeName) + len(assetType) + 3*(len(resp.Pair.Base)+len(resp.Pair.Quote)) +
		(priceWidth + amountWidth + len(grayText) + 4) +
		totalLevels*(priceWidth+amountWidth+len(redText)+4) +
		exactOrderbookPaddedExtraBytes(bidsRows, priceWidth, amountWidth, stats) +
		exactOrderbookPaddedExtraBytes(asksRows, priceWidth, amountWidth, stats) +
		len(defaultText) + 2
	frame := make([]byte, 0, frameCap)

	frame = append(frame, whiteText...)
	frame = append(frame, "Orderbook stream for "...)
	frame = appendUpperASCII(frame, exchangeName)
	frame = append(frame, ' ')
	frame = append(frame, assetType...)
	frame = append(frame, ' ')
	frame = appendUpperASCII(frame, resp.Pair.Base)
	frame = append(frame, '-')
	frame = appendUpperASCII(frame, resp.Pair.Quote)
	if resp.LastUpdated != nil {
		var tsBuf [40]byte
		frame = append(frame, " - Last updated "...)
		frame = append(frame, resp.LastUpdated.AsTime().AppendFormat(tsBuf[:0], common.SimpleTimeFormatWithTimezone)...)
	}
	frame = append(frame, '\n')

	frame = append(frame, grayText...)
	frame = appendSpaces(frame, priceWidth-quoteHeaderW)
	frame = append(frame, "Price("...)
	frame = appendUpperASCII(frame, resp.Pair.Quote)
	frame = append(frame, ")  "...)
	frame = appendSpaces(frame, amountWidth-baseHeaderW)
	frame = append(frame, "Amount("...)
	frame = appendUpperASCII(frame, resp.Pair.Base)
	frame = append(frame, ")\n"...)

	for i := askCount; i > 0; i-- {
		frame = append(frame, redText...)
		frame = appendOrderbookPaddedValue(frame, resp.Asks[i-1].StrPrice, asksRows[i-1].price, arena, priceWidth, stats.priceMaxDec)
		frame = append(frame, ' ', ' ')
		frame = appendOrderbookPaddedValue(frame, resp.Asks[i-1].StrAmount, asksRows[i-1].amount, arena, amountWidth, stats.amtMaxDec)
		frame = append(frame, '\n')
	}
	frame = append(frame, '\n')
	for i := range bidCount {
		frame = append(frame, greenText...)
		frame = appendOrderbookPaddedValue(frame, resp.Bids[i].StrPrice, bidsRows[i].price, arena, priceWidth, stats.priceMaxDec)
		frame = append(frame, ' ', ' ')
		frame = appendOrderbookPaddedValue(frame, resp.Bids[i].StrAmount, bidsRows[i].amount, arena, amountWidth, stats.amtMaxDec)
		frame = append(frame, '\n')
	}
	frame = append(frame, defaultText...)
	frame = append(frame, '\n')
	return writeOrderbookFrameBytes(w, frame)
}

func renderOrderbookExchangeStyle(w io.Writer, resp *gctrpc.OrderbookResponse, exchangeName, assetType string, depthLimit int) error {
	if depthLimit <= 0 {
		return renderOrderbookExchangeStyleFallback(w, resp, exchangeName, assetType, 0)
	}
	bidCount := min(len(resp.Bids), depthLimit)
	askCount := min(len(resp.Asks), depthLimit)
	if bidCount > orderbookStackMaxLevels || askCount > orderbookStackMaxLevels {
		return renderOrderbookExchangeStyleFallback(w, resp, exchangeName, assetType, depthLimit)
	}

	var stats orderbookColumnStats
	if bidCount <= orderbookStackMaxSmall && askCount <= orderbookStackMaxSmall {
		var rowsBuf [orderbookStackMaxSmall * 2]orderbookRowMeta
		var arenaBuf [512]byte
		arena, ok := prepareOrderbookSide(resp.Bids, bidCount, rowsBuf[:bidCount], arenaBuf[:0], &stats)
		if ok {
			arena, ok = prepareOrderbookSide(resp.Asks, askCount, rowsBuf[orderbookStackMaxSmall:orderbookStackMaxSmall+askCount], arena, &stats)
		}
		if !ok {
			return renderOrderbookExchangeStyleFallback(w, resp, exchangeName, assetType, depthLimit)
		}
		return renderOrderbookExchangeStyleWithArena(w, resp, exchangeName, assetType, bidCount, askCount, rowsBuf[:bidCount], rowsBuf[orderbookStackMaxSmall:orderbookStackMaxSmall+askCount], arena, stats)
	}

	var rowsBuf [orderbookStackMaxLevels * 2]orderbookRowMeta
	var arenaBuf [2560]byte
	arena, ok := prepareOrderbookSide(resp.Bids, bidCount, rowsBuf[:bidCount], arenaBuf[:0], &stats)
	if ok {
		arena, ok = prepareOrderbookSide(resp.Asks, askCount, rowsBuf[orderbookStackMaxLevels:orderbookStackMaxLevels+askCount], arena, &stats)
	}
	if !ok {
		return renderOrderbookExchangeStyleFallback(w, resp, exchangeName, assetType, depthLimit)
	}
	return renderOrderbookExchangeStyleWithArena(w, resp, exchangeName, assetType, bidCount, askCount, rowsBuf[:bidCount], rowsBuf[orderbookStackMaxLevels:orderbookStackMaxLevels+askCount], arena, stats)
}

func renderExchangeOrderbookStream(w io.Writer, resp *gctrpc.OrderbookResponse, exchangeName string) error {
	// Exchange stream errors carry no pair; the caller prints resp.Error.
	if resp.Pair == nil {
		return nil
	}
	var stackBuf [160]byte
	frame := stackBuf[:0]
	frame = append(frame, "Orderbook streamed for "...)
	frame = append(frame, exchangeName...)
	frame = append(frame, ' ')
	frame = appendUpperASCII(frame, resp.Pair.Base)
	frame = append(frame, '-')
	frame = appendUpperASCII(frame, resp.Pair.Quote)
	frame = append(frame, " at "...)
	var tsBuf [40]byte
	frame = append(frame, resp.LastUpdated.AsTime().AppendFormat(tsBuf[:0], common.SimpleTimeFormatWithTimezone)...)
	return writeOrderbookFrameBytes(w, frame)
}

var getExchangeOrderbookStreamCommand = &cli.Command{
	Name:   "getexchangeorderbookstream",
	Usage:  "gets a stream for all orderbooks associated with an exchange",
	Action: getExchangeOrderbookStream,
	Flags: []cli.Flag{
		requiredExchangeFlag,
	},
}

func getExchangeOrderbookStream(c *cli.Context) error {
	exchangeName := c.String(exchangeFlagName)

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.GetExchangeOrderbookStream(c.Context,
		&gctrpc.GetExchangeOrderbookStreamRequest{
			Exchange: exchangeName,
		})
	if err != nil {
		return err
	}

	for {
		resp, err := result.Recv()
		if err != nil {
			return err
		}

		if err := clearScreen(); err != nil {
			return err
		}

		if err := renderExchangeOrderbookStream(os.Stdout, resp, exchangeName); err != nil {
			return err
		}
		if resp.Error != "" {
			fmt.Printf("%s\n", resp.Error)
		}
	}
}

var whaleBombCommand = &cli.Command{
	Name:   "whalebomb",
	Usage:  "whale bomb finds the amount required to reach a price target",
	Action: whaleBomb,
	Flags: []cli.Flag{
		requiredExchangeFlag,
		requiredPairFlag,
		requiredSideFlag,
		requiredAssetFlag,
		&cli.Float64Flag{
			Name:  priceFlagName,
			Usage: "the price target",
		},
	},
}

func whaleBomb(c *cli.Context) error {
	currencyPair := c.String(pairFlagName)

	if !validPair(currencyPair) {
		return errInvalidPair
	}

	orderSide := c.String(sideFlagName)

	if orderSide == "" {
		return errors.New("order side must be set")
	}

	p, err := currency.NewPairDelimiter(currencyPair, pairDelimiter)
	if err != nil {
		return err
	}

	conn, cancel, err := setupClient(c)
	if err != nil {
		return err
	}
	defer closeConn(conn, cancel)

	client := gctrpc.NewGoCryptoTraderServiceClient(conn)
	result, err := client.WhaleBomb(c.Context, &gctrpc.WhaleBombRequest{
		Exchange: c.String(exchangeFlagName),
		Pair: &gctrpc.CurrencyPair{
			Delimiter: p.Delimiter,
			Base:      p.Base.String(),
			Quote:     p.Quote.String(),
		},
		Side:        orderSide,
		PriceTarget: c.Float64(priceFlagName),
		AssetType:   c.String(assetFlagName),
	})
	if err != nil {
		return err
	}

	return jsonOutput(result)
}
