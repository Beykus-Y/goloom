package goloom

import (
	"strings"
	"testing"
)

func TestGitReviewDiffRoundTripsExactPatch(t *testing.T) {
	const marker = "\\ No newline at end of file\n"
	const filename = "notes.txt"
	for _, tc := range []struct {
		name, before, after string
		markers             int
	}{
		{"trailing newline added", "line", "line\n", 1},
		{"trailing newline removed", "line\n", "line", 1},
		{"both sides unterminated", "old", "new", 2},
		{"unterminated context", "old\nx", "new\nx", 1},
		{"blank line plus unterminated EOF", "top\n\nx\n", "top\n\nx", 1},
		{"from empty existing", "", "new\n", 0},
		{"to empty existing", "old", "", 1},
		{"ordinary lines", "first\nold\nlast\n", "first\nnew\nlast\n", 0},
		{"two separated groups", "old\na\nb\nc\nd\ne\nf\ng\nh\nold", "new\na\nb\nc\nd\ne\nf\ng\nh\nnew", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diff := gitUnifiedText([]byte(tc.before), []byte(tc.after), "a/"+filename, "b/"+filename)
			if markerCount := strings.Count(diff, marker); markerCount != tc.markers {
				t.Fatalf("wanted %d EOF marker(s), got %d from:\n%s", tc.markers, markerCount, diff)
			}
			got, e := exactUnifiedPatch(filename, []byte(tc.before), diff)
			if e != nil || string(got) != tc.after {
				t.Fatalf("expected %q, got %q (%v) from:\n%s", tc.after, got, e, diff)
			}
		})
	}
}
