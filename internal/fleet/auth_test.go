package fleet

import "testing"

func TestParseWhoisAcceptsBothIDShapes(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"numeric", `{"Node":{"ID":7905990145714896}}`, true},
		{"string", `{"Node":{"ID":"nufMPPxdj421CNTRL"}}`, true},
		{"empty", `{"Node":{"ID":""}}`, false},
		{"null", `{"Node":{"ID":null}}`, false},
		{"missing", `{}`, false},
		{"garbage", `not json`, false},
	}
	for _, c := range cases {
		if got := ParseWhois([]byte(c.body)); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
