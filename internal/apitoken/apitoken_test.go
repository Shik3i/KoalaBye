package apitoken

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestGenerateFormatPrefixAndHash(t *testing.T) {
	t.Parallel()
	seen := make(map[string]bool)
	for i := 0; i < 50; i++ {
		token, err := Generate()
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if !strings.HasPrefix(token, "kby_") || len(token) != 47 {
			t.Fatalf("unexpected token shape: %q", token)
		}
		if !WellFormed(token) {
			t.Fatalf("generated token not well-formed: %q", token)
		}
		if seen[token] {
			t.Fatalf("duplicate token generated: %q", token)
		}
		seen[token] = true
		if prefix := DisplayPrefix(token); prefix != token[:12] || len(prefix) != DisplayPrefixLength {
			t.Fatalf("unexpected prefix %q for %q", prefix, token)
		}
		sum := sha256.Sum256([]byte(token))
		if Hash(token) != hex.EncodeToString(sum[:]) {
			t.Fatalf("hash does not match SHA-256 hex")
		}
	}
}

func TestWellFormedRejectsMalformedTokens(t *testing.T) {
	t.Parallel()
	valid, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		token string
		want  bool
	}{
		{name: "generated", token: valid, want: true},
		{name: "empty", token: "", want: false},
		{name: "missing prefix", token: strings.TrimPrefix(valid, "kby_"), want: false},
		{name: "wrong prefix", token: "kbx_" + strings.TrimPrefix(valid, "kby_"), want: false},
		{name: "too short", token: valid[:len(valid)-1], want: false},
		{name: "too long", token: valid + "A", want: false},
		{name: "invalid character", token: valid[:len(valid)-1] + "!", want: false},
		{name: "padded", token: valid[:len(valid)-1] + "=", want: false},
		{name: "whitespace", token: " " + valid, want: false},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			if got := WellFormed(test.token); got != test.want {
				t.Fatalf("WellFormed(%q)=%v want %v", test.token, got, test.want)
			}
		})
	}
}
