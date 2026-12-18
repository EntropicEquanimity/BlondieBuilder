package pipeline

import "strings"

// dotnetFilter turns full test names into a `dotnet test --filter` value that matches exactly those tests.
// The filter language treats \ ( ) & | = ! ~ as special, so they are escaped with a backslash; parameterized
// names such as Ns.Class.Adds(1,2) would otherwise not parse. A comma is plain text: escaping it is an error.
func dotnetFilter(names []string) string {
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, "FullyQualifiedName="+dotnetEscape(n))
	}
	return strings.Join(parts, "|")
}

var dotnetEscaper = strings.NewReplacer(
	`\`, `\\`, `(`, `\(`, `)`, `\)`, `&`, `\&`, `|`, `\|`, `=`, `\=`, `!`, `\!`, `~`, `\~`,
)

func dotnetEscape(s string) string { return dotnetEscaper.Replace(s) }
