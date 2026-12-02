// Package auth holds password hashing, token generation, and signed HTML
// render-ticket helpers.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/alexedwards/argon2id"
)

// Params uses OWASP's 19 MiB / t=2 / p=1 argon2id profile.
var Params = &argon2id.Params{Memory: 19 * 1024, Iterations: 2, Parallelism: 1, SaltLength: 16, KeyLength: 32}

// MinPasswordLen is the minimum password length for user accounts.
const MinPasswordLen = 10

// ErrPasswordShort is returned when a password is shorter than MinPasswordLen.
var ErrPasswordShort = fmt.Errorf("use at least %d characters", MinPasswordLen)

// Hash hashes a password with argon2id.
func Hash(secret string) (string, error) { return argon2id.CreateHash(secret, Params) }

// Verify checks whether secret matches an argon2id hash.
func Verify(secret, hash string) bool {
	if hash == "" {
		return false
	}
	ok, err := argon2id.ComparePasswordAndHash(secret, hash)
	return err == nil && ok
}

var dummyHash, _ = Hash("flimsi-timing-equalizer")

// BurnTime spends one verification cycle for unknown usernames.
func BurnTime(secret string) { Verify(secret, dummyHash) }

// CheckPassword enforces MinPasswordLen.
func CheckPassword(pw string) error {
	if utf8.RuneCountInString(pw) < MinPasswordLen {
		return ErrPasswordShort
	}
	return nil
}

// NewToken returns a 256-bit random base64url token without padding.
func NewToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// NewAPIToken returns a raw Bearer token ("flm_...") and its display prefix.
func NewAPIToken() (raw, prefix string) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	raw = "flm_" + base64.RawURLEncoding.EncodeToString(b)
	return raw, raw[:12]
}

// HashToken hashes a token with SHA-256 for storage.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// RenderTicket holds the verified claims of a short-lived HTML render ticket.
// Tickets let sandboxed iframes fetch relative bundle CSS/images without
// holding session cookies, while binding to the document's current visibility.
type RenderTicket struct {
	DocID      string
	Rev        int
	Visibility string
	ExpiresAt  time.Time
}

// SignRenderTicket mints an HMAC-signed render ticket valid for ttl.
func SignRenderTicket(key []byte, docID string, rev int, visibility string, now time.Time, ttl time.Duration) string {
	exp := now.Add(ttl).Unix()
	payload := docID + "|" + strconv.Itoa(rev) + "|" + visibility + "|" + strconv.FormatInt(exp, 10)
	enc := base64.RawURLEncoding.EncodeToString([]byte(payload))
	sig := signRender(key, enc)
	return enc + "." + sig
}

// VerifyRenderTicket checks signature and expiration in constant time.
func VerifyRenderTicket(key []byte, ticket string, now time.Time) (RenderTicket, error) {
	enc, sig, ok := strings.Cut(ticket, ".")
	if !ok || enc == "" || sig == "" {
		return RenderTicket{}, errors.New("malformed render ticket")
	}
	want := signRender(key, enc)
	if subtle.ConstantTimeCompare([]byte(want), []byte(sig)) != 1 {
		return RenderTicket{}, errors.New("invalid render ticket signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return RenderTicket{}, errors.New("invalid render ticket payload")
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 4 {
		return RenderTicket{}, errors.New("invalid render ticket fields")
	}
	rev, err := strconv.Atoi(parts[1])
	if err != nil || rev < 1 {
		return RenderTicket{}, errors.New("invalid render ticket revision")
	}
	exp, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil {
		return RenderTicket{}, errors.New("invalid render ticket expiry")
	}
	expTime := time.Unix(exp, 0)
	if now.After(expTime) {
		return RenderTicket{}, errors.New("render ticket expired")
	}
	return RenderTicket{
		DocID:      parts[0],
		Rev:        rev,
		Visibility: parts[2],
		ExpiresAt:  expTime,
	}, nil
}

func signRender(key []byte, enc string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("render\x00" + enc))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
