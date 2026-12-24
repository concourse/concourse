package flag

import (
	"fmt"
	"net/url"
	"strings"
)

// DexClient is the value of an --add-client entry, which has the form
// CLIENT_ID:CLIENT_SECRET[:REDIRECT_URI]. The client ID is parsed by
// go-flags as the map key; this type parses the CLIENT_SECRET[:REDIRECT_URI]
// remainder.
//
// When RedirectURI is empty the client uses Concourse's default
// /sky/callback redirect URI.
type DexClient struct {
	Secret      string
	RedirectURI string
}

var redirectURISchemeSeparators = []string{":https://", ":http://"}

// UnmarshalFlag splits off an optional redirect URI from the client secret.
//
// Client secrets may already contain colons, so splitting naively on ':'
// would change how existing configurations are parsed. Instead, the redirect
// URI is only recognized when the remainder contains ":http://" or
// ":https://"; everything before the first such occurrence is the secret.
func (c *DexClient) UnmarshalFlag(value string) error {
	idx := redirectURIIndex(value)
	if idx < 0 {
		c.Secret = value
		c.RedirectURI = ""
		return nil
	}

	redirectURI := value[idx+1:]
	if err := validateRedirectURI(redirectURI); err != nil {
		return err
	}

	c.Secret = value[:idx]
	c.RedirectURI = redirectURI
	return nil
}

func redirectURIIndex(value string) int {
	lower := strings.ToLower(value)
	idx := -1
	for _, sep := range redirectURISchemeSeparators {
		if i := strings.Index(lower, sep); i >= 0 && (idx < 0 || i < idx) {
			idx = i
		}
	}
	return idx
}

func validateRedirectURI(redirectURI string) error {
	parsed, err := url.Parse(redirectURI)
	if err != nil {
		return fmt.Errorf("invalid redirect URI %q: %w", redirectURI, err)
	}

	if parsed.Host == "" {
		return fmt.Errorf("invalid redirect URI %q: must include a host", redirectURI)
	}

	// RFC 6749 section 3.1.2: the redirection endpoint URI MUST NOT include
	// a fragment component.
	if parsed.Fragment != "" || strings.Contains(redirectURI, "#") {
		return fmt.Errorf("invalid redirect URI %q: must not include a fragment", redirectURI)
	}

	return nil
}
