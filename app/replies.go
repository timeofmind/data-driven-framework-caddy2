package app

import "fmt"

// What a listener's reply holds, read as the pages still drawn here need it
// (Payment Checkout, Google): a listener replies with Go values (a list of
// maps, a list of text), and one that came through JSON holds the same as
// []any and float64.

func replyText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	}
	return fmt.Sprint(v)
}

func replyStrings(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		var out []string
		for _, e := range t {
			out = append(out, replyText(e))
		}
		return out
	}
	return nil
}
