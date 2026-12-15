package sms

import "testing"

func TestNormalizePhone(t *testing.T) {
	cases := map[string]string{
		"0712 345 678":     "255712345678",
		"+255712345678":    "255712345678",
		"255712345678":     "255712345678",
		"712345678":        "255712345678",
		"071234":           "",
		"not a number":     "",
		"+1 (555) 123 456": "",
	}
	for input, want := range cases {
		got, ok := NormalizePhone(input)
		if (want == "") == ok || got != want {
			t.Errorf("NormalizePhone(%q) = %q, %v; want %q", input, got, ok, want)
		}
	}
}

func TestPickOffset(t *testing.T) {
	cases := []struct {
		days   int
		offset int
		ok     bool
	}{
		{-3, -3, true}, {-2, -3, true}, {-1, 0, false}, {0, 0, true},
		{1, 1, true}, {2, 1, true}, {3, 0, false}, {7, 7, true}, {20, 0, false},
	}
	for _, c := range cases {
		offset, ok := pickOffset(c.days, invoiceOffsets)
		if ok != c.ok || (ok && offset != c.offset) {
			t.Errorf("pickOffset(%d) = %d, %v; want %d, %v", c.days, offset, ok, c.offset, c.ok)
		}
	}
}

func TestMoney(t *testing.T) {
	if got := money(1250000); got != "TSh 1,250,000" {
		t.Errorf("money = %q", got)
	}
}
