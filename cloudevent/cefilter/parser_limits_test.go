package cefilter_test

import (
	"strings"
	"testing"

	"github.com/fluffy-bunny/fluffycore/cloudevent/cefilter"
)

// '*' and '?' did not match '\n', so a value with a newline slipped past a
// NOT ... LIKE rule.
func TestParse_LikeMatchesNewlines(t *testing.T) {
	pred, err := cefilter.Parse(`NOT subject LIKE "admin*"`)
	if err != nil {
		t.Fatal(err)
	}
	if pred.Match(cefilter.Attrs{"subject": "admin\nother"}) {
		t.Error(`"admin\nother" must match LIKE "admin*", so the NOT rule must reject it`)
	}

	pred, err = cefilter.Parse(`subject LIKE "a?b"`)
	if err != nil {
		t.Fatal(err)
	}
	if !pred.Match(cefilter.Attrs{"subject": "a\nb"}) {
		t.Error(`'?' must match a newline`)
	}
}

// Unbounded nesting could exhaust the goroutine stack (fatal, not recoverable).
func TestParse_RejectsDeepNesting(t *testing.T) {
	const leaf = `type = "x"`

	ok := strings.Repeat("(", cefilter.MaxNestingDepth) + leaf + strings.Repeat(")", cefilter.MaxNestingDepth)
	if _, err := cefilter.Parse(ok); err != nil {
		t.Fatalf("nesting of exactly %d must parse: %v", cefilter.MaxNestingDepth, err)
	}

	tooDeep := strings.Repeat("(", cefilter.MaxNestingDepth+1) + leaf + strings.Repeat(")", cefilter.MaxNestingDepth+1)
	if _, err := cefilter.Parse(tooDeep); err == nil {
		t.Error("expected an error for parentheses nested too deep")
	}

	if _, err := cefilter.Parse(strings.Repeat("NOT ", cefilter.MaxNestingDepth+1) + leaf); err == nil {
		t.Error("expected an error for NOT nested too deep")
	}

	// Mixed nesting counts both.
	mixed := strings.Repeat("NOT (", cefilter.MaxNestingDepth/2+1) + leaf + strings.Repeat(")", cefilter.MaxNestingDepth/2+1)
	if _, err := cefilter.Parse(mixed); err == nil {
		t.Error("expected an error for NOT/( nested too deep")
	}

	// Many siblings at shallow depth are fine.
	wide := strings.Repeat("("+leaf+") AND ", 300) + leaf
	if _, err := cefilter.Parse(wide); err != nil {
		t.Fatalf("a wide, shallow expression must parse: %v", err)
	}
}

func TestParse_RejectsOverlongExpression(t *testing.T) {
	long := `type = "` + strings.Repeat("x", cefilter.MaxExpressionLength) + `"`
	if _, err := cefilter.Parse(long); err == nil {
		t.Error("expected an error for an expression over MaxExpressionLength")
	}
	// The million-paren case the limit exists for fails fast with an error, not a crash.
	if _, err := cefilter.Parse(strings.Repeat("(", 1_000_000)); err == nil {
		t.Error("expected an error")
	}
}
