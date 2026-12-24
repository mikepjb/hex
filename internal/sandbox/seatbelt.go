package sandbox

import (
	"fmt"
	"strings"
)

// BuildSeatbeltProfile generates a macOS SBPL profile restricting filesystem
// writes to WorkDir and temporary directories while denying secret paths.
func BuildSeatbeltProfile(policy Policy) string {
	var builder strings.Builder
	builder.WriteString("(version 1)\n")
	builder.WriteString("(allow default)\n")
	builder.WriteString("(deny file-write*)\n")
	builder.WriteString("(allow file-write*\n")
	fmt.Fprintf(&builder, "  (subpath %q)\n", policy.WorkDir)
	builder.WriteString("  (subpath \"/tmp\")\n")
	builder.WriteString("  (subpath \"/private/tmp\")\n")
	builder.WriteString("  (subpath \"/var/folders\")\n")
	builder.WriteString("  (subpath \"/private/var/folders\")\n")
	builder.WriteString("  (literal \"/dev/null\")\n")
	builder.WriteString("  (literal \"/dev/tty\"))\n")

	if len(policy.SecretPaths) > 0 {
		builder.WriteString("(deny file-read* file-write*\n")
		for _, secret := range policy.SecretPaths {
			fmt.Fprintf(&builder, "  (subpath %q)\n", secret)
		}
		builder.WriteString(")\n")
	}
	return builder.String()
}
