package config

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMapGeocoderConfig(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct {
		url     string
		consent bool
		wantErr string
	}{
		{"", false, ""},
		{"https://geo.example/search", false, "geo.example"},
		{"http://geo.example", true, "geocoder_url"},
		{"http://8.8.8.8", true, "geocoder_url"},
		{"http://169.254.1.1", true, "geocoder_url"},
		{"ftp://localhost", true, "geocoder_url"},
		{"https://user@geo.example", true, "geocoder_url"},
		{"https://NOMINATIM.openstreetmap.org.:443", true, "personal data"},
		{"https://nominatim.osm.org", true, "nominatim.osm.org"},
		{"https://geo.example", true, ""},
		{"http://localhost", true, ""},
		{"http://[::1]", true, ""},
		{"http://192.168.2.3", true, ""},
	} {
		t.Run(tc.url, func(t *testing.T) {
			snapshot := ConfigFile{Path: filepath.Join(home, "config.toml"), Exists: true, Content: fmt.Appendf(nil, "[map]\ngeocoder_url = %q\ngeocoder_consent = %t\n", tc.url, tc.consent)}
			cfg, err := LoadConfigFile(snapshot, home)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				_, err = LoadClientConfigFile(snapshot, home)
				require.NoError(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.url, cfg.Map.GeocoderURL)
		})
	}
}
