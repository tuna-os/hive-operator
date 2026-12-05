package imageresolve

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tuna-os/hive-operator/internal/registry"
)

const (
	repo   = "ghcr.io/hivecommons/hive"
	digA   = "sha256:f33662b37d2abf51816b81a04c05bfaba1ae63e38da8d062105d0e3283f23b16"
	digB   = "sha256:8e137eb2d1af4b0929286f1a6845a18fa5abde1b52161f9a9e99ea27fff161b6"
	digC   = "sha256:6bcfc09e7fcfd10ca128d4ac7f9c41bea44bb32e4f92d088812e7892a9762de0"
	revNew = "5d26aa998c80311040acd5a0279090b2a451b5e1"
)

// fakeRegistry answers from a fixed map keyed repo|ref and records lookups.
type fakeRegistry struct {
	images  map[string]registry.Image
	tags    []string
	tagsErr error
	errs    map[string]error // repo|ref -> error other than not found
	lookups []string
}

func (f *fakeRegistry) Resolve(_ context.Context, r, ref string) (registry.Image, error) {
	f.lookups = append(f.lookups, ref)
	if err, ok := f.errs[r+"|"+ref]; ok {
		return registry.Image{}, err
	}
	if img, ok := f.images[r+"|"+ref]; ok {
		return img, nil
	}
	return registry.Image{}, fmt.Errorf("%s:%s: %w", r, ref, registry.ErrNotFound)
}

func (f *fakeRegistry) Tags(context.Context, string) ([]string, error) {
	return f.tags, f.tagsErr
}

// published builds a registry holding each tag at its digest; a digest
// lookup answers without a tag, as a real registry does.
func published(tagDigests ...string) *fakeRegistry {
	f := &fakeRegistry{images: map[string]registry.Image{}}
	for i := 0; i+1 < len(tagDigests); i += 2 {
		tag, dig := tagDigests[i], tagDigests[i+1]
		img := registry.Image{Repo: repo, Tag: tag, Digest: dig, Revision: revNew}
		f.images[repo+"|"+tag] = img
		img.Tag = ""
		f.images[repo+"|"+dig] = img
		f.tags = append(f.tags, tag)
	}
	return f
}

func blockList(l ...string) BlockedFunc {
	return func(digest, version string) bool { return Blocked(digest, version, l) }
}

