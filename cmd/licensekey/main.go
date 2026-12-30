// Command licensekey makes Logging Camp license keys. It's a tool for the
// maintainer and isn't part of any release: signing needs a private key,
// which stays out of this repository.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stravanlabs/logging-camp/internal/license"
)

const usage = `Make Logging Camp license keys.

Usage:
  licensekey init                                create the private signing key, once
  licensekey new --name "Acme" [--kind company]  make a license key
  licensekey show KEY                            read a license key

Kinds are company, personal and open-source. A key covers a year of updates
unless --until says otherwise, such as --until 2028-06-30.

The signing key is kept in ~/.config/loggingcamp/license-signing.key, or in
the file named by LOGGINGCAMP_SIGNING_KEY. Back it up somewhere safe. Without
it you can't make keys that existing versions accept, and anyone who has it
can make their own.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "init":
		err = initKey()
	case "new":
		err = newLicense(os.Args[2:])
	case "show":
		err = show(strings.Join(os.Args[2:], ""))
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "licensekey:", err)
		os.Exit(1)
	}
}

func keyPath() (string, error) {
	if p := os.Getenv("LOGGINGCAMP_SIGNING_KEY"); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "loggingcamp", "license-signing.key"), nil
}

func publicOf(priv ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey))
}

// initKey writes a new private key and prints only its public half.
func initKey() error {
	path, err := keyPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	// O_EXCL: replacing the key would strand every license made with it.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, base64.StdEncoding.EncodeToString(priv.Seed()))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	fmt.Printf("Wrote the private signing key to %s. Back it up.\n\nSet PublicKey in internal/license/license.go to:\n%s\n", path, publicOf(priv))
	return nil
}

func newLicense(args []string) error {
	now := time.Now()
	fs := flag.NewFlagSet("new", flag.ExitOnError)
	name := fs.String("name", "", "who the license is for, shown on their dashboard")
	kind := fs.String("kind", license.Company, strings.Join(license.Kinds, ", "))
	until := fs.String("until", now.AddDate(1, 0, 0).Format(time.DateOnly), "last day of updates")
	fs.Parse(args)

	path, err := keyPath()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("can't read the signing key: %w", err)
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("%s doesn't hold a signing key", path)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	if publicOf(priv) != license.PublicKey {
		return fmt.Errorf("the signing key in %s doesn't match PublicKey in internal/license/license.go, so servers would refuse this license", path)
	}
	id := make([]byte, 6)
	rand.Read(id)
	key, err := license.Sign(priv, license.License{
		ID: hex.EncodeToString(id), Name: strings.TrimSpace(*name), Kind: *kind,
		Issued: now.Format(time.DateOnly), UpdatesUntil: *until,
	})
	if err != nil {
		return err
	}
	fmt.Println(key)
	return nil
}

func show(key string) error {
	l, err := license.Parse(key)
	if err != nil {
		return err
	}
	fmt.Printf("ID:             %s\nName:           %s\nKind:           %s\nIssued:         %s\nUpdates until:  %s\n", l.ID, l.Name, l.Kind, l.Issued, l.UpdatesUntil)
	return nil
}
