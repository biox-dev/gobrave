package utils

import (
	"reflect"
	"testing"
)

func TestCompileWildcardMatch(t *testing.T) {
	matcher, err := CompileWildcard("*_R1.1000.fq.gz")
	if err != nil {
		t.Fatalf("CompileWildcard error: %v", err)
	}

	captures, ok := matcher.Match("CF1_clean_R1.1000.fq.gz")
	if !ok {
		t.Fatalf("expected match")
	}
	if !reflect.DeepEqual(captures, []string{"CF1_clean"}) {
		t.Fatalf("captures = %#v, want [CF1_clean]", captures)
	}

	if _, ok := matcher.Match("CF1_clean_R2.1000.fq.gz"); ok {
		t.Fatalf("R2 file must not match the R1 pattern")
	}

	// `.` must be literal, not a regex any-char.
	dotMatcher, _ := CompileWildcard("a.fq")
	if _, ok := dotMatcher.Match("axfq"); ok {
		t.Fatalf(". should be literal")
	}
}

func TestFileMatchName(t *testing.T) {
	if got := FileMatchName("/data/x/CF1_R1.fq.gz", "ignored"); got != "CF1_R1.fq.gz" {
		t.Fatalf("FileMatchName(path) = %q", got)
	}
	if got := FileMatchName("", "CF1_R1.fq.gz"); got != "CF1_R1.fq.gz" {
		t.Fatalf("FileMatchName(fileName) = %q", got)
	}
}

func TestMatchDatasetPatterns(t *testing.T) {
	names := []string{
		"CF1_clean_R1.1000.fq.gz",
		"CF1_clean_R2.1000.fq.gz",
		"CF2_clean_R2.1000.fq.gz",
		"CF2_clean_R1.1000.fq.gz",
		"unrelated.txt",
	}
	patterns := map[string][]string{
		"reads1": {"*_R1.1000.fq.gz"},
		"reads2": {"*_R2.1000.fq.gz"},
	}

	got := MatchDatasetPatterns([]string{"reads1", "reads2"}, patterns, names)
	want := []map[string]string{
		{"reads1": "CF1_clean_R1.1000.fq.gz", "reads2": "CF1_clean_R2.1000.fq.gz"},
		{"reads1": "CF2_clean_R1.1000.fq.gz", "reads2": "CF2_clean_R2.1000.fq.gz"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MatchDatasetPatterns = %#v, want %#v", got, want)
	}
}

func TestMatchDatasetPatternsDropsIncompletePair(t *testing.T) {
	names := []string{
		"CF1_R1.fq.gz",
		"CF2_R1.fq.gz",
		"CF2_R2.fq.gz",
	}
	patterns := map[string][]string{
		"reads1": {"*_R1.fq.gz"},
		"reads2": {"*_R2.fq.gz"},
	}

	got := MatchDatasetPatterns([]string{"reads1", "reads2"}, patterns, names)
	want := []map[string]string{
		{"reads1": "CF2_R1.fq.gz", "reads2": "CF2_R2.fq.gz"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MatchDatasetPatterns = %#v, want %#v", got, want)
	}
}

func TestMatchDatasetPatternsSingleColumn(t *testing.T) {
	names := []string{"a.fq.gz", "b.fq.gz"}
	patterns := map[string][]string{
		"reads1": {"*.fq.gz"},
	}

	got := MatchDatasetPatterns([]string{"reads1"}, patterns, names)
	want := []map[string]string{
		{"reads1": "a.fq.gz"},
		{"reads1": "b.fq.gz"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("MatchDatasetPatterns = %#v, want %#v", got, want)
	}
}
