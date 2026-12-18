package goloom

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/pmezard/go-difflib/difflib"
)

// gitUnifiedText preserves the actual bytes of each line, including whether
// its final LF existed. difflib.SplitLines synthesizes that LF and can make a
// review misleading or generate a patch the exact patch tool cannot apply.
func gitUnifiedText(before, after []byte, from, to string) string {
	if bytes.Equal(before, after) {
		return ""
	}
	split := func(data []byte) []string {
		lines := strings.SplitAfter(string(data), "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		return lines
	}
	a, b := split(before), split(after)
	groups := difflib.NewMatcher(a, b).GetGroupedOpCodes(3)
	if len(groups) == 0 {
		return ""
	}
	var out strings.Builder
	fmt.Fprintf(&out, "--- %s\n+++ %s\n", from, to)
	writeLines := func(prefix byte, lines []string) {
		for _, line := range lines {
			out.WriteByte(prefix)
			out.WriteString(line)
			if !strings.HasSuffix(line, "\n") {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
	for _, ops := range groups {
		first, last := ops[0], ops[len(ops)-1]
		fmt.Fprintf(&out, "@@ -%s +%s @@\n", gitUnifiedRange(first.I1, last.I2), gitUnifiedRange(first.J1, last.J2))
		for _, op := range ops {
			switch op.Tag {
			case 'e':
				writeLines(' ', a[op.I1:op.I2])
			case 'd':
				writeLines('-', a[op.I1:op.I2])
			case 'i':
				writeLines('+', b[op.J1:op.J2])
			case 'r':
				writeLines('-', a[op.I1:op.I2])
				writeLines('+', b[op.J1:op.J2])
			}
		}
	}
	return out.String()
}

func gitUnifiedRange(start, end int) string {
	count := end - start
	switch count {
	case 0:
		return fmt.Sprintf("%d,0", start)
	case 1:
		return fmt.Sprint(start + 1)
	default:
		return fmt.Sprintf("%d,%d", start+1, count)
	}
}
