package microsoft

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestGraphTokenPath(t *testing.T) {
	dir := filepath.Join("tmp", "tokens")
	m := NewGraphManager("", "", "", dir, nil)
	assert.Equal(t, filepath.Join(dir, "teams_user@example.com.json"), m.TokenPath("user@example.com"))
}

func TestNewGraphManager_DefaultsTenant(t *testing.T) {
	m := NewGraphManager("client", "", "", "tmp/tokens", nil)
	assert.Equal(t, DefaultTenant, m.tenantID, "tenantID should default to common")
	require.NotNil(t, m.logger, "logger should default")
}

func TestGraphManager_SaveLoadHasToken(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	m := NewGraphManager("client", "common", "", dir, slog.Default())

	assert.False(m.HasToken("user@example.com"), "HasToken false before save")

	token := &oauth2.Token{AccessToken: "a", RefreshToken: "r", TokenType: "Bearer"}
	require.NoError(m.saveToken("user@example.com", token, GraphScopes(), "tid-1"))

	assert.True(m.HasToken("user@example.com"), "HasToken true after save")

	tf, err := m.loadTokenFile("user@example.com")
	require.NoError(err)
	assert.Equal("a", tf.AccessToken, "AccessToken")
	assert.Equal("tid-1", tf.TenantID, "TenantID")
	assert.Contains(tf.Scopes, "https://graph.microsoft.com/Chat.Read", "Graph scope persisted")

	// The on-disk format must be loadable by the IMAP Manager's loader too.
	imap := &Manager{tokensDir: dir}
	imapTf, err := imap.loadTokenFile("user@example.com")
	require.Error(err, "IMAP Manager uses microsoft_ prefix, should not find teams_ file")
	_ = imapTf
}

func TestGraphManager_Authorize_PersistsGraphToken(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	m := NewGraphManager("test-client", "common", "", dir, slog.Default())
	m.verifyIDTokenFn = testVerifyFn

	var gotScopes []string
	m.browserFlowFn = func(_ context.Context, email string, scopes []string) (*oauth2.Token, string, error) {
		gotScopes = scopes
		idToken := makeIDToken(t, map[string]any{"email": email, "tid": "org-tid"})
		tok := (&oauth2.Token{AccessToken: "graph-access", RefreshToken: "graph-refresh", TokenType: "Bearer"}).
			WithExtra(map[string]any{"id_token": idToken})
		return tok, "test-nonce", nil
	}

	require.NoError(m.Authorize(t.Context(), "user@company.com"))

	// Graph scopes requested (no IMAP scope correction logic).
	assert.Contains(gotScopes, "https://graph.microsoft.com/Chat.Read", "requested Graph scope")
	assert.NotContains(gotScopes, ScopeIMAPOrg, "must not request IMAP scope")

	tf, err := m.loadTokenFile("user@company.com")
	require.NoError(err)
	assert.Equal("graph-access", tf.AccessToken, "AccessToken")
	assert.Equal("org-tid", tf.TenantID, "TenantID persisted")
	assert.Contains(tf.Scopes, "https://graph.microsoft.com/Chat.Read", "Graph scope persisted")
}

