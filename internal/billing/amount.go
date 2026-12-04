// Package billing implements exact decimal arithmetic for gateway billing.
// Monetary values never pass through float64.
package billing

import (
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
)

const (
	AmountScale      = 12
	InputScale       = 6
	RateScale        = 12
	maxIntegerDigits = 18
)

var (
	ErrInvalidDecimal = errors.New("billing: invalid decimal")
	decimalPattern    = regexp.MustCompile(`^(0|[1-9][0-9]*)(?:\.([0-9]+))?$`)
)

// ParseInput validates a recharge, adjustment, or subscription amount. Inputs
// may carry at most six fractional digits. The returned value is canonical but
// is not padded with trailing zeroes.
func ParseInput(value string, signed, allowZero bool) (string, error) {
	return parseBounded(value, InputScale, signed, allowZero)
}

// ParseRate validates a positive recharge conversion rate with at most twelve
// fractional digits.
func ParseRate(value string) (string, error) {
	return parseBounded(value, RateScale, false, false)
}

// ParseMultiplier validates a positive model multiplier without rounding.
func ParseMultiplier(value string) (string, error) {
	return parseBounded(value, AmountScale, false, false)
}

// ParsePositivePrice validates a per-million-token price like ParsePrice but
// rejects zero, for deployment inputs where a free model must be a deliberate
// built-in rule rather than an edit.
func ParsePositivePrice(value string) (string, error) {
	return parseBounded(value, AmountScale, false, false)
}

// ParsePrice validates a non-negative per-million-token price that can be
// stored exactly in a NUMERIC(30,12) snapshot column.
func ParsePrice(value string) (string, error) {
	return parseBounded(value, AmountScale, false, true)
}

func parseBounded(value string, scale int, signed, allowZero bool) (string, error) {
	if value == "" || strings.TrimSpace(value) != value {
		return "", ErrInvalidDecimal
	}
	negative := false
	unsigned := value
	if strings.HasPrefix(unsigned, "-") {
		if !signed {
			return "", ErrInvalidDecimal
		}
		negative = true
		unsigned = strings.TrimPrefix(unsigned, "-")
	} else if strings.HasPrefix(unsigned, "+") {
		if !signed {
			return "", ErrInvalidDecimal
		}
		unsigned = strings.TrimPrefix(unsigned, "+")
	}
	matches := decimalPattern.FindStringSubmatch(unsigned)
	if matches == nil || len(matches[1]) > maxIntegerDigits || len(matches[2]) > scale {
		return "", ErrInvalidDecimal
	}
	integer := strings.TrimLeft(matches[1], "0")
	if integer == "" {
		integer = "0"
	}
	fraction := strings.TrimRight(matches[2], "0")
	canonical := integer
	if fraction != "" {
		canonical += "." + fraction
	}
	if canonical == "0" {
		if !allowZero {
			return "", ErrInvalidDecimal
		}
		return canonical, nil
	}
	if negative {
		canonical = "-" + canonical
	}
	return canonical, nil
}

// ParseDiscountRatio validates a price discount ratio: greater than zero, at
// most one and with at most six fractional digits. The result is canonical, so
// "1.000000" and "1" compare equal.
func ParseDiscountRatio(value string) (string, error) {
	canonical, err := ParseInput(value, false, false)
	if err != nil {
		return "", err
	}
	ratio, _ := new(big.Rat).SetString(canonical)
	if ratio.Cmp(big.NewRat(1, 1)) > 0 {
		return "", ErrInvalidDecimal
	}
	return canonical, nil
}

// DiscountedPrice returns price*ratio rounded half away from zero to twelve
// decimal places. The price may carry the ledger's twelve fractional digits.
// A discount that rounds a positive price down to zero is rejected so that a
// plan can never be sold for nothing by accident.
func DiscountedPrice(price, ratio string) (string, error) {
	price, err := ParseRate(price)
	if err != nil {
		return "", fmt.Errorf("invalid price: %w", err)
	}
	ratio, err = ParseDiscountRatio(ratio)
	if err != nil {
		return "", fmt.Errorf("invalid discount ratio: %w", err)
	}
	p, _ := new(big.Rat).SetString(price)
	r, _ := new(big.Rat).SetString(ratio)
	result, err := RoundAmount(new(big.Rat).Mul(p, r))
	if err != nil {
		return "", err
	}
	if _, err := ParseRate(result); err != nil {
		return "", fmt.Errorf("discounted price rounds to zero: %w", ErrInvalidDecimal)
	}
	return result, nil
}

