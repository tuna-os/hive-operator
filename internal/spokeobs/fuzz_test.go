package spokeobs

import "testing"

func FuzzParseAges(f *testing.F) {
	f.Add("alice 12\nbob -1\n")
	f.Add("")
	f.Add("only-one-field\n")
	f.Add("a 1 2\n")
	f.Add("a notanumber\n")
	f.Add("a 99999999999999999999\n")
	f.Fuzz(func(t *testing.T, out string) {
		ages := parseAges(out)
		if ages == nil {
			t.Fatal("parseAges returned a nil map")
		}
	})
}
