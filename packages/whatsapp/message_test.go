package whatsapp

import "testing"

func TestMediaDirectPath(t *testing.T) {
	cases := map[string]string{
		"https://mmg.whatsapp.net/v/t62.7118-24/1_2_n.enc?ccb=11-4&oh=x": "/v/t62.7118-24/1_2_n.enc?ccb=11-4&oh=x",
		"https://mmg.whatsapp.net/v/t62/abc.enc":                         "/v/t62/abc.enc",
		"no-domain":                                                      "no-domain",
	}
	for in, want := range cases {
		if got := (Media{URL: in}).GetDirectPath(); got != want {
			t.Errorf("direct path of %q = %q, want %q", in, got, want)
		}
	}
}
