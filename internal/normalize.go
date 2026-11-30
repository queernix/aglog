package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Slugify normalizes a human label into a stable id fragment: lowercase,
// any non-alphanumeric character acts as a separator (collapses to one
// hyphen; leading/trailing separators are trimmed).
func Slugify(s string) string {
	var b strings.Builder
	lastHyphen := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			lastHyphen = false
		default: // separator: space, punctuation, symbols, …
			if b.Len() > 0 && !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
		}
	}
	return strings.Trim(b.String(), "-")
}

// ArtifactID derives a deterministic id from an artifact path.
func ArtifactID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return "Artifact/" + hex.EncodeToString(sum[:])[:16]
}
