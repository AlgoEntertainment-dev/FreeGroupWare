package mockapi

import (
	"crypto/sha256"
	"encoding/base64"
)

// pkceChallenge は、検証子から S256 の challenge を作る（RFC 7636）。
func pkceChallenge(verifier string) string {
	if verifier == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Challenge は、試験の中で challenge を作るための口。
func Challenge(verifier string) string { return pkceChallenge(verifier) }
