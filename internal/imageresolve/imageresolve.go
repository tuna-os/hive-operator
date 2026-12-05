// Package imageresolve turns a HiveRelease target's image line (a pin, a
// moving tag, or a "^" semver-regex track) into the one image the controller
// should run, named by digest.
//
// It holds no Kubernetes state. The registry and the blocklist are passed in,
// so every resolution rule is testable without a cluster or a reconciler.
package imageresolve

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	hivev1 "github.com/tuna-os/hive-operator/api/v1alpha1"
	"github.com/tuna-os/hive-operator/internal/registry"
)

// Target is what to resolve: a repository and either a pin or a track.
type Target struct {
	// Repo is host/path, e.g. ghcr.io/hivecommons/hive.
	Repo string
	// Track is a tag (v6-latest) or, when it starts with "^", a regex over
	// semver tags whose newest match is wanted.
	Track string
	// Pin is a tag, a sha256 digest, or tag@digest. It wins over Track and
	// is never checked against the blocklist: a pin is an explicit choice.
	Pin string
}

// maxCandidates bounds how many matching tags a regex track tries before
// giving up, so a long run of blocklisted or unpublished releases cannot turn
// one reconcile into a registry crawl.
const maxCandidates = 10

// BlockedFunc reports whether an image, by digest or version label, must not
// be chosen. A nil BlockedFunc blocks nothing.
type BlockedFunc func(digest, version string) bool

// Resolve looks t up in reg. For a regex track it returns the newest matching
// release that is published and not blocked. It never guesses: any failure is
// an error, and the caller decides whether to keep its last good answer.
func Resolve(ctx context.Context, reg registry.Client, t Target, blocked BlockedFunc) (hivev1.ResolvedImage, error) {
	if reg == nil {
		return hivev1.ResolvedImage{}, errors.New("no registry client")
	}
	if blocked == nil {
		blocked = func(string, string) bool { return false }
	}
	if p := t.Pin; p != "" {
		return resolvePin(ctx, reg, t.Repo, p)
	}
	tr := t.Track
	if strings.HasPrefix(tr, "^") {
		return resolveLine(ctx, reg, t.Repo, tr, blocked)
	}
	img, err := reg.Resolve(ctx, t.Repo, tr)
	if err != nil {
		return hivev1.ResolvedImage{}, fmt.Errorf("%s:%s: %w", t.Repo, tr, err)
	}
	return ToResolved(img, false), nil
}

func resolvePin(ctx context.Context, reg registry.Client, repo, p string) (hivev1.ResolvedImage, error) {
	tag, dig := p, ""
	if i := strings.Index(p, "@"); i >= 0 {
		tag, dig = p[:i], p[i+1:]
	} else if strings.HasPrefix(p, "sha256:") {
		tag, dig = "", p
	}
	ref := tag
	if dig != "" {
		ref = dig
	}
	img, err := reg.Resolve(ctx, repo, ref)
	if err != nil {
		return hivev1.ResolvedImage{}, fmt.Errorf("pin %s:%s: %w", repo, p, err)
	}
	img.Tag = tag
	return ToResolved(img, true), nil
}

func resolveLine(ctx context.Context, reg registry.Client, repo, tr string, blocked BlockedFunc) (hivev1.ResolvedImage, error) {
	re, err := regexp.Compile(tr)
	if err != nil {
		return hivev1.ResolvedImage{}, fmt.Errorf("track %q: %w", tr, err)
	}
	tags, err := reg.Tags(ctx, repo)
	if err != nil {
		return hivev1.ResolvedImage{}, fmt.Errorf("%s tags: %w", repo, err)
	}
	cands := registry.NewestMatching(tags, re)
	if len(cands) == 0 {
		return hivev1.ResolvedImage{}, fmt.Errorf("%s: no tag matches %s", repo, tr)
	}
	for i, tag := range cands {
		if i >= maxCandidates {
			break
		}
		img, err := reg.Resolve(ctx, repo, tag)
		if errors.Is(err, registry.ErrNotFound) {
			continue
		}
		if err != nil {
			return hivev1.ResolvedImage{}, err
		}
		res := ToResolved(img, false)
		if blocked(res.Digest, res.Version) {
			continue
		}
		return res, nil
	}
	return hivev1.ResolvedImage{}, fmt.Errorf("%s: every recent %s release is blocklisted or unpublished", repo, tr)
}

// Blocked reports whether digest or version appears in any of the lists.
// Empty entries never match.
func Blocked(digest, version string, lists ...[]string) bool {
	for _, l := range lists {
		for _, b := range l {
			if b != "" && (b == digest || b == version) {
				return true
			}
		}
	}
	return false
}

// ToResolved records a registry answer as the API's ResolvedImage.
func ToResolved(img registry.Image, pinned bool) hivev1.ResolvedImage {
	return hivev1.ResolvedImage{Repo: img.Repo, Tag: img.Tag, Digest: img.Digest, Revision: img.Revision,
		Platforms: img.Platforms, Version: VersionLabel(img.Tag, img.Revision, img.Digest), Pinned: pinned}
}

// VersionLabel names a resolved image for humans: the semver tag itself, or
// for a moving tag the line plus the source revision (v6-latest → v6-5d26aa998c80),
// matching the hive.tunaos.org/version values already on the cluster.
func VersionLabel(tag, revision, digest string) string {
	if _, ok := registry.ParseSemver(tag); ok {
		return tag
	}
	rev := revision
	if len(rev) > 12 {
		rev = rev[:12]
	}
	line := strings.TrimSuffix(tag, "-latest")
	switch {
	case rev != "" && line != "":
		return line + "-" + rev
	case rev != "":
		return "rev-" + rev
	case tag != "":
		return tag + "@" + ShortDigest(digest)
	default:
		return ShortDigest(digest)
	}
}

// ShortDigest is the first 12 hex characters of a digest, without "sha256:".
func ShortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}
