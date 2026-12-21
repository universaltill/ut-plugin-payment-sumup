package main

// Merchant code for the capability calls (receipts, reader admin, Go
// checkout). The host adapter knows the shop's `sumup_merchant_code`; a
// sumupAPI that does not (a test fake) answers "". The refund and reader
// flows keep taking the code as a parameter, as before.

import "strings"

// merchanter is implemented by a sumupAPI that knows the merchant code.
type merchanter interface{ merchant() string }

func merchantOf(api sumupAPI) string {
	if m, ok := api.(merchanter); ok {
		return strings.TrimSpace(m.merchant())
	}
	return ""
}

// validMerchantCode: letters and digits only, at most 32 (SumUp codes look
// like MH4H92C7). The code goes into a URL path or query.
func validMerchantCode(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}
