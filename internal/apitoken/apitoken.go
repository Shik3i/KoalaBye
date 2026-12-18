// Package apitoken defines the format and hashing of personal API keys.
//
// A key is "kby_" followed by 32 random bytes encoded with unpadded base64url.
// Only its SHA-256 hex hash is stored; the leading characters are kept as a
// display prefix so users can recognize a key in the account UI.
package apitoken

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

const (
	// Scheme is the fixed token prefix.
	Scheme = "kby_"
	// DisplayPrefixLength is how many leading characters are kept for listings.
	DisplayPrefixLength = 12

	randomBytes   = 32
	encodedLength = 43 // ceil(32*8/6)
)

// Generate returns a new random API key in plaintext form.
func Generate() (string, error) {
	buffer := make([]byte, randomBytes)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return Scheme + base64.RawURLEncoding.EncodeToString(buffer), nil
}

// Hash returns the SHA-256 hex digest stored in the database.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// DisplayPrefix returns the leading characters shown in listings and logs.
func DisplayPrefix(token string) string {
	if len(token) <= DisplayPrefixLength {
		return token
	}
	return token[:DisplayPrefixLength]
}

// WellFormed reports whether value has the exact shape produced by Generate.
func WellFormed(token string) bool {
	if !strings.HasPrefix(token, Scheme) || len(token) != len(Scheme)+encodedLength {
		return false
	}
	for _, char := range token[len(Scheme):] {
		switch {
		case char >= 'A' && char <= 'Z', char >= 'a' && char <= 'z', char >= '0' && char <= '9', char == '-', char == '_':
		default:
			return false
		}
	}
	return true
}
