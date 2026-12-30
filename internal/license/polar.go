package license

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Bought keys come from Polar, the payment service, which makes one for each
// sale. Only Polar can tell whether such a key is real, so the server asks it.
// These are variables so that a test build can use Polar's sandbox:
//
//	go build -ldflags "-X .../internal/license.polarAPI=https://sandbox-api.polar.sh -X .../internal/license.polarOrganization=..."
var (
	polarAPI = "https://api.polar.sh"
	// polarOrganization is the seller's ID at Polar. It isn't a secret.
	polarOrganization = "ed361d49-df57-4b80-bf8b-754962c71c8f"
)

// boughtKey is the shape of a Polar key with our prefix. Anything else is
// never sent, in case someone pastes another secret by mistake.
var boughtKey = regexp.MustCompile(`^LCAMP-[A-Za-z0-9-]{16,80}$`)

// Clean removes white space that email and chat apps add to long lines.
func Clean(key string) string { return strings.Join(strings.Fields(key), "") }

// IsBought reports whether the key is one that Polar must check.
func IsBought(key string) bool { return boughtKey.MatchString(Clean(key)) }

// ErrUnknownKey means Polar answered, and doesn't accept the key.
var ErrUnknownKey = errors.New("Polar doesn't accept this license key. Check that all of it was copied. A refunded or replaced key stops working too")

// Polar checks bought keys.
type Polar struct {
	API          string
	Organization string
	Client       *http.Client
}

// NewPolar returns the checker for keys sold by the maintainer.
func NewPolar() Polar {
	return Polar{API: polarAPI, Organization: polarOrganization, Client: &http.Client{Timeout: 15 * time.Second}}
}

// Check asks Polar about a key. It sends the key and nothing about this
// server. A license runs for a year from the day it was bought. Any error
// other than ErrUnknownKey says nothing about the key, and may pass.
func (p Polar) Check(ctx context.Context, key string) (License, error) {
	if p.Organization == "" {
		return License{}, errors.New("this build can't check bought license keys: it has no Polar organization")
	}
	body, err := json.Marshal(map[string]string{"key": Clean(key), "organization_id": p.Organization})
	if err != nil {
		return License{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.API+"/v1/customer-portal/license-keys/validate", bytes.NewReader(body))
	if err != nil {
		return License{}, err
	}
	// No Polar-Version header, on purpose. Polar removes each version after
	// about nine months, and people run a release for longer than that.
	// Without the header it uses its current version.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "loggingcamp-server")
	resp, err := p.Client.Do(req)
	if err != nil {
		return License{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return License{}, err
	}
	var a struct {
		Error          string    `json:"error"`
		ID             string    `json:"id"`
		CreatedAt      time.Time `json:"created_at"`
		OrganizationID string    `json:"organization_id"`
		Status         string    `json:"status"`
		Customer       struct {
			Name        string `json:"name"`
			BillingName string `json:"billing_name"`
		} `json:"customer"`
	}
	jsonErr := json.Unmarshal(raw, &a)
	switch {
	// A 404 alone could come from a proxy, or from an address that Polar
	// has moved. Only this answer is about the key.
	case resp.StatusCode == http.StatusNotFound && a.Error == "ResourceNotFound":
		return License{}, ErrUnknownKey
	case resp.StatusCode != http.StatusOK:
		return License{}, fmt.Errorf("Polar answered %s", resp.Status)
	case jsonErr != nil || a.CreatedAt.IsZero() || a.OrganizationID != p.Organization || a.Status != "granted":
		return License{}, errors.New("Polar's answer wasn't understood")
	}
	name := strings.TrimSpace(a.Customer.BillingName)
	if name == "" {
		name = strings.TrimSpace(a.Customer.Name)
	}
	bought := a.CreatedAt.UTC()
	return License{
		ID: a.ID, Name: name, Kind: Company,
		Issued: bought.Format(dateFormat), UpdatesUntil: bought.AddDate(1, 0, 0).Format(dateFormat),
	}, nil
}