// MultiplyToAmount returns left*right rounded half away from zero to twelve
// decimal places. It is used for recharge conversion snapshots.
func MultiplyToAmount(left, right string) (string, error) {
	left, err := ParseInput(left, false, false)
	if err != nil {
		return "", fmt.Errorf("invalid amount: %w", err)
	}
	right, err = ParseRate(right)
	if err != nil {
		return "", fmt.Errorf("invalid rate: %w", err)
	}
	l, _ := new(big.Rat).SetString(left)
	r, _ := new(big.Rat).SetString(right)
	return RoundAmount(new(big.Rat).Mul(l, r))
}

// CalculateCost applies the requested-model price snapshot. Cached input is a
// subset of input, and reasoning tokens are already included in output.
func CalculateCost(inputTokens, cachedInputTokens, outputTokens int64, inputPrice, cachedPrice, outputPrice string) (string, error) {
	return CalculateCostWithMultiplier(inputTokens, cachedInputTokens, outputTokens, inputPrice, cachedPrice, outputPrice, "1")
}

// CalculateCostWithMultiplier multiplies the exact base cost before the sole
// rounding step. The input prices remain the configured base-price snapshot.
func CalculateCostWithMultiplier(inputTokens, cachedInputTokens, outputTokens int64, inputPrice, cachedPrice, outputPrice, multiplier string) (string, error) {
	total, err := CalculateCostExact(inputTokens, cachedInputTokens, outputTokens, inputPrice, cachedPrice, outputPrice, multiplier)
	if err != nil {
		return "", err
	}
	return RoundAmount(total)
}

// CalculateCostExact returns the model-priced cost before monetary rounding.
func CalculateCostExact(inputTokens, cachedInputTokens, outputTokens int64, inputPrice, cachedPrice, outputPrice, multiplier string) (*big.Rat, error) {
	if inputTokens < 0 || cachedInputTokens < 0 || outputTokens < 0 || cachedInputTokens > inputTokens {
		return nil, fmt.Errorf("invalid token counts: %w", ErrInvalidDecimal)
	}
	prices := make([]*big.Rat, 3)
	for index, value := range []string{inputPrice, cachedPrice, outputPrice} {
		canonical, err := ParsePrice(value)
		if err != nil {
			return nil, fmt.Errorf("invalid price: %w", err)
		}
		parsed, _ := new(big.Rat).SetString(canonical)
		prices[index] = parsed
	}
	uncached := inputTokens - cachedInputTokens
	total := new(big.Rat).Mul(big.NewRat(uncached, 1), prices[0])
	total.Add(total, new(big.Rat).Mul(big.NewRat(cachedInputTokens, 1), prices[1]))
	total.Add(total, new(big.Rat).Mul(big.NewRat(outputTokens, 1), prices[2]))
	total.Quo(total, big.NewRat(1_000_000, 1))
	return multiplyCost(total, multiplier)
}

// CalculateCostV2 applies the four-price official-token-equivalent snapshot.
// In separate mode cache writes are their own input category. In
// included_in_input mode cache-write metadata is retained for audit but is
// already covered by the ordinary non-cached input price.
func CalculateCostV2(
	inputTokens, cachedInputTokens, cacheWriteTokens, outputTokens int64,
	cacheWriteMode, inputPrice, cachedPrice, cacheWritePrice, outputPrice string,
) (string, error) {
	return CalculateCostV2WithMultiplier(inputTokens, cachedInputTokens, cacheWriteTokens, outputTokens,
		cacheWriteMode, inputPrice, cachedPrice, cacheWritePrice, outputPrice, "1")
}

