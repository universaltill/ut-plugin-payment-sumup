package main

import "testing"

// bareAPI is a sumupAPI from one function; merchAPI adds the merchant code
// the host adapter carries.
type bareAPI struct {
	fn func(m, p string, b []byte) ([]byte, int, bool)
}

func (b bareAPI) call(m, p string, body []byte) ([]byte, int, bool) { return b.fn(m, p, body) }

type merchAPI struct {
	bareAPI
	code string
}

func (m merchAPI) merchant() string { return m.code }

func (httpSumUp) merchant() string { return cMerchant }

func TestMerchantCodeIsLettersAndDigitsOnly(t *testing.T) {
	none := bareAPI{func(string, string, []byte) ([]byte, int, bool) { return nil, 200, true }}
	if got := merchantOf(none); got != "" {
		t.Fatalf("an api without a merchant code answered %q", got)
	}
	if got := merchantOf(merchAPI{none, " MTEST1234 "}); got != "MTEST1234" {
		t.Fatalf("merchantOf = %q", got)
	}
	for code, want := range map[string]bool{
		"MTEST1234": true, "mh4h92c7": true, "": false, "M/../x": false, "M 1": false,
		"M?mid=x": false, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456": false,
	} {
		if got := validMerchantCode(code); got != want {
			t.Errorf("validMerchantCode(%q) = %v, want %v", code, got, want)
		}
	}
}
