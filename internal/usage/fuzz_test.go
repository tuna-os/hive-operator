package usage

import (
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func FuzzParseSessionReport(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join("testdata", "*.session.json"))
	for _, name := range files {
		if b, err := os.ReadFile(name); err == nil {
			f.Add(b)
		}
	}
	f.Add([]byte(`{"sessions":[{"sessionId":"a","costUSD":1e308,"models":{"x":{"totalTokens":9000000000000000000},"y":{"totalTokens":9000000000000000000}}}]}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := ParseSessionReport(b)
		if err != nil {
			return
		}
		for _, s := range r.Sessions {
			for m, tk := range s.Models {
				if !finite(tk.CostUSD) {
					t.Fatalf("session %q model %q: non-finite cost %v", s.ID, m, tk.CostUSD)
				}
			}
		}
	})
}

func FuzzParseProbeValue(f *testing.F) {
	for _, s := range []string{
		"42% used resets=2026-09-30T00:00:00Z",
		"100% used",
		"unknown no creds",
		"garbage",
		"",
		"NaN% used",
		"Inf% used",
		"-Inf% used",
		"1e999% used",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		r := ParseProbeValue(v)
		if !finite(r.Percent) {
			t.Fatalf("non-finite percent %v for %q", r.Percent, v)
		}
	})
}

func FuzzParseSince(f *testing.F) {
	f.Add("2026-09-24T10:00:00Z")
	f.Add("2026-09-24T10:00:00+02:00")
	f.Add("garbage")
	f.Add("")
	f.Add("2026-09-24T10:00:00Z&since=2026-09-25T10:00:00Z")
	f.Fuzz(func(t *testing.T, raw string) {
		q, err := url.ParseQuery("since=" + url.QueryEscape(raw))
		if err != nil {
			return
		}
		got, err := ParseSince(q)
		if err != nil {
			return
		}
		for _, ts := range got {
			if ts.Location().String() != "UTC" {
				t.Fatalf("since %q not normalised to UTC: %v", raw, ts)
			}
		}
		// A raw query string may carry many values; the cap must hold.
		q2, err := url.ParseQuery(strings.ReplaceAll(raw, ";", "&"))
		if err != nil {
			return
		}
		if got, err := ParseSince(q2); err == nil && len(got) > MaxSince {
			t.Fatalf("%d values exceed MaxSince", len(got))
		}
	})
}