func TestGraphManager_Authorize_ConfirmsMailboxViaProfile(t *testing.T) {
	upn := map[string]any{"preferred_username": "jdoe@example.org", "tid": "org-tenant-id"}
	primary := map[string]any{"email": "j.doe@example.com", "tid": "org-tenant-id"}
	absent := map[string]any{"tid": "org-tenant-id"}
	for _, product := range []struct {
		name       string
		newManager func(string, string, string, string, *slog.Logger) *GraphManager
	}{
		{"mail", NewGraphMailManager},
		{"mail write", NewGraphMailWriteManager},
		{"teams", NewGraphManager},
		{"contacts", NewGraphContactsManager},
	} {
		t.Run(product.name, func(t *testing.T) {
			for _, tc := range []struct {
				name                  string
				claims                map[string]any
				status                int
				body                  string
				saved                 bool
				invalid, missingToken bool
			}{
				{name: "mail", claims: upn, status: http.StatusOK, body: `{"mail":"John@example.com","userPrincipalName":"jdoe@example.org"}`, saved: true},
				{name: "smtp alias", claims: upn, status: http.StatusOK, body: `{"mail":"j.doe@example.com","proxyAddresses":["SMTP:j.doe@example.com","smtp:JOHN@example.com"]}`, saved: true},
				{name: "primary email versus alias", claims: primary, status: http.StatusOK, body: `{"mail":"j.doe@example.com","proxyAddresses":["SMTP:j.doe@example.com","smtp:john@example.com"]}`, saved: true},
				{name: "absent identity fields", claims: absent, status: http.StatusOK, body: `{"mail":"john@example.com"}`, saved: true},
				{name: "other mailbox", claims: upn, status: http.StatusOK, body: `{"mail":"bob@example.com","userPrincipalName":"bob@example.org","proxyAddresses":["SMTP:bob@example.com"]}`},
				{name: "other primary email", claims: primary, status: http.StatusOK, body: `{"mail":"bob@example.com"}`},
				{name: "absent identity and other mailbox", claims: absent, status: http.StatusOK, body: `{"mail":"bob@example.com"}`},
				{name: "non smtp proxy", claims: primary, status: http.StatusOK, body: `{"proxyAddresses":["SIP:john@example.com"]}`},
				{name: "forbidden", claims: upn, status: http.StatusForbidden, body: `{"error":{"code":"Authorization_RequestDenied"}}`},
				{name: "absent identity and forbidden", claims: absent, status: http.StatusForbidden, body: `{}`},
				{name: "invalid token", claims: absent, status: http.StatusOK, body: `{"mail":"john@example.com"}`, invalid: true},
				{name: "missing token", status: http.StatusOK, body: `{"mail":"john@example.com"}`, missingToken: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var calls atomic.Int32
					srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						calls.Add(1)
						assert.Equal(t, "/me", r.URL.Path)
						assert.Equal(t, "mail,userPrincipalName,proxyAddresses", r.URL.Query().Get("$select"))
						assert.Equal(t, "Bearer new-access", r.Header.Get("Authorization"))
						w.WriteHeader(tc.status)
						_, _ = w.Write([]byte(tc.body))
					}))
					t.Cleanup(srv.Close)
					m := product.newManager("test-client", "common", "", t.TempDir(), slog.Default())
					m.graphURL = srv.URL
					m.verifyIDTokenFn = testVerifyFn
					invalid := errors.New("invalid ID token signature or nonce")
					if tc.invalid {
						m.verifyIDTokenFn = func(context.Context, string) (*idTokenClaims, error) {
							return &idTokenClaims{Email: "john@example.com"}, invalid
						}
					}
					m.browserFlowFn = func(_ context.Context, _ string, scopes []string) (*oauth2.Token, string, error) {
						assert.Contains(t, scopes, scopeProfile)
						tok := &oauth2.Token{AccessToken: "new-access", RefreshToken: "new-refresh", TokenType: "Bearer"}
						if !tc.missingToken {
							tok = tok.WithExtra(map[string]any{"id_token": makeScopedIDToken(t, tc.claims, scopes)})
						}
						return tok, "test-nonce", nil
					}
					old := &oauth2.Token{AccessToken: "old-access", RefreshToken: "old-refresh", TokenType: "Bearer"}
					require.NoError(t, m.saveToken("john@example.com", old, m.scopes, "old-tenant"))
					before, err := os.ReadFile(m.TokenPath("john@example.com"))
					require.NoError(t, err)

					err = m.Authorize(t.Context(), "john@example.com")
					if tc.saved {
						require.NoError(t, err)
						tf, err := m.loadTokenFile("john@example.com")
						require.NoError(t, err)
						assert.Equal(t, "new-access", tf.AccessToken)
						assert.Equal(t, "new-refresh", tf.RefreshToken)
						assert.Equal(t, "org-tenant-id", tf.TenantID)
					} else {
						require.Error(t, err)
						if tc.invalid {
							require.ErrorIs(t, err, invalid)
						} else if !tc.missingToken {
							assert.Contains(t, err.Error(), "sign in to the account that owns john@example.com")
							if tc.claims["email"] != nil || tc.claims["preferred_username"] != nil {
								var mismatch *TokenMismatchError
								require.ErrorAs(t, err, &mismatch)
							}
						}
						got, err := os.ReadFile(m.TokenPath("john@example.com"))
						require.NoError(t, err)
						assert.Equal(t, before, got, "existing credentials preserved")
					}
					wantCalls := int32(1)
					if tc.invalid || tc.missingToken {
						wantCalls = 0
					}
					assert.Equal(t, wantCalls, calls.Load())
				})
			}
		})
	}
}

