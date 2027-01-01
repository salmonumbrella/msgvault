package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"go.kenn.io/kit/embedconfig"
	"golang.org/x/net/idna"
)

type MapConfig struct {
	GeocoderURL     string `toml:"geocoder_url"`
	GeocoderConsent bool   `toml:"geocoder_consent"`
}

func (m *MapConfig) validate() error {
	raw := strings.TrimSpace(m.GeocoderURL)
	if raw == "" {
		m.GeocoderURL = ""
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("[map] geocoder_url is not a valid URL")
	}
	endpoint, err := embedconfig.CanonicalEndpoint(raw, net.ParseIP(u.Hostname()).IsPrivate())
	if err != nil {
		return errors.New("[map] geocoder_url must start with https://, or with http:// for localhost or a private IP address, and must not contain a user name, password, query or fragment")
	}
	host, err := idna.Lookup.ToASCII(u.Hostname())
	if err == nil && strings.TrimRight(host, ".") == "nominatim.openstreetmap.org" {
		return errors.New("[map] nominatim.openstreetmap.org asks users not to send personal data; choose a private Nominatim or a provider that permits it")
	}
	if !m.GeocoderConsent {
		return fmt.Errorf("[map] geocoder_url sends saved people's postal addresses to %s; set geocoder_consent = true to allow it", u.Host)
	}
	m.GeocoderURL = endpoint
	return nil
}

func (m *MapConfig) GeocoderHost() string {
	if !m.GeocoderConsent {
		return ""
	}
	u, err := url.Parse(m.GeocoderURL)
	if err != nil {
		return ""
	}
	return u.Host
}
