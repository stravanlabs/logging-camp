// Package license reads Logging Camp license keys. There are two sorts. Keys
// made by hand are a short signed text, which a server can check with no
// internet access. Bought keys are checked with Polar; see polar.go.
package license

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// FreeHosts is how many machines may run the agent without a key.
const FreeHosts = 3

// PublicKey checks that a handmade key was signed by the maintainer. The private half
// never goes in this repository; see cmd/licensekey.
const PublicKey = "82pw6935k2OnkccrOm6nfMWnMYqLCmqhaEcK/Ax8jTY="

// Kinds of license. They all work the same; the dashboard shows which it is.
const (
	Company    = "company"
	Personal   = "personal"
	OpenSource = "open-source"
)

var Kinds = []string{Company, Personal, OpenSource}

// prefix marks the format, so a later format can be told apart.
const prefix = "lc1"

const dateFormat = "2006-01-02"

// License is what a key says. Dates look like 2026-12-29.
type License struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Issued string `json:"issued"`
	// UpdatesUntil is the last day of updates. The key works for good in
	// every version released on or before it.
	UpdatesUntil string `json:"updates_until"`
}

// Covers reports whether the key works in a version released on the given
// day. A build that doesn't know its day, such as one from "go run", is
// covered.
func (l License) Covers(released string) bool {
	return released == "" || released <= l.UpdatesUntil
}

func (l License) validate() error {
	if strings.TrimSpace(l.Name) == "" {
		return errors.New("license: no name")
	}
	if !slices.Contains(Kinds, l.Kind) {
		return fmt.Errorf("license: kind %q is not one of %s", l.Kind, strings.Join(Kinds, ", "))
	}
	for _, d := range []string{l.Issued, l.UpdatesUntil} {
		if _, err := time.Parse(dateFormat, d); err != nil {
			return fmt.Errorf("license: %q is not a date like 2026-12-29", d)
		}
	}
	return nil
}

// Sign makes the key for l.
func Sign(priv ed25519.PrivateKey, l License) (string, error) {
	if err := l.validate(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	body := prefix + "." + base64.RawURLEncoding.EncodeToString(raw)
	sig := ed25519.Sign(priv, []byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

var errBadKey = errors.New("this isn't a valid Logging Camp license key. Check that all of it was copied")

// Parse reads a key and checks its signature.
func Parse(key string) (License, error) {
	pub, err := base64.StdEncoding.DecodeString(PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return License{}, errors.New("this build can't check license keys: it has no public key")
	}
	return ParseWith(pub, key)
}

// ParseWith is Parse with another public key.
func ParseWith(pub ed25519.PublicKey, key string) (License, error) {
	key = Clean(key)
	body, sig64, ok := cutLast(key, ".")
	if !ok {
		return License{}, errBadKey
	}
	sig, err := base64.RawURLEncoding.DecodeString(sig64)
	if err != nil || !ed25519.Verify(pub, []byte(body), sig) {
		return License{}, errBadKey
	}
	raw64, ok := strings.CutPrefix(body, prefix+".")
	if !ok {
		return License{}, errBadKey
	}
	raw, err := base64.RawURLEncoding.DecodeString(raw64)
	if err != nil {
		return License{}, errBadKey
	}
	var l License
	if err := json.Unmarshal(raw, &l); err != nil {
		return License{}, errBadKey
	}
	return l, l.validate()
}

func cutLast(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}
