package license

import (
	"crypto/ed25519"
	"strings"
	"testing"
)

func testKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

var acme = License{ID: "a1", Name: "Acme & Søns", Kind: Company, Issued: "2026-12-29", UpdatesUntil: "2027-12-29"}

func TestSignAndParse(t *testing.T) {
	pub, priv := testKey(t)
	key, err := Sign(priv, acme)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseWith(pub, key); err != nil || got != acme {
		t.Errorf("ParseWith = %+v, %v", got, err)
	}
	// An email app may wrap the key.
	if got, err := ParseWith(pub, " "+key[:40]+"\r\n  "+key[40:]+"\n"); err != nil || got != acme {
		t.Errorf("wrapped key = %+v, %v", got, err)
	}
}

func TestParseRefusesBadKeys(t *testing.T) {
	pub, priv := testKey(t)
	otherPub, otherPriv := testKey(t)
	key, _ := Sign(priv, acme)
	forged, _ := Sign(otherPriv, acme)
	longer := acme
	longer.UpdatesUntil = "2099-01-01"
	longerKey, _ := Sign(otherPriv, longer)
	parts, longerParts := strings.Split(key, "."), strings.Split(longerKey, ".")

	for name, k := range map[string]string{
		"empty":                       "",
		"nonsense":                    "hello",
		"dots only":                   "..",
		"cut short":                   key[:len(key)-6],
		"signed by someone else":      forged,
		"our signature on other text": parts[0] + "." + longerParts[1] + "." + parts[2],
		"no signature":                parts[0] + "." + parts[1] + ".",
		"another format":              "lc2." + parts[1] + "." + parts[2],
	} {
		if l, err := ParseWith(pub, k); err == nil {
			t.Errorf("%s: accepted as %+v", name, l)
		}
	}
	if _, err := ParseWith(otherPub, key); err == nil {
		t.Error("accepted under another public key")
	}
}

func TestSignRefusesIncomplete(t *testing.T) {
	_, priv := testKey(t)
	for name, change := range map[string]func(*License){
		"no name":  func(l *License) { l.Name = " " },
		"bad kind": func(l *License) { l.Kind = "enterprise" },
		"no end":   func(l *License) { l.UpdatesUntil = "" },
		"bad date": func(l *License) { l.UpdatesUntil = "29/12/2027" },
	} {
		l := acme
		change(&l)
		if _, err := Sign(priv, l); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
}

func TestCovers(t *testing.T) {
	for released, want := range map[string]bool{
		"":           true, // a build that doesn't know its day
		"2026-01-01": true, // older than the key
		"2027-12-29": true, // the last day
		"2027-12-30": false,
	} {
		if got := acme.Covers(released); got != want {
			t.Errorf("Covers(%q) = %v, want %v", released, got, want)
		}
	}
}

// The public key in the source must be usable, or no customer's key works.
func TestPublicKeyIsSet(t *testing.T) {
	if _, err := Parse("x"); err != errBadKey {
		t.Errorf("Parse with the built-in public key: %v", err)
	}
}