func TestResolve(t *testing.T) {
	boom := errors.New("registry down")
	cases := []struct {
		name    string
		reg     *fakeRegistry
		target  Target
		blocked BlockedFunc
		// wantTag/wantDigest/wantVersion/wantPinned describe success;
		// wantErr is a substring of the error when resolution must fail.
		wantTag, wantDigest, wantVersion string
		wantPinned                       bool
		wantErr                          string
		wantLookups                      []string
	}{
		{
			name:    "moving tag resolves to its digest with a revision label",
			reg:     published("v6-latest", digA),
			target:  Target{Repo: repo, Track: "v6-latest"},
			wantTag: "v6-latest", wantDigest: digA, wantVersion: "v6-5d26aa998c80",
			wantLookups: []string{"v6-latest"},
		},
		{
			name:    "moving tag is not checked against the blocklist",
			reg:     published("v6-latest", digA),
			target:  Target{Repo: repo, Track: "v6-latest"},
			blocked: blockList(digA),
			wantTag: "v6-latest", wantDigest: digA, wantVersion: "v6-5d26aa998c80",
		},
		{
			name:    "moving tag missing from the registry is an error",
			reg:     published(),
			target:  Target{Repo: repo, Track: "v6-latest"},
			wantErr: repo + ":v6-latest: ",
		},
		{
			name:    "pin by tag",
			reg:     published("v5.105.10", digC),
			target:  Target{Repo: repo, Track: "v6-latest", Pin: "v5.105.10"},
			wantTag: "v5.105.10", wantDigest: digC, wantVersion: "v5.105.10", wantPinned: true,
			wantLookups: []string{"v5.105.10"},
		},
		{
			name:    "pin by digest has no tag",
			reg:     published("v5.105.10", digC),
			target:  Target{Repo: repo, Pin: digC},
			wantTag: "", wantDigest: digC, wantVersion: "rev-5d26aa998c80", wantPinned: true,
			wantLookups: []string{digC},
		},
		{
			name:    "pin by tag@digest looks up the digest and keeps the tag",
			reg:     published("v5.105.10", digC),
			target:  Target{Repo: repo, Pin: "v5.105.10@" + digC},
			wantTag: "v5.105.10", wantDigest: digC, wantVersion: "v5.105.10", wantPinned: true,
			wantLookups: []string{digC},
		},
		{
			name:    "pin ignores the blocklist",
			reg:     published("v5.105.10", digC),
			target:  Target{Repo: repo, Pin: "v5.105.10"},
			blocked: blockList(digC, "v5.105.10"),
			wantTag: "v5.105.10", wantDigest: digC, wantVersion: "v5.105.10", wantPinned: true,
		},
		{
			name:    "unpublished pin is an error naming the pin",
			reg:     published(),
			target:  Target{Repo: repo, Pin: "v5.1.0"},
			wantErr: "pin " + repo + ":v5.1.0: ",
		},
		{
			name:    "regex track picks the newest matching release",
			reg:     published("v5.105.9", digA, "v5.105.10", digB, "v6.0.0", digC),
			target:  Target{Repo: repo, Track: `^v5\.`},
			wantTag: "v5.105.10", wantDigest: digB, wantVersion: "v5.105.10",
			wantLookups: []string{"v5.105.10"},
		},
		{
			name:    "regex track skips a blocklisted version",
			reg:     published("v5.105.9", digA, "v5.105.10", digB),
			target:  Target{Repo: repo, Track: `^v5\.`},
			blocked: blockList("v5.105.10"),
			wantTag: "v5.105.9", wantDigest: digA, wantVersion: "v5.105.9",
			wantLookups: []string{"v5.105.10", "v5.105.9"},
		},
		{
			name:    "regex track skips a blocklisted digest",
			reg:     published("v5.105.9", digA, "v5.105.10", digB),
			target:  Target{Repo: repo, Track: `^v5\.`},
			blocked: blockList(digB),
			wantTag: "v5.105.9", wantDigest: digA, wantVersion: "v5.105.9",
		},
		{
			name: "regex track skips a tag listed but not published",
			reg: func() *fakeRegistry {
				f := published("v5.105.9", digA)
				f.tags = append(f.tags, "v5.105.10")
				return f
			}(),
			target:  Target{Repo: repo, Track: `^v5\.`},
			wantTag: "v5.105.9", wantDigest: digA, wantVersion: "v5.105.9",
			wantLookups: []string{"v5.105.10", "v5.105.9"},
		},
		{
			name: "regex track stops on a registry error instead of skipping",
			reg: func() *fakeRegistry {
				f := published("v5.105.9", digA, "v5.105.10", digB)
				f.errs = map[string]error{repo + "|v5.105.10": boom}
				return f
			}(),
			target:  Target{Repo: repo, Track: `^v5\.`},
			wantErr: "registry down",
		},
		{
			name:    "regex track with every candidate blocked is an error",
			reg:     published("v5.105.9", digA, "v5.105.10", digB),
			target:  Target{Repo: repo, Track: `^v5\.`},
			blocked: blockList(digA, digB),
			wantErr: "every recent ^v5\\. release is blocklisted or unpublished",
		},
		{
			name:    "regex track ignores prereleases and non-matching tags",
			reg:     published("v5.106.0-rc1", digB, "v6-latest", digC),
			target:  Target{Repo: repo, Track: `^v5\.`},
			wantErr: "no tag matches ^v5\\.",
		},
		{
			name:    "invalid regex track is an error",
			reg:     published(),
			target:  Target{Repo: repo, Track: "^v5.("},
			wantErr: `track "^v5.(": `,
		},
		{
			name: "tag listing failure is an error",
			reg: func() *fakeRegistry {
				f := published()
				f.tagsErr = boom
				return f
			}(),
			target:  Target{Repo: repo, Track: `^v5\.`},
			wantErr: repo + " tags: registry down",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Resolve(context.Background(), c.reg, c.target, c.blocked)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Repo != repo || got.Tag != c.wantTag || got.Digest != c.wantDigest ||
				got.Version != c.wantVersion || got.Pinned != c.wantPinned {
				t.Fatalf("got %+v, want tag=%q digest=%q version=%q pinned=%v",
					got, c.wantTag, c.wantDigest, c.wantVersion, c.wantPinned)
			}
			if c.wantLookups != nil && strings.Join(c.reg.lookups, ",") != strings.Join(c.wantLookups, ",") {
				t.Fatalf("lookups = %v, want %v", c.reg.lookups, c.wantLookups)
			}
		})
	}
}

