package billing

import (
	"errors"
	"testing"
)

// The dashboard asserts the same vectors (internal/server/testdata), so the
// price a buyer confirms is the price the ledger charges.
func TestDiscountedPriceSharedVectors(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ price, ratio, want string }{
		{"9.99", "0.85", "8.491500000000"},
		{"0.100000000001", "0.85", "0.085000000001"},
		{"0.000000000001", "0.5", "0.000000000001"},
		{"10.000000000000", "0.8", "8.000000000000"},
		{"0.000000000003", "0.5", "0.000000000002"},
		{"2", "1", "2.000000000000"},
		{"2", "1.000000", "2.000000000000"},
		{"999999999999999999.999999999999", "0.000001", "1000000000000.000000000000"},
	} {
		got, err := DiscountedPrice(test.price, test.ratio)
		if err != nil || got != test.want {
			t.Errorf("DiscountedPrice(%q, %q) = %q, %v; want %q", test.price, test.ratio, got, err, test.want)
		}
	}
	for _, test := range []struct{ price, ratio string }{
		{"0.000000000001", "0.4"},
		{"0", "0.5"},
		{"-1", "0.5"},
		{"1", "0"},
		{"1", "1.5"},
		{"1", "0.1234567"},
		{"1.0000000000001", "0.5"},
		{"abc", "0.5"},
	} {
		if got, err := DiscountedPrice(test.price, test.ratio); !errors.Is(err, ErrInvalidDecimal) {
			t.Errorf("DiscountedPrice(%q, %q) = %q, %v; want an error", test.price, test.ratio, got, err)
		}
	}
}

func TestParseDiscountRatio(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"1": "1", "0.8": "0.8", "0.000001": "0.000001", "1.000000": "1", "0.850": "0.85", "0.999999": "0.999999",
	} {
		got, err := ParseDiscountRatio(value)
		if err != nil || got != want {
			t.Errorf("ParseDiscountRatio(%q) = %q, %v; want %q", value, got, err, want)
		}
	}
	for _, value := range []string{
		"0", "0.0", "1.000001", "0.1234567", "-0.5", "+0.5", " 0.5", "0.5 ", "abc", "", ".5", "1e-1", "2",
	} {
		if got, err := ParseDiscountRatio(value); !errors.Is(err, ErrInvalidDecimal) {
			t.Errorf("ParseDiscountRatio(%q) = %q, %v; want an error", value, got, err)
		}
	}
}
