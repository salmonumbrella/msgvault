package config

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBeeperDocbankConfigDefersURLValidation(t *testing.T) {
	t.Setenv("MSGVAULT_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("[integrations.docbank]\nenabled = true\nurl = \"invalid\"\n"), 0o600))
	_, err := Load(path, "")
	require.NoError(t, err)
}

func TestBeeperDocbankConfig(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	t.Setenv("MSGVAULT_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `[integrations.docbank]
enabled = true
url = "http://127.0.0.1:8080"
api_key_env = "DOCBANK_TEST_KEY"
all_sources_upload_consent = true
attachment_upload_consent = true
attachment_folder = "/msgvault/files"
attachment_search_profile = "existing-profile"
asr_profile = "voice-asr"
document_profile = " supplied-transcript "
reference_consent = true
reference_origins = ["https://cap.example.test"]
`
	require.NoError(os.WriteFile(path, []byte(content), 0o600))

	cfg, err := Load(path, "")
	require.NoError(err)
	assert.Equal(DocbankIntegrationConfig{
		Enabled: true, URL: "http://127.0.0.1:8080",
		APIKeyEnv: "DOCBANK_TEST_KEY", AllSourcesUploadConsent: true, ASRProfile: "voice-asr",
		AttachmentUploadConsent: true, AttachmentFolder: "/msgvault/files", DocumentProfile: "supplied-transcript", AttachmentSearchProfile: "existing-profile",
		ReferenceConsent: true, ReferenceOrigins: []string{"https://cap.example.test"},
	}, cfg.Integrations.Docbank)
	require.NoError(os.WriteFile(path, []byte("[integrations.docbank]\nreference_origins = [\"https://cap.example.test\", \"https://example.test/s/private-token\"]\n"), 0o600))
	_, err = Load(path, "")
	require.Error(err)
	assert.Contains(err.Error(), "reference_origins[2]: invalid origin")
	assert.NotContains(err.Error(), "private-token")
}

func TestBeeperDocbankConfigRejectsReservedSuppliedTranscriptProfile(t *testing.T) {
	t.Setenv("MSGVAULT_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `[integrations.docbank]
enabled = true
url = "http://127.0.0.1:8080"
api_key_env = "DOCBANK_TEST_KEY"
all_sources_upload_consent = true
asr_profile = " supplied-transcript "
`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	_, err := Load(path, "")
	require.ErrorContains(t, err, "reserved for supplied transcript input")
}

func TestBeeperDocbankConfigDefaultsDisabled(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	t.Setenv("MSGVAULT_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(os.WriteFile(path, []byte(""), 0o600))

	cfg, err := Load(path, "")
	require.NoError(err)
	assert.False(cfg.Integrations.Docbank.Enabled)
	assert.False(cfg.Integrations.Docbank.AllSourcesUploadConsent)
	assert.Equal("/msgvault", cfg.Integrations.Docbank.MirrorFolder())
}

func TestDocbankAttachmentMirrorConfigValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		config    DocbankIntegrationConfig
		wantError string
	}{
		{name: "defaults"},
		{name: "root folder", config: DocbankIntegrationConfig{AttachmentFolder: "/"}},
		{name: "relative folder", config: DocbankIntegrationConfig{AttachmentFolder: "msgvault"}, wantError: "attachment_folder"},
		{name: "unclean folder", config: DocbankIntegrationConfig{AttachmentFolder: "/msgvault/../files"}, wantError: "attachment_folder"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require := require.New(t)
			err := tc.config.validate()
			if tc.wantError != "" {
				require.ErrorContains(err, tc.wantError)
				return
			}
			require.NoError(err)
		})
	}
}

func TestDocbankDestinationIdentity(t *testing.T) {
	original := "http://docbank:8485/"
	cfg := DocbankIntegrationConfig{URL: "https://new.example.test", DestinationURL: &original}
	require.NoError(t, cfg.validate())
	assert.Equal(t, original, cfg.DestinationIdentity())
	cfg.DestinationURL = nil
	assert.Equal(t, cfg.URL, cfg.DestinationIdentity())
	for _, invalid := range []string{"", " ", "ftp://example.test", "http://user@example.test"} {
		cfg.DestinationURL = &invalid
		err := cfg.validate()
		require.Error(t, err)
		if strings.Contains(invalid, "user@") {
			assert.NotContains(t, err.Error(), invalid)
		}
	}
}

func TestDocbankDestinationURLTOMLRoundTrip(t *testing.T) {
	t.Setenv("MSGVAULT_HOME", t.TempDir())
	file := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(file, []byte("[integrations.docbank]\nurl = \"https://new.example.test\"\ndestination_url = \"http://127.0.0.1:8487\"\n"), 0o600))
	cfg, err := Load(file, "")
	require.NoError(t, err)
	require.NotNil(t, cfg.Integrations.Docbank.DestinationURL)
	assert.Equal(t, "http://127.0.0.1:8487", cfg.Integrations.Docbank.DestinationIdentity())
	var encoded bytes.Buffer
	require.NoError(t, toml.NewEncoder(&encoded).Encode(cfg.Integrations.Docbank))
	var decoded DocbankIntegrationConfig
	_, err = toml.Decode(encoded.String(), &decoded)
	require.NoError(t, err)
	require.NotNil(t, decoded.DestinationURL)
	assert.Equal(t, cfg.Integrations.Docbank.DestinationIdentity(), decoded.DestinationIdentity())
	require.NoError(t, os.WriteFile(file, []byte("[integrations.docbank]\ndestination_url = \"\"\n"), 0o600))
	_, err = Load(file, "")
	require.Error(t, err)
}