// CalculateCostV2WithMultiplier applies the request multiplier to all token
// categories together, then rounds once to the ledger's twelve decimal places.
func CalculateCostV2WithMultiplier(
	inputTokens, cachedInputTokens, cacheWriteTokens, outputTokens int64,
	cacheWriteMode, inputPrice, cachedPrice, cacheWritePrice, outputPrice, multiplier string,
) (string, error) {
	total, err := CalculateCostV2Exact(inputTokens, cachedInputTokens, cacheWriteTokens, outputTokens,
		cacheWriteMode, inputPrice, cachedPrice, cacheWritePrice, outputPrice, multiplier)
	if err != nil {
		return "", err
	}
	return RoundAmount(total)
}

// CalculateCostV2Exact returns the model-priced cost before monetary rounding.
func CalculateCostV2Exact(
	inputTokens, cachedInputTokens, cacheWriteTokens, outputTokens int64,
	cacheWriteMode, inputPrice, cachedPrice, cacheWritePrice, outputPrice, multiplier string,
) (*big.Rat, error) {
	if inputTokens < 0 || cachedInputTokens < 0 || cacheWriteTokens < 0 || outputTokens < 0 ||
		cachedInputTokens > inputTokens {
		return nil, fmt.Errorf("invalid token counts: %w", ErrInvalidDecimal)
	}
	if cacheWriteMode != "separate" && cacheWriteMode != "included_in_input" {
		return nil, fmt.Errorf("invalid cache write mode: %w", ErrInvalidDecimal)
	}
	if cacheWriteMode == "separate" && cacheWriteTokens > inputTokens-cachedInputTokens {
		return nil, fmt.Errorf("invalid cache write token counts: %w", ErrInvalidDecimal)
	}
	values := []string{inputPrice, cachedPrice, cacheWritePrice, outputPrice}
	prices := make([]*big.Rat, len(values))
	for index, value := range values {
		canonical, err := ParsePrice(value)
		if err != nil {
			return nil, fmt.Errorf("invalid price: %w", err)
		}
		parsed, _ := new(big.Rat).SetString(canonical)
		prices[index] = parsed
	}
	ordinary := inputTokens - cachedInputTokens
	if cacheWriteMode == "separate" {
		ordinary -= cacheWriteTokens
	}
	total := new(big.Rat).Mul(big.NewRat(ordinary, 1), prices[0])
	total.Add(total, new(big.Rat).Mul(big.NewRat(cachedInputTokens, 1), prices[1]))
	if cacheWriteMode == "separate" {
		total.Add(total, new(big.Rat).Mul(big.NewRat(cacheWriteTokens, 1), prices[2]))
	}
	total.Add(total, new(big.Rat).Mul(big.NewRat(outputTokens, 1), prices[3]))
	total.Quo(total, big.NewRat(1_000_000, 1))
	return multiplyCost(total, multiplier)
}

func multiplyCost(total *big.Rat, multiplier string) (*big.Rat, error) {
	canonical, err := ParseMultiplier(multiplier)
	if err != nil {
		return nil, fmt.Errorf("invalid pricing multiplier: %w", err)
	}
	factor, _ := new(big.Rat).SetString(canonical)
	return total.Mul(total, factor), nil
}

// RoundAmount rounds a monetary amount to the ledger's twelve decimal places.
func RoundAmount(value *big.Rat) (string, error) {
	result := roundFixed(value, AmountScale)
	if _, err := parseBounded(result, AmountScale, true, true); err != nil {
		return "", fmt.Errorf("amount exceeds NUMERIC(30,12): %w", ErrInvalidDecimal)
	}
	return result, nil
}

func roundFixed(value *big.Rat, scale int) string {
	factor := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)
	scaledNumerator := new(big.Int).Mul(value.Num(), factor)
	quotient, remainder := new(big.Int), new(big.Int)
	quotient.QuoRem(scaledNumerator, value.Denom(), remainder)
	if remainder.Sign() != 0 {
		twiceRemainder := new(big.Int).Lsh(new(big.Int).Abs(remainder), 1)
		if twiceRemainder.Cmp(value.Denom()) >= 0 {
			if value.Sign() < 0 {
				quotient.Sub(quotient, big.NewInt(1))
			} else {
				quotient.Add(quotient, big.NewInt(1))
			}
		}
	}
	return scaledIntegerString(quotient, scale)
}

