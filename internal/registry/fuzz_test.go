package registry

import (
	"fmt"
	"testing"
)

func FuzzParseSemver(f *testing.F) {
	for _, s := range []string{
		"v5.35.9", "5.35.10", "v1.2.3-rc.1", "v1.2.3+build.5", "v1.2.3-rc.1+b",
		"v6-latest", "latest", "", "v99999999999999999999.0.0", "v1.2.3-",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, tag string) {
		v, ok := ParseSemver(tag)
		if !ok {
			return
		}
		s := fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
		if v.Pre != "" {
			s += "-" + v.Pre
		}
		again, ok := ParseSemver(s)
		if !ok || again != v {
			t.Fatalf("%q -> %+v -> %q -> %+v ok=%v", tag, v, s, again, ok)
		}
		if v.Less(v) {
			t.Fatalf("%+v sorts below itself", v)
		}
	})
}
