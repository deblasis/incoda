package fleet

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"

	"github.com/deblasis/incoda/internal/atomicfile"
)

// EnsureToken returns this instance's inbound token, creating it on first
// use. The token is 32 random bytes in hex; it is never derived from a
// hostname or a password, so a copied token grants exactly what a copied file
// grants and nothing guessable.
func EnsureToken(stateDir string) (string, error) {
	tok, ok, err := ReadToken(stateDir)
	if err != nil {
		return "", err
	}
	if ok {
		return tok, nil
	}
	tok, err = NewToken()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(Dir(stateDir), 0o700); err != nil {
		return "", err
	}
	if err := atomicfile.Write(TokenPath(stateDir), []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	// atomicfile writes through a rename; tighten the final file on Unix
	// where the mode is meaningful. A failure is not fatal: the state
	// directory itself is per-user.
	_ = os.Chmod(TokenPath(stateDir), 0o600)
	return tok, nil
}

// ReadToken reads an existing token. A missing file is (\"\", false, nil).
func ReadToken(stateDir string) (string, bool, error) {
	b, err := os.ReadFile(TokenPath(stateDir))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", false, errors.New("fleet token file is empty")
	}
	return tok, true, nil
}

// NewToken mints a token without writing it.
func NewToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
