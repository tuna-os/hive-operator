package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	hivev1 "github.com/tuna-os/hive-operator/api/v1alpha1"
	"github.com/tuna-os/hive-operator/internal/rotation"
)

func TestPaceMoves(t *testing.T) {
	log := `pace: 2 action(s)
  demote hive/scanner claude-fable-5-1 -> claude-sonnet-5
  restore hive/guide claude-haiku-5 -> claude-sonnet-5
  kiro-demote hive/sec-check kiro-a -> kiro-b
  kiro-promote hive/architect kiro-b -> kiro-a
  note hive/reviewer a -> b
  demote hive/short a b
  demote hive/noarrow a to b
`
	got := paceMoves(log)
	want := map[string][2]string{
		"hive/scanner":   {"claude-fable-5-1", "claude-sonnet-5"},
		"hive/guide":     {"claude-haiku-5", "claude-sonnet-5"},
		"hive/sec-check": {"kiro-a", "kiro-b"},
		"hive/architect": {"kiro-b", "kiro-a"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paceMoves = %v, want %v", got, want)
	}
	if got := paceMoves(""); len(got) != 0 {
		t.Fatalf("empty log: %v", got)
	}
}

func TestRevertOnlyUndoesMovesStillInPlace(t *testing.T) {
	agents := []rotation.Agent{
		{Name: "scanner", Model: "claude-sonnet-5"},
		{Name: "guide", Model: "claude-opus-5"},
		{Name: "reviewer", Model: "claude-sonnet-5"},
		{Name: "other-ns", Model: "claude-sonnet-5"},
	}
	moves := map[string][2]string{
		"hive/scanner":       {"claude-fable-5-1", "claude-sonnet-5"},
		"hive/guide":         {"claude-haiku-5", "claude-sonnet-5"}, // moved again since: leave it
		"hive-reef/other":    {"x", "claude-sonnet-5"},
		"hive-reef/other-ns": {"claude-fable-5-1", "claude-sonnet-5"},
	}
	undone := revert("hive", agents, moves)
	if !reflect.DeepEqual(undone, []string{"scanner"}) {
		t.Fatalf("undone = %v", undone)
	}
	if agents[0].Model != "claude-fable-5-1" {
		t.Fatalf("scanner not reverted: %q", agents[0].Model)
	}
	if agents[1].Model != "claude-opus-5" || agents[2].Model != "claude-sonnet-5" || agents[3].Model != "claude-sonnet-5" {
		t.Fatalf("untouched agents changed: %+v", agents)
	}
}

func TestPaceActionsKeepsIndentedLinesAndFooter(t *testing.T) {
	log := "usage: reusing published 5s ago\n  demote hive/scanner a -> b\nnoise\npace: 1 action(s)\n"
	got := paceActions(log)
	want := []string{"  demote hive/scanner a -> b", "pace: 1 action(s)"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paceActions = %q, want %q", got, want)
	}
}

func TestContributorLinesStopAtFooter(t *testing.T) {
	log := `reviewer       operator  held
contributors:
agy-contributor          google    ok (replicas=1)

muse-contributor         meta      ok (replicas=2)
fleet already on the best available rung
after-footer line
`
	got := contributorLines(log)
	want := []string{
		"agy-contributor          google    ok (replicas=1)",
		"muse-contributor         meta      ok (replicas=2)",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("contributorLines = %q, want %q", got, want)
	}
	if got := contributorLines("reviewer operator held\n"); len(got) != 0 {
		t.Fatalf("no section: %q", got)
	}
}

func TestRungsFromBuiltinWithoutFloor(t *testing.T) {
	l := hivev1.ModelLadder{}
	l.Spec.Builtin = []hivev1.Rung{
		{Tier: "T1", Provider: "anthropic", Backend: "claude", Model: "claude-fable-5-1", Effort: "high"},
		{Tier: "T2", Provider: "meta", Backend: "muse", Model: "muse-spark"},
		{Tier: "T2", Provider: "meta", Backend: "muse", Model: "muse-spark-contributor"},
	}
	l.Status.Effective = []hivev1.Rung{{Tier: "T9", Provider: "x", Backend: "y", Model: "z"}}
	got := rungsFrom(l)
	want := []rotation.Rung{
		{Tier: "T1", Provider: "anthropic", Backend: "claude", Model: "claude-fable-5-1", Effort: "high"},
		{Tier: "T2", Provider: "meta", Backend: "muse", Model: "muse-spark-contributor"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rungsFrom = %+v, want %+v", got, want)
	}
}

func TestRungsFromFloorUsesEffectiveAndDropsLowOrUnscored(t *testing.T) {
	l := hivev1.ModelLadder{}
	l.Spec.MinimumScore = "70"
	l.Spec.Builtin = []hivev1.Rung{{Tier: "T9", Provider: "x", Backend: "y", Model: "builtin-only", Score: "99"}}
	l.Status.Effective = []hivev1.Rung{
		{Tier: "T1", Provider: "anthropic", Backend: "claude", Model: "keep", Score: "70"},
		{Tier: "T2", Provider: "google", Backend: "agy", Model: "too-low", Score: "69.9"},
		{Tier: "T2", Provider: "google", Backend: "agy", Model: "unscored"},
		{Tier: "T2", Provider: "google", Backend: "agy", Model: "nan", Score: "NaN"},
	}
	got := rungsFrom(l)
	want := []rotation.Rung{{Tier: "T1", Provider: "anthropic", Backend: "claude", Model: "keep", Score: "70"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rungsFrom = %+v, want %+v", got, want)
	}
}

func TestRungsFromInvalidFloorFailsClosed(t *testing.T) {
	l := hivev1.ModelLadder{}
	l.Spec.MinimumScore = "high"
	l.Status.Effective = []hivev1.Rung{{Tier: "T1", Backend: "claude", Model: "m", Score: "99"}}
	if got := rungsFrom(l); len(got) != 0 {
		t.Fatalf("invalid floor must admit nothing: %+v", got)
	}
}

func TestLinesTrimsOnlyTrailingNewlines(t *testing.T) {
	if got := lines("a\nb\n\n"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("lines = %q", got)
	}
	if got := lines(""); !reflect.DeepEqual(got, []string{""}) {
		t.Fatalf("empty: %q", got)
	}
	if got := lines("a\n\nb"); !reflect.DeepEqual(got, []string{"a", "", "b"}) {
		t.Fatalf("inner blank kept: %q", got)
	}
}

func TestCompareCountsSameAndDifferentAgents(t *testing.T) {
	bash := map[string][]string{
		"scanner":  {"scanner a -> b"},
		"guide":    {"guide ok"},
		"bashonly": {"bashonly ok"},
	}
	op := map[string][]string{
		"scanner": {"scanner a -> b"},
		"guide":   {"guide ok", "guide extra"},
		"oponly":  {"oponly ok"},
	}
	same, diff := compare(bash, op)
	if same != 1 || diff != 3 {
		t.Fatalf("same=%d diff=%d, want 1 and 3", same, diff)
	}
	if same, diff := compare(nil, nil); same != 0 || diff != 0 {
		t.Fatalf("empty: same=%d diff=%d", same, diff)
	}
}

func TestCompareReportIgnoresRepairLinesOnlyOneSideCanPrint(t *testing.T) {
	op := []string{"dir .claude ok", "theme dark applied"}
	bash := []string{"dir .claude ok", "agy login refreshed"}
	if n := compareReport(op, bash); n != 0 {
		t.Fatalf("repair lines must be ignored, got %d differences", n)
	}
	op = []string{"dir .claude ok", "dir .codex missing"}
	bash = []string{"dir .claude ok", "dir .gemini missing"}
	if n := compareReport(op, bash); n != 2 {
		t.Fatalf("one line per side, got %d differences", n)
	}
}

func TestVerdictsFromCMParsesPaceAndKiroBudget(t *testing.T) {
	data := map[string]string{
		"pace.json": `{
  "anthropic": {
    "verdict": "hot",
    "pressure": 1.5,
    "binding_slot": "weekly",
    "slots": {
      "weekly": {"pct": 61.5, "reset": 1790000000, "samples": 5, "span_s": 7200,
                 "hours_left": 30.5, "allowed_rate": 1.2, "observed_rate": 2.4, "ratio": 2.0},
      "session": {"pct": 10, "samples": 1}
    }
  }
}`,
		"kiro-budget.json": `{"verdict":"over","used":80,"limit":100,"remaining":20,"safety":0.85,
  "reset":1790000000,"reading_age_s":60,"hours_left":4,"allowed":3.5,"burn":5,"burn_6h":4,
  "ratio":1.4,"samples":6,"span_s":3600,"window_start":1789990000}`,
	}
	v, k := verdictsFromCM(data)
	a, ok := v["anthropic"]
	if !ok || len(v) != 1 {
		t.Fatalf("verdicts = %+v", v)
	}
	if a.Verdict != "hot" || a.BindingSlot != "weekly" || a.Pressure == nil || *a.Pressure != 1.5 {
		t.Fatalf("anthropic = %+v", a)
	}
	w := a.Slots["weekly"]
	if w.Pct != 61.5 || w.Reset != 1790000000 || w.Samples != 5 || w.SpanS != 7200 ||
		w.HoursLeft == nil || *w.HoursLeft != 30.5 || w.AllowedRate == nil || *w.AllowedRate != 1.2 ||
		w.ObservedRate == nil || *w.ObservedRate != 2.4 || w.Ratio == nil || *w.Ratio != 2.0 {
		t.Fatalf("weekly slot = %+v", w)
	}
	s := a.Slots["session"]
	if s.Pct != 10 || s.Reset != 0 || s.HoursLeft != nil {
		t.Fatalf("session slot without deadline must keep Reset 0 and nil rates: %+v", s)
	}
	if k.Verdict != "over" || k.Used != 80 || k.Limit != 100 || k.Remaining != 20 || k.Safety != 0.85 ||
		k.Reset != 1790000000 || k.ReadingAgeS != 60 || k.Samples != 6 || k.SpanS != 3600 ||
		k.WindowStart != 1789990000 || k.HoursLeft == nil || *k.HoursLeft != 4 ||
		k.Allowed == nil || *k.Allowed != 3.5 || k.Burn == nil || *k.Burn != 5 ||
		k.Burn6h == nil || *k.Burn6h != 4 || k.Ratio == nil || *k.Ratio != 1.4 {
		t.Fatalf("kiro budget = %+v", k)
	}
}

func TestVerdictsFromCMToleratesMissingOrBrokenJSON(t *testing.T) {
	v, k := verdictsFromCM(map[string]string{"pace.json": "{not json", "kiro-budget.json": ""})
	if len(v) != 0 {
		t.Fatalf("verdicts from broken JSON: %+v", v)
	}
	if !reflect.DeepEqual(k, rotation.KiroBudget{}) {
		t.Fatalf("kiro budget from broken JSON: %+v", k)
	}
	if v, _ := verdictsFromCM(nil); len(v) != 0 {
		t.Fatalf("nil data: %+v", v)
	}
}

func TestLoadSampleSplitsDocumentsByKind(t *testing.T) {
	doc := `apiVersion: hive.tunaos.org/v1alpha1
kind: SharedAuth
metadata:
  name: fleet
---
apiVersion: hive.tunaos.org/v1alpha1
kind: HiveSpoke
metadata:
  name: school
---
apiVersion: hive.tunaos.org/v1alpha1
kind: ModelLadder
metadata:
  name: default
spec:
  minimumScore: "70"
---
apiVersion: hive.tunaos.org/v1alpha1
kind: HiveSpoke
metadata:
  name: reef
`
	p := filepath.Join(t.TempDir(), "sample.yaml")
	if err := os.WriteFile(p, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	spokes, ladder, err := loadSample(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(spokes) != 2 || spokes[0].Name != "school" || spokes[1].Name != "reef" {
		t.Fatalf("spokes = %+v", spokes)
	}
	if ladder.Name != "default" || ladder.Spec.MinimumScore != "70" {
		t.Fatalf("ladder = %+v", ladder)
	}
}

func TestLoadSampleReportsReadAndParseErrors(t *testing.T) {
	if _, _, err := loadSample(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("missing file must error")
	}
	p := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(p, []byte("kind: [unterminated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadSample(p); err == nil {
		t.Fatal("malformed YAML must error")
	}
}