func TestResolveWithoutRegistryFails(t *testing.T) {
	if _, err := Resolve(context.Background(), nil, Target{Repo: repo, Track: "v6-latest"}, nil); err == nil {
		t.Fatal("resolve without a registry must fail, never guess")
	}
}

func TestResolveTriesAtMostMaxCandidates(t *testing.T) {
	var td []string
	for i := 0; i < maxCandidates+5; i++ {
		td = append(td, fmt.Sprintf("v5.0.%d", i), fmt.Sprintf("sha256:%064d", i))
	}
	reg := published(td...)
	all := func(string, string) bool { return true }
	_, err := Resolve(context.Background(), reg, Target{Repo: repo, Track: `^v5\.`}, all)
	if err == nil || !strings.Contains(err.Error(), "blocklisted or unpublished") {
		t.Fatalf("err = %v", err)
	}
	if len(reg.lookups) != maxCandidates {
		t.Fatalf("looked up %d candidates, want %d", len(reg.lookups), maxCandidates)
	}
}

func TestBlocked(t *testing.T) {
	cases := []struct {
		name            string
		digest, version string
		lists           [][]string
		want            bool
	}{
		{"no lists", digA, "v5.1.0", nil, false},
		{"digest in first list", digA, "v5.1.0", [][]string{{digA}, nil}, true},
		{"version in second list", digA, "v5.1.0", [][]string{nil, {"v5.1.0"}}, true},
		{"empty entry never matches an empty version", digA, "", [][]string{{""}}, false},
		{"other entries do not match", digA, "v5.1.0", [][]string{{digB, "v5.1.1"}}, false},
	}
	for _, c := range cases {
		if got := Blocked(c.digest, c.version, c.lists...); got != c.want {
			t.Errorf("%s: Blocked = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestVersionLabel(t *testing.T) {
	cases := []struct{ tag, rev, digest, want string }{
		{"v6-latest", revNew, digB, "v6-5d26aa998c80"},
		{"v5.105.10", "x", digC, "v5.105.10"},
		{"edge", revNew, digB, "edge-5d26aa998c80"},
		{"", revNew, digB, "rev-5d26aa998c80"},
		{"v6-latest", "", digB, "v6-latest@8e137eb2d1af"},
		{"", "", digB, "8e137eb2d1af"},
		{"v6-latest", "abc", digB, "v6-abc"},
	}
	for _, c := range cases {
		if got := VersionLabel(c.tag, c.rev, c.digest); got != c.want {
			t.Errorf("VersionLabel(%q, %q, %q) = %q, want %q", c.tag, c.rev, c.digest, got, c.want)
		}
	}
}

func TestShortDigest(t *testing.T) {
	for in, want := range map[string]string{
		digB:           "8e137eb2d1af",
		"sha256:abc":   "abc",
		"0123456789ab": "0123456789ab",
		"":             "",
	} {
		if got := ShortDigest(in); got != want {
			t.Errorf("ShortDigest(%q) = %q, want %q", in, got, want)
		}
	}
}