func TestGraphManager_ExistingGrantWithoutProfile(t *testing.T) {
	for _, product := range []struct {
		name       string
		newManager func(string, string, string, string, *slog.Logger) *GraphManager
		permission string
	}{
		{"mail", NewGraphMailManager, scopeGraphMailRead},
		{"mail write", NewGraphMailWriteManager, scopeGraphMailReadWrite},
		{"teams", NewGraphManager, scopeGraphChatRead},
		{"contacts", NewGraphContactsManager, scopeGraphContactsReadWrite},
	} {
		t.Run(product.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			m := product.newManager("test-client", "common", "", t.TempDir(), nil)
			granted := slices.DeleteFunc(slices.Clone(m.scopes), func(scope string) bool { return scope == scopeProfile })
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.NoError(r.ParseForm())
				assert.Equal("refresh_token", r.Form.Get("grant_type"))
				assert.Equal("old-refresh", r.Form.Get("refresh_token"))
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"fresh-access","token_type":"Bearer","expires_in":3600,"refresh_token":"fresh-refresh"}`))
			}))
			t.Cleanup(srv.Close)
			m.authorityURL = srv.URL
			token := &oauth2.Token{AccessToken: "old-access", RefreshToken: "old-refresh", TokenType: "Bearer", Expiry: time.Now().Add(-time.Hour)}
			require.NoError(m.saveToken("user@example.com", token, granted, "org-tenant-id"))
			ok, err := m.HasScopes("user@example.com")
			require.NoError(err)
			assert.True(ok)
			source, err := m.TokenSource(t.Context(), "user@example.com")
			require.NoError(err)
			access, err := source(t.Context())
			require.NoError(err)
			assert.Equal("fresh-access", access)
			saved, err := m.loadTokenFile("user@example.com")
			require.NoError(err)
			assert.ElementsMatch(granted, saved.Scopes)
			assert.Equal("fresh-refresh", saved.RefreshToken)

			missingPermission := slices.DeleteFunc(slices.Clone(granted), func(scope string) bool { return scope == product.permission })
			require.NoError(m.saveToken("user@example.com", token, missingPermission, "org-tenant-id"))
			ok, err = m.HasScopes("user@example.com")
			require.NoError(err)
			assert.False(ok)
			_, err = m.TokenSource(t.Context(), "user@example.com")
			require.ErrorContains(err, product.permission)
		})
	}
}

func TestGraphManager_TokenSource_StaleGraphScopesReturnsError(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	m := NewGraphManager("test-client", "common", "", dir, slog.Default())

	token := &oauth2.Token{AccessToken: "graph-access", RefreshToken: "graph-refresh", TokenType: "Bearer"}
	oldScopes := []string{
		"https://graph.microsoft.com/Chat.Read",
		"https://graph.microsoft.com/ChannelMessage.Read.All",
		"https://graph.microsoft.com/Team.ReadBasic.All",
		"https://graph.microsoft.com/Channel.ReadBasic.All",
		"https://graph.microsoft.com/User.Read",
		scopeOfflineAccess,
		"openid",
		scopeEmail,
	}
	require.NoError(m.saveToken("user@company.com", token, oldScopes, "org-tid"))

	_, err := m.TokenSource(t.Context(), "user@company.com")
	require.Error(err, "expected stale Graph scope error")
	require.ErrorContains(err, "missing Microsoft Graph scopes")
	require.ErrorContains(err, "User.ReadBasic.All")
	require.ErrorContains(err, "msgvault add-teams user@company.com")
}

// TestGraphManager_TokenSource_MissingRosterScopesReturnsError covers tokens
// minted before channel imports read rosters. Without TeamMember.Read.All and
// ChannelMember.Read.All every roster fetch fails, and channel media then fails
// closed on every sync, so the account must be prompted to re-authorize rather
// than sync silently.
func TestGraphManager_TokenSource_MissingRosterScopesReturnsError(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	m := NewGraphManager("test-client", "common", "", dir, slog.Default())

	token := &oauth2.Token{AccessToken: "graph-access", RefreshToken: "graph-refresh", TokenType: "Bearer"}
	previouslyShippedScopes := []string{
		"https://graph.microsoft.com/Chat.Read",
		"https://graph.microsoft.com/ChannelMessage.Read.All",
		"https://graph.microsoft.com/Team.ReadBasic.All",
		"https://graph.microsoft.com/Channel.ReadBasic.All",
		"https://graph.microsoft.com/User.Read",
		"https://graph.microsoft.com/User.ReadBasic.All",
		scopeOfflineAccess,
		"openid",
		scopeEmail,
	}
	require.NoError(m.saveToken("user@company.com", token, previouslyShippedScopes, "org-tid"))

	_, err := m.TokenSource(t.Context(), "user@company.com")
	require.Error(err, "expected missing Graph scope error")
	require.ErrorContains(err, "missing Microsoft Graph scopes")
	require.ErrorContains(err, "TeamMember.Read.All")
	require.ErrorContains(err, "ChannelMember.Read.All")
	require.ErrorContains(err, "msgvault add-teams user@company.com")
}

func TestGraphManager_TokenSource_MissingToken(t *testing.T) {
	m := NewGraphManager("test-client", "common", "", t.TempDir(), slog.Default())
	_, err := m.TokenSource(t.Context(), "nobody@example.com")
	require.Error(t, err, "expected error for missing token")
	assert.ErrorContains(t, err, "no valid token")
}

func TestGraphManager_TokenSource_Concurrent(t *testing.T) {
	dir := t.TempDir()
	m := NewGraphManager("test-client", "common", "", dir, slog.Default())
	token := &oauth2.Token{AccessToken: "graph-access", RefreshToken: "graph-refresh", TokenType: "Bearer"}
	require.NoError(t, m.saveToken("user@company.com", token, GraphScopes(), "org-tid"))

	fn, err := m.TokenSource(t.Context(), "user@company.com")
	require.NoError(t, err)

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_, _ = fn(t.Context())
		})
	}
	wg.Wait()
}

// Each Graph product's token lives in its own file with its own scope set, so
// another product's token never satisfies it, and its re-authorization hint
// names its own command.
func TestGraphManager_SeparateTokenAndScopes(t *testing.T) {
	type newManager func(clientID, tenantID, redirectURI, tokensDir string, logger *slog.Logger) *GraphManager
	for _, tc := range []struct {
		name        string
		manager     newManager
		file        string
		other       newManager
		otherScopes []string
		// otherWorks checks that the other product's token still serves it.
		otherWorks bool
		// wrongScopes is a grant that lacks this product's scope.
		wrongScopes []string
		wantScope   string
		wantHint    string
	}{
		{
			name: "mail", manager: NewGraphMailManager, file: "msmail_user@company.com.json",
			other: NewGraphManager, otherScopes: GraphScopes(), otherWorks: true,
			wrongScopes: []string{"https://graph.microsoft.com/User.Read", scopeOfflineAccess, "openid", scopeEmail},
			wantScope:   "https://graph.microsoft.com/Mail.Read", wantHint: "msgvault add-o365 user@company.com --graph",
		},
		{
			name: "contacts", manager: NewGraphContactsManager, file: "mscontacts_user@company.com.json",
			other: NewGraphMailManager, otherScopes: GraphMailScopes(),
			wrongScopes: GraphMailScopes(),
			wantScope:   "https://graph.microsoft.com/Contacts.ReadWrite", wantHint: "msgvault carddav authorize-microsoft user@company.com",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			dir := t.TempDir()
			otherMgr := tc.other("test-client", "common", "", dir, slog.Default())
			mgr := tc.manager("test-client", "common", "", dir, slog.Default())
			assert.Equal(filepath.Join(dir, tc.file), mgr.TokenPath("user@company.com"))

			token := &oauth2.Token{AccessToken: "graph-access", RefreshToken: "graph-refresh", TokenType: "Bearer"}
			require.NoError(otherMgr.saveToken("user@company.com", token, tc.otherScopes, "org-tid"))
			if tc.otherWorks {
				_, err := otherMgr.TokenSource(t.Context(), "user@company.com")
				require.NoError(err)
			}
			assert.False(mgr.HasToken("user@company.com"))

			require.NoError(mgr.saveToken("user@company.com", token, tc.wrongScopes, "org-tid"))
			_, err := mgr.TokenSource(t.Context(), "user@company.com")
			require.ErrorContains(err, tc.wantScope)
			require.ErrorContains(err, tc.wantHint)
		})
	}
}

// The write manager shares the mail token. It refuses a read-only grant, and
// the sync manager still accepts the escalated one.
func TestGraphMailWriteManager_Scopes(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	dir := t.TempDir()
	readMgr := NewGraphMailManager("test-client", "common", "", dir, slog.Default())
	writeMgr := NewGraphMailWriteManager("test-client", "common", "", dir, slog.Default())
	assert.Equal(readMgr.TokenPath("user@company.com"), writeMgr.TokenPath("user@company.com"))

	token := &oauth2.Token{AccessToken: "graph-access", RefreshToken: "graph-refresh", TokenType: "Bearer"}
	require.NoError(readMgr.saveToken("user@company.com", token, GraphMailScopes(), "org-tid"))
	ok, err := writeMgr.HasScopes("user@company.com")
	require.NoError(err)
	assert.False(ok)
	_, err = writeMgr.TokenSource(t.Context(), "user@company.com")
	require.ErrorContains(err, "Mail.ReadWrite")
	require.ErrorContains(err, "--mail-write")

	require.NoError(writeMgr.saveToken("user@company.com", token, GraphMailWriteScopes(), "org-tid"))
	ok, err = writeMgr.HasScopes("user@company.com")
	require.NoError(err)
	assert.True(ok)
	_, err = writeMgr.TokenSource(t.Context(), "user@company.com")
	require.NoError(err)
	_, err = readMgr.TokenSource(t.Context(), "user@company.com")
	require.NoError(err)
}

func TestRefreshingAccessTokenPersistsToEachManagerFileAndNamesProduct(t *testing.T) {
	release := make(chan struct{})
	var stall atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if stall.Load() {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"fresh","token_type":"Bearer","expires_in":3600,"refresh_token":"r2"}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	imap := &Manager{clientID: "client", tenantID: DefaultTenant, tokensDir: t.TempDir(), logger: slog.Default(), authorityURL: srv.URL}
	graph := NewGraphManager("client", "common", "", t.TempDir(), slog.Default())
	graph.authorityURL = srv.URL
	expired := &oauth2.Token{AccessToken: "stale", RefreshToken: "r1", TokenType: "Bearer", Expiry: time.Now().Add(-time.Hour)}
	t.Run("legacy personal Graph mail", func(t *testing.T) {
		const email = "user@example.com"
		mail := NewGraphMailManager("client", "common", "", t.TempDir(), nil)
		mail.authorityURL = srv.URL
		require.NoError(t, mail.saveToken(email, expired, nil, ""))
		token, err := mail.TokenSource(t.Context(), email)
		require.NoError(t, err)
		_, err = token(t.Context())
		require.NoError(t, err)
		saved, err := mail.loadTokenFile(email)
		require.NoError(t, err)
		assert.Equal(t, GraphMailScopes(), saved.Scopes)
		ok, err := mail.HasScopes(email)
		require.NoError(t, err)
		assert.True(t, ok)
	})
	managers := []struct {
		product string
		path    string
		save    func() error
		source  func() (func(context.Context) (string, error), error)
	}{
		{"microsoft", imap.TokenPath("user@example.com"),
			func() error { return imap.saveToken("user@example.com", expired, nil, "") },
			func() (func(context.Context) (string, error), error) {
				return imap.TokenSource(t.Context(), "user@example.com")
			}},
		{"microsoft graph", graph.TokenPath("user@example.com"),
			func() error { return graph.saveToken("user@example.com", expired, GraphScopes(), "") },
			func() (func(context.Context) (string, error), error) {
				return graph.TokenSource(t.Context(), "user@example.com")
			}},
	}
	for _, manager := range managers {
		t.Run(manager.product, func(t *testing.T) {
			require := require.New(t)
			stall.Store(false)
			require.NoError(manager.save())
			tokenFn, err := manager.source()
			require.NoError(err)
			token, err := tokenFn(t.Context())
			require.NoError(err)
			assert.Equal(t, "fresh", token)
			saved, err := readTokenFile(manager.path)
			require.NoError(err)
			assert.Equal(t, "fresh", saved.AccessToken)

			stall.Store(true)
			previous := tokenRefreshTimeout
			tokenRefreshTimeout = 50 * time.Millisecond
			t.Cleanup(func() { tokenRefreshTimeout = previous })
			require.NoError(manager.save())
			tokenFn, err = manager.source()
			require.NoError(err)
			_, err = tokenFn(t.Context())
			require.ErrorContains(err, manager.product+" token refresh timed out")
			require.ErrorIs(err, context.DeadlineExceeded)
		})
	}
}

func TestGraphSharedMailAuthorization(t *testing.T) {
	const mailbox = "team@example.test"
	const signer = "alex@example.test"
	ctx := t.Context()
	mgr := NewGraphMailManager("client", "common", "", t.TempDir(), nil)
	mgr.verifyIDTokenFn = testVerifyFn
	actual := signer
	mgr.browserFlowFn = func(_ context.Context, hint string, scopes []string) (*oauth2.Token, string, error) {
		if hint == mailbox {
			assert.ElementsMatch(t, GraphMailScopes(), scopes)
		} else {
			assert.Equal(t, signer, hint)
			assert.ElementsMatch(t, append(GraphMailScopes(), scopeGraphMailShared), scopes)
		}
		id := makeIDToken(t, map[string]any{"email": actual, "tid": "org"})
		tok := (&oauth2.Token{AccessToken: "candidate", RefreshToken: "refresh", Expiry: time.Now().Add(time.Hour)}).WithExtra(map[string]any{"id_token": id})
		return tok, "", nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/org/oauth2/v2.0/token":
			_, _ = w.Write([]byte(`{"access_token":"fresh","token_type":"Bearer","expires_in":3600}`))
		case "/me":
			_, _ = w.Write([]byte(`{"mail":"alex@example.test"}`))
		case "/users/team@example.test/mailFolders/inbox/messages/delta":
			assert.Equal(t, "Bearer candidate", r.Header.Get("Authorization"))
			assert.Equal(t, "receivedDateTime,categories,isRead", r.URL.Query().Get("$select"))
			_, _ = w.Write([]byte(`{"value":[],"@odata.nextLink":"opaque"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	mgr.graphURL = srv.URL
	for _, blank := range []string{"", "   "} {
		require.ErrorContains(t, mgr.AuthorizeMail(ctx, blank, signer, nil), "cannot be blank")
		assert.NoFileExists(t, mgr.TokenPath(blank))
	}
	require.ErrorContains(t, mgr.Authorize(ctx, mailbox), "--sign-in")
	assert.NoFileExists(t, mgr.TokenPath(mailbox))
	t.Run("profile lookup failure", func(t *testing.T) {
		failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/me", r.URL.Path)
			http.NotFound(w, r)
		}))
		t.Cleanup(failed.Close)
		mgr.graphURL = failed.URL
		require.ErrorContains(t, mgr.AuthorizeMail(ctx, mailbox, signer, nil), "could not confirm the signed-in mailbox")
		assert.NoFileExists(t, mgr.TokenPath(mailbox))
	})
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/me", r.URL.Path)
		_, _ = w.Write([]byte(`{"mail":"team@example.test"}`))
	}))
	t.Cleanup(own.Close)
	mgr.graphURL = own.URL
	require.ErrorContains(t, mgr.AuthorizeMail(ctx, mailbox, signer, nil), "add-o365 "+mailbox+" --graph' without --sign-in")
	assert.NoFileExists(t, mgr.TokenPath(mailbox))
	mgr.graphURL = srv.URL
	require.NoError(t, mgr.AuthorizeMail(ctx, mailbox, signer, &mgr.tokensDir))
	require.NoError(t, os.WriteFile(mgr.TokenPath(mailbox), []byte("{"), 0600))
	require.NoError(t, mgr.AuthorizeMail(ctx, mailbox, signer, nil))
	original, err := os.ReadFile(mgr.TokenPath(mailbox))
	require.NoError(t, err)
	checkLegacy := func(raw []byte) {
		t.Helper()
		// Before shared mail, a missing scopes field meant a personal grant.
		var old struct {
			oauth2.Token

			Scopes []string `json:"scopes"`
		}
		require.NoError(t, json.Unmarshal(raw, &old))
		assert.Empty(t, old.AccessToken)
		assert.Empty(t, old.RefreshToken)
		require.NotEmpty(t, old.Scopes)
		assert.NotEmpty(t, missingGraphScopes(old.Scopes, GraphMailScopes()))
	}
	checkLegacy(original)
	for _, tc := range []struct {
		name, user, body string
		status           int
	}{
		{"wrong signer", "pat@example.test", `{"mail":"team@example.test"}`, 200},
		{"forbidden", signer, `{"error":{"code":"ErrorAccessDenied"}}`, 403},
		{"no link", signer, `{"value":[]}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			actual = tc.user
			failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/me" && tc.user == signer {
					_, _ = w.Write([]byte(`{"mail":"alex@example.test"}`))
					return
				}
				if tc.user != signer {
					assert.Equal(t, "/me", r.URL.Path)
				} else {
					assert.Equal(t, "/users/team@example.test/mailFolders/inbox/messages/delta", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(failed.Close)
			mgr.graphURL = failed.URL
			err := mgr.Authorize(ctx, mailbox)
			require.ErrorContains(t, err, signer)
			require.ErrorContains(t, err, mailbox)
			if tc.user != signer {
				require.ErrorContains(t, err, "rerun the original command and sign in as "+signer)
			}
			saved, err := os.ReadFile(mgr.TokenPath(mailbox))
			require.NoError(t, err)
			assert.Equal(t, original, saved)
		})
	}
	var warnings bytes.Buffer
	next := NewGraphMailManager("other", "override", "", t.TempDir(), slog.New(slog.NewTextHandler(&warnings, nil)))
	next.graphURL, next.authorityURL = srv.URL, srv.URL
	next.verifyIDTokenFn, next.browserFlowFn = testVerifyFn, mgr.browserFlowFn
	actual = signer
	require.ErrorContains(t, next.AuthorizeMail(ctx, mailbox, "pat@example.test", &mgr.tokensDir), "conflicts")
	require.NoError(t, next.AuthorizeMail(ctx, mailbox, "", &mgr.tokensDir))
	assert.Contains(t, warnings.String(), "requires the saved tenant")
	grant, err := next.loadTokenFile(mailbox)
	require.NoError(t, err)
	grant.Expiry = time.Now().Add(-time.Hour)
	require.NoError(t, saveTokenFile(next.tokensDir, next.TokenPath(mailbox), *grant))
	token, target, err := next.MailTokenSource(ctx, mailbox)
	require.NoError(t, err)
	assert.Equal(t, mailbox, target)
	access, err := token(ctx)
	require.NoError(t, err)
	assert.Equal(t, "fresh", access)
	grant, err = next.loadTokenFile(mailbox)
	require.NoError(t, err)
	assert.Equal(t, signer, grant.Delegate)
	assert.Equal(t, "org", grant.TenantID)
	assert.Equal(t, "fresh", grant.AccessToken)
	refreshed, err := os.ReadFile(next.TokenPath(mailbox))
	require.NoError(t, err)
	checkLegacy(refreshed)
	for _, invalid := range [][]byte{
		bytes.Replace(refreshed, []byte(sharedMailFormat), []byte("msmail-shared-v2"), 1),
		bytes.Replace(refreshed, []byte(signer), nil, 1),
		bytes.Replace(refreshed, []byte(scopeGraphMailShared), nil, 1),
	} {
		require.NoError(t, os.WriteFile(next.TokenPath(mailbox), invalid, 0600))
		_, err = next.TokenSource(ctx, mailbox)
		require.ErrorContains(t, err, "shared mail")
		require.ErrorContains(t, next.Authorize(ctx, mailbox), "sign in to the account that owns")
		after, err := os.ReadFile(next.TokenPath(mailbox))
		require.NoError(t, err)
		assert.Equal(t, invalid, after)
	}
	grant.Scopes = append(GraphMailWriteScopes(), scopeGraphMailShared)
	require.NoError(t, saveTokenFile(next.tokensDir, next.TokenPath(mailbox), *grant))
	require.ErrorContains(t, next.AuthorizeMail(ctx, mailbox, "", new(string)), "restore the original")
	write := NewGraphMailWriteManager("other", "common", "", next.tokensDir, nil)
	write.browserFlowFn = func(context.Context, string, []string) (*oauth2.Token, string, error) {
		assert.Fail(t, "unexpected consent")
		return nil, "", nil
	}
	require.ErrorContains(t, write.Authorize(ctx, mailbox), "read-only")
	_, err = write.HasScopes(mailbox)
	require.ErrorContains(t, err, "read-only")
	_, err = write.TokenSource(ctx, mailbox)
	require.ErrorContains(t, err, "read-only")
	require.ErrorContains(t, next.AuthorizeMail(ctx, mailbox, "", new(t.TempDir())), "conflicting grant")
}
