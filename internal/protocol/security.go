package protocol

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// maxClockSkew is the maximum accepted difference between the message
// timestamp and the receiver's local clock.  Prevents replay attacks.
const maxClockSkew = 5 * time.Minute

// Sign computes an HMAC-SHA256 over the Envelope serialised with HMAC = ""
// and stores the hex result in env.HMAC.
//
// The signing procedure is:
//  1. Set env.HMAC = "" (field is omitted from JSON due to omitempty).
//  2. Marshal the struct to canonical JSON (Go marshals struct fields in
//     declaration order, making the output deterministic).
//  3. Compute HMAC-SHA256(secret, json_bytes).
//  4. Store hex(mac) in env.HMAC.
func Sign(env *Envelope, secret []byte) error {
	env.HMAC = ""
	data, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("sign: marshal: %w", err)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(data)
	env.HMAC = hex.EncodeToString(mac.Sum(nil))
	return nil
}

// Verify validates the HMAC signature and timestamp of an Envelope.
// It returns a non-nil error if:
//   - the signature is missing or does not match, or
//   - the message timestamp differs from local time by more than maxClockSkew.
//
// The envelope's HMAC field is restored to its original value before returning.
func Verify(env *Envelope, secret []byte) error {
	received := env.HMAC
	env.HMAC = ""
	data, err := json.Marshal(env)
	env.HMAC = received // always restore
	if err != nil {
		return fmt.Errorf("verify: marshal: %w", err)
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(data)
	expected := hex.EncodeToString(mac.Sum(nil))

	// Constant-time comparison; both strings are hex of the same fixed-length
	// HMAC output, so they are always the same byte length.
	if !hmac.Equal([]byte(received), []byte(expected)) {
		return errors.New("invalid message signature")
	}

	skew := time.Since(env.Timestamp)
	if skew < 0 {
		skew = -skew
	}
	if skew > maxClockSkew {
		return fmt.Errorf("message timestamp outside acceptable window (skew=%v)", skew)
	}
	return nil
}