func scaledIntegerString(value *big.Int, scale int) string {
	negative := value.Sign() < 0
	digits := new(big.Int).Abs(value).String()
	if len(digits) <= scale {
		digits = strings.Repeat("0", scale-len(digits)+1) + digits
	}
	formatted := digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
	if negative && value.Sign() != 0 {
		formatted = "-" + formatted
	}
	return formatted
}

// CalculateCostV2TTLWithMultiplier prices cache creation by its observed TTL.
// inputTokens includes ordinary input, cache reads, and aggregate cache writes.
// Without a complete TTL breakdown the aggregate is charged at the higher
// captured write price; no synthetic TTL quantities are assigned.
func CalculateCostV2TTLWithMultiplier(
	inputTokens, cachedInputTokens, cacheWriteTokens, cacheWrite5mTokens, cacheWrite1hTokens, outputTokens int64,
	cacheWriteTTLPresent bool,
	inputPrice, cachedPrice, cacheWrite5mPrice, cacheWrite1hPrice, outputPrice, multiplier string,
) (string, error) {
	total, err := CalculateCostV2TTLExact(inputTokens, cachedInputTokens, cacheWriteTokens, cacheWrite5mTokens, cacheWrite1hTokens,
		outputTokens, cacheWriteTTLPresent, inputPrice, cachedPrice, cacheWrite5mPrice, cacheWrite1hPrice, outputPrice, multiplier)
	if err != nil {
		return "", err
	}
	return RoundAmount(total)
}

// CalculateCostV2TTLExact returns the model-priced cost before monetary rounding.
func CalculateCostV2TTLExact(
	inputTokens, cachedInputTokens, cacheWriteTokens, cacheWrite5mTokens, cacheWrite1hTokens, outputTokens int64,
	cacheWriteTTLPresent bool,
	inputPrice, cachedPrice, cacheWrite5mPrice, cacheWrite1hPrice, outputPrice, multiplier string,
) (*big.Rat, error) {
	if inputTokens < 0 || cachedInputTokens < 0 || cacheWriteTokens < 0 ||
		cacheWrite5mTokens < 0 || cacheWrite1hTokens < 0 || outputTokens < 0 ||
		cachedInputTokens > inputTokens || cacheWriteTokens > inputTokens-cachedInputTokens {
		return nil, fmt.Errorf("invalid token counts: %w", ErrInvalidDecimal)
	}
	if cacheWriteTTLPresent {
		if cacheWrite5mTokens > cacheWriteTokens || cacheWrite1hTokens != cacheWriteTokens-cacheWrite5mTokens {
			return nil, fmt.Errorf("invalid cache write TTL totals: %w", ErrInvalidDecimal)
		}
	} else if cacheWrite5mTokens != 0 || cacheWrite1hTokens != 0 {
		return nil, fmt.Errorf("unobserved cache write TTL counts: %w", ErrInvalidDecimal)
	}
	values := []string{inputPrice, cachedPrice, cacheWrite5mPrice, cacheWrite1hPrice, outputPrice}
	prices := make([]*big.Rat, len(values))
	for index, value := range values {
		canonical, err := ParsePrice(value)
		if err != nil {
			return nil, fmt.Errorf("invalid price: %w", err)
		}
		prices[index], _ = new(big.Rat).SetString(canonical)
	}
	total := new(big.Rat).Mul(big.NewRat(inputTokens-cachedInputTokens-cacheWriteTokens, 1), prices[0])
	total.Add(total, new(big.Rat).Mul(big.NewRat(cachedInputTokens, 1), prices[1]))
	if cacheWriteTTLPresent {
		total.Add(total, new(big.Rat).Mul(big.NewRat(cacheWrite5mTokens, 1), prices[2]))
		total.Add(total, new(big.Rat).Mul(big.NewRat(cacheWrite1hTokens, 1), prices[3]))
	} else {
		maximum := prices[2]
		if prices[3].Cmp(maximum) > 0 {
			maximum = prices[3]
		}
		total.Add(total, new(big.Rat).Mul(big.NewRat(cacheWriteTokens, 1), maximum))
	}
	total.Add(total, new(big.Rat).Mul(big.NewRat(outputTokens, 1), prices[4]))
	total.Quo(total, big.NewRat(1_000_000, 1))
	return multiplyCost(total, multiplier)
}
