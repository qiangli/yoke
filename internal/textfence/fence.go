package textfence

import "strings"

// FenceUntrusted quotes text using a caller-supplied, trusted marker label.
func FenceUntrusted(label, text string) string {
	end := label + ">>>"
	return "<<<" + label + "\n" + strings.ReplaceAll(text, end, label+`\>>>`) + "\n" + end + "\n"
}
