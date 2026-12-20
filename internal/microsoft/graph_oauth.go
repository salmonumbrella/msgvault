package microsoft

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/msgraph"
	"go.kenn.io/msgvault/internal/msmail"
	"golang.org/x/oauth2"
)

// Microsoft Graph delegated permission scopes for Teams ingestion.
const (
	scopeGraphChatRead       = "https://graph.microsoft.com/Chat.Read"
	scopeGraphChannelMessage = "https://graph.microsoft.com/ChannelMessage.Read.All"
	scopeGraphTeamReadBasic  = "https://graph.microsoft.com/Team.ReadBasic.All"
	scopeGraphChannelBasic   = "https://graph.microsoft.com/Channel.ReadBasic.All"
	scopeGraphUserRead       = "https://graph.microsoft.com/User.Read"
	scopeGraphUserReadBasic  = "https://graph.microsoft.com/User.ReadBasic.All"
	// Channel imports read the team roster (GET /teams/{id}/members) to
	// evaluate the participant threshold; Team.ReadBasic.All does not cover it.
	scopeGraphTeamMemberRead = "https://graph.microsoft.com/TeamMember.Read.All"
	// Private and shared channels carry their own membership, read via
	// GET /teams/{id}/channels/{id}/members.
	scopeGraphChannelMemberRead = "https://graph.microsoft.com/ChannelMember.Read.All"
	scopeGraphMailShared        = "https://graph.microsoft.com/Mail.Read.Shared"
	scopeGraphMailRead          = "https://graph.microsoft.com/Mail.Read"
	scopeGraphMailReadWrite     = "https://graph.microsoft.com/Mail.ReadWrite"
	scopeGraphContactsReadWrite = "https://graph.microsoft.com/Contacts.ReadWrite"
	scopeGraphCalendarsRead     = "https://graph.microsoft.com/Calendars.Read"
	// The mailbox time zone anchors all-day events and series without a zone.
	scopeGraphMailboxSettingsRead = "https://graph.microsoft.com/MailboxSettings.Read"
)

// GraphScopes returns the OAuth scopes requested for Microsoft Teams ingestion
// via the Graph API. Unlike the IMAP scopes, these are identical for personal
// and organizational accounts.
func GraphScopes() []string {
	return []string{
		scopeGraphChatRead, scopeGraphChannelMessage, scopeGraphTeamReadBasic,
		scopeGraphChannelBasic, scopeGraphUserRead, scopeGraphUserReadBasic,
		scopeGraphTeamMemberRead, scopeGraphChannelMemberRead,
		scopeOfflineAccess, "openid", scopeEmail, scopeProfile,
	}
}

// GraphMailScopes returns the OAuth scopes requested for mailbox ingestion via
// the Graph API.
func GraphMailScopes() []string {
	return []string{scopeGraphMailRead, scopeGraphUserRead, scopeOfflineAccess, "openid", scopeEmail, scopeProfile}
}

// GraphMailWriteScopes returns the mail scopes plus Mail.ReadWrite, which
// deletion needs. It keeps Mail.Read, so the sync manager still accepts a
// token granted with these scopes.
func GraphMailWriteScopes() []string {
	return append(GraphMailScopes(), scopeGraphMailReadWrite)
}

// GraphContactsScopes returns the OAuth scopes requested for two-way contact
// sync via the Graph API. CardDAV sync can publish at any time, so the write
// scope is requested at sign-in.
func GraphContactsScopes() []string {
	return []string{scopeGraphContactsReadWrite, scopeGraphUserRead, scopeOfflineAccess, "openid", scopeEmail, scopeProfile}
}

// GraphCalendarScopes returns the OAuth scopes requested for read-only
// calendar archiving via the Graph API.
func GraphCalendarScopes() []string {
	return []string{scopeGraphCalendarsRead, scopeGraphMailboxSettingsRead, scopeGraphUserRead, scopeOfflineAccess, "openid", scopeEmail, scopeProfile}
}

// GraphManager is a sibling of Manager that runs the same interactive browser
// auth-code flow but requests Microsoft Graph scopes and persists tokens under
// a "teams_" or "msmail_" filename prefix. It deliberately omits the IMAP scope-validation
// and IMAP-host logic of Manager.
//
// The heavy browser-flow and ID-token verification machinery is reused via an
// internal *Manager delegate; only token storage (filename prefix) and the
// scope set differ. This keeps Manager's external behavior unchanged.
type GraphManager struct {
	clientID            string
	tenantID            string
	redirectURI         string
	tokensDir           string
	logger              *slog.Logger
	deviceCode          bool
	deviceCodePresenter func(string, string, time.Time)

	// scopes, tokenPrefix and reauthCmd differ per capability: Teams or mail.
	// reauthCmd is a format string that takes the account email.
	scopes      []string
	tokenPrefix string
	reauthCmd   string

	// graphURL is the Graph API base used to confirm the signed-in mailbox.
	graphURL string

	// Test hooks, mirrored onto the internal delegate. See Manager.
	authorityURL    string
	browserFlowFn   func(ctx context.Context, email string, scopes []string) (*oauth2.Token, string, error)
	verifyIDTokenFn func(ctx context.Context, rawIDToken string) (*idTokenClaims, error)
}

// NewGraphManager constructs a GraphManager for Teams. An empty tenantID
// defaults to the multi-tenant "common" endpoint; a nil logger defaults to
// slog.Default().
func NewGraphManager(clientID, tenantID, redirectURI, tokensDir string, logger *slog.Logger) *GraphManager {
	m := newGraphManager(clientID, tenantID, redirectURI, tokensDir, logger)
	m.scopes, m.tokenPrefix, m.reauthCmd = GraphScopes(), "teams_", "msgvault add-teams %s"
	return m
}

// NewGraphMailManager constructs a GraphManager for mailbox ingestion. Its
// tokens are saved under an "msmail_" prefix, apart from the Teams tokens.
func NewGraphMailManager(clientID, tenantID, redirectURI, tokensDir string, logger *slog.Logger) *GraphManager {
	m := newGraphManager(clientID, tenantID, redirectURI, tokensDir, logger)
	m.scopes, m.tokenPrefix, m.reauthCmd = GraphMailScopes(), "msmail_", "msgvault add-o365 %s --graph"
	return m
}

// NewGraphContactsManager constructs a GraphManager for contact sync. Its
// tokens are saved under an "mscontacts_" prefix.
func NewGraphContactsManager(clientID, tenantID, redirectURI, tokensDir string, logger *slog.Logger) *GraphManager {
	m := newGraphManager(clientID, tenantID, redirectURI, tokensDir, logger)
	m.scopes, m.tokenPrefix, m.reauthCmd = GraphContactsScopes(), "mscontacts_", "msgvault carddav authorize-microsoft %s"
	return m
}

// NewGraphCalendarManager constructs a GraphManager for calendar archiving.
// Its tokens are saved under an "mscalendar_" prefix.
func NewGraphCalendarManager(clientID, tenantID, redirectURI, tokensDir string, logger *slog.Logger) *GraphManager {
	m := newGraphManager(clientID, tenantID, redirectURI, tokensDir, logger)
	m.scopes, m.tokenPrefix, m.reauthCmd = GraphCalendarScopes(), "mscalendar_", "msgvault add-calendar %s --microsoft"
	return m
}

// NewGraphMailWriteManager is NewGraphMailManager with GraphMailWriteScopes.
// It shares the "msmail_" token, so Authorize replaces the read-only grant.
func NewGraphMailWriteManager(clientID, tenantID, redirectURI, tokensDir string, logger *slog.Logger) *GraphManager {
	m := NewGraphMailManager(clientID, tenantID, redirectURI, tokensDir, logger)
	m.scopes = GraphMailWriteScopes()
	m.reauthCmd = "msgvault add-o365 %s --graph --mail-write"
	return m
}

func newGraphManager(clientID, tenantID, redirectURI, tokensDir string, logger *slog.Logger) *GraphManager {
	if tenantID == "" {
		tenantID = DefaultTenant
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &GraphManager{
		clientID:    clientID,
		tenantID:    tenantID,
		redirectURI: redirectURI,
		tokensDir:   tokensDir,
		logger:      logger,
		graphURL:    msgraph.GraphBaseURL,
	}
}

// UseDeviceCode makes Authorize sign in with a device code. See
// Manager.UseDeviceCode.
func (m *GraphManager) UseDeviceCode() {
	m.deviceCode = true
}

// UseDeviceCodePresenter sends the sign-in instructions to the caller.
func (m *GraphManager) UseDeviceCodePresenter(presenter func(string, string, time.Time)) {
	m.deviceCode = true
	m.deviceCodePresenter = presenter
}

// delegate builds an internal *Manager used only for its reusable browser-flow
// and ID-token verification logic. Token storage is handled by GraphManager
// itself (with its own prefix), so the delegate's tokensDir is irrelevant.
func (m *GraphManager) delegate() *Manager {
	return &Manager{
		clientID:            m.clientID,
		tenantID:            m.tenantID,
		redirectURI:         m.redirectURI,
		tokensDir:           m.tokensDir,
		logger:              m.logger,
		deviceCode:          m.deviceCode,
		deviceCodePresenter: m.deviceCodePresenter,
		authorityURL:        m.authorityURL,
		browserFlowFn:       m.browserFlowFn,
		verifyIDTokenFn:     m.verifyIDTokenFn,
	}
}

// TokenPath returns the on-disk location of the persisted Graph token for an
// account, namespaced with a "teams_" or "msmail_" prefix to keep it distinct
// from the IMAP Manager's "microsoft_" tokens.
func (m *GraphManager) TokenPath(email string) string {
	return filepath.Join(m.tokensDir, m.tokenPrefix+sanitizeEmail(email)+".json")
}

// Authorize verifies the signer and any saved shared mailbox before replacing
// the grant. Mail app changes use AuthorizeMail with the original binding.
func (m *GraphManager) Authorize(ctx context.Context, email string) error {
	if m.tokenPrefix == "msmail_" {
		return m.AuthorizeMail(ctx, email, "", "")
	}
	return m.authorize(ctx, email, tokenFile{})
}

// AuthorizePersonalMail recovers an account whose previous app was removed.
// Never infer a delegate from the replacement app's credentials.
func (m *GraphManager) AuthorizePersonalMail(ctx context.Context, email string) error {
	if strings.TrimSpace(email) == "" {
		return errors.New("mailbox address cannot be blank")
	}
	dst, err := m.loadTokenFile(email)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if dst != nil && dst.Delegate != "" {
		return fmt.Errorf("restore the original OAuth app for shared mailbox %s", email)
	}
	return m.authorize(ctx, email, tokenFile{})
}

// AuthorizeMail preserves the source's mailbox identity across app changes.
// currentDir is the existing source's token directory, empty for a new source.
func (m *GraphManager) AuthorizeMail(ctx context.Context, email, signIn, currentDir string) error {
	if strings.TrimSpace(email) == "" {
		return errors.New("mailbox address cannot be blank")
	}
	path := m.TokenPath(email)
	current := path
	if currentDir != "" {
		current = filepath.Join(currentDir, filepath.Base(path))
	}
	grant, err := readTokenFile(current)
	if errors.Is(err, os.ErrNotExist) {
		// A lost personal token can be replaced by verifying the mailbox as usual.
		// Without a prior grant we cannot safely switch an existing source to /users.
		if currentDir != "" && signIn != "" {
			return fmt.Errorf("restore the existing grant for %s before using --sign-in", email)
		}
		grant = &tokenFile{Delegate: signIn}
	} else if err != nil {
		return fmt.Errorf("restore the unreadable grant for %s: %w", email, err)
	}
	if signIn != "" && !strings.EqualFold(signIn, grant.Delegate) {
		return fmt.Errorf("--sign-in conflicts with the existing grant for %s", email)
	}
	if current != path {
		dst, err := readTokenFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("read destination grant for %s: %w", email, err)
		}
		if dst != nil && (!strings.EqualFold(dst.Delegate, grant.Delegate) || (grant.Delegate != "" && dst.TenantID != grant.TenantID)) {
			return fmt.Errorf("destination app has a conflicting grant for %s", email)
		}
	}
	return m.authorize(ctx, email, *grant)
}

func (m *GraphManager) requiredScopes(delegate string) ([]string, error) {
	if delegate == "" {
		return m.scopes, nil
	}
	if slices.Contains(m.scopes, scopeGraphMailReadWrite) {
		return nil, msmail.ErrSharedReadOnly
	}
	return append(GraphMailScopes(), scopeGraphMailShared), nil
}

func (m *GraphManager) authorize(ctx context.Context, email string, grant tokenFile) error {
	scopes, err := m.requiredScopes(grant.Delegate)
	if err != nil {
		return err
	}
	signer := email
	d := m.delegate()
	if grant.Delegate != "" {
		signer = grant.Delegate
		if grant.TenantID != "" {
			if d.tenantID != grant.TenantID {
				m.logger.Warn("Shared mailbox reauthorization requires the saved tenant, overriding the selected tenant", "mailbox", email, "selected", d.tenantID, "saved", grant.TenantID)
			}
			d.tenantID = grant.TenantID
		}
	}
	token, nonce, err := d.doBrowserFlow(ctx, signer, scopes)
	if err != nil {
		return err
	}
	_, claims, err := d.resolveTokenEmail(ctx, signer, token, nonce)
	if err != nil && claims != nil {
		err = m.confirmMailbox(ctx, signer, token.AccessToken, err)
		if err != nil {
			if grant.Delegate != "" {
				return fmt.Errorf("%w for shared mailbox %s; rerun the original command and sign in as %s", err, email, signer)
			}
			return fmt.Errorf("%w; run '%s' again and sign in to the account that owns %s", err, fmt.Sprintf(m.reauthCmd, email), signer)
		}
	}
	if err != nil {
		return err
	}
	if grant.Delegate == "" {
		return m.saveToken(email, token, scopes, claims.TenantID)
	}
	if grant.TenantID != "" && grant.TenantID != claims.TenantID {
		return fmt.Errorf("tenant changed for shared mailbox %s", email)
	}
	client := msmail.NewClient(m.graphURL, func(context.Context) (string, error) { return token.AccessToken, nil }, 0).ForMailbox(email)
	page, err := client.DeltaPage(ctx, client.DeltaStartURL("inbox"))
	if err == nil && page.NextLink == "" && page.DeltaLink == "" {
		err = errors.New("missing continuation or delta link")
	}
	if err != nil {
		return fmt.Errorf("%s cannot read Inbox delta for shared mailbox %s: %w", signer, email, err)
	}
	return saveTokenFile(m.tokensDir, m.TokenPath(email), tokenFile{Token: *token, Scopes: scopes, TenantID: claims.TenantID, Delegate: grant.Delegate})
}

// confirmMailbox accepts a sign-in name that differs from email when the
// signed-in user's Graph profile lists email as its mailbox or an alias.
func (m *GraphManager) confirmMailbox(ctx context.Context, email, accessToken string, identityErr error) error {
	client := msgraph.NewClient(m.graphURL, func(context.Context) (string, error) { return accessToken, nil }, 0)
	var me struct {
		Mail              string   `json:"mail"`
		UserPrincipalName string   `json:"userPrincipalName"`
		ProxyAddresses    []string `json:"proxyAddresses"`
	}
	if err := client.GetJSON(ctx, "/me?$select=mail,userPrincipalName,proxyAddresses", &me); err != nil {
		return fmt.Errorf("%w; could not confirm the signed-in mailbox: %w", identityErr, err)
	}
	addrs := []string{me.Mail, me.UserPrincipalName}
	for _, proxy := range me.ProxyAddresses {
		if len(proxy) > 5 && strings.EqualFold(proxy[:5], "smtp:") {
			addrs = append(addrs, proxy[5:])
		}
	}
	for _, addr := range addrs {
		if strings.EqualFold(addr, email) {
			return nil
		}
	}
	return identityErr
}

// TokenSource loads the persisted Graph token and returns a function yielding a
// fresh (auto-refreshed) access token. The returned function is safe for
// concurrent use. There is NO IMAP scope validation and NO IMAP-host logic.
//
// Token refresh HTTP requests run against context.Background so they are not
// cancelled if the caller's context expires between calls; each attempt is
// bounded by tokenRefreshTimeout.
func (m *GraphManager) TokenSource(ctx context.Context, email string) (func(context.Context) (string, error), error) {
	token, _, err := m.MailTokenSource(ctx, email)
	return token, err
}

// MailTokenSource returns the token and shared mailbox from the same grant.
// An empty mailbox selects the signed-in user's profile.
func (m *GraphManager) MailTokenSource(ctx context.Context, email string) (msgraph.TokenFunc, string, error) {
	tf, err := m.loadTokenFile(email)
	if err != nil {
		return nil, "", fmt.Errorf("no valid token for %s: %w", email, err)
	}

	want, err := m.requiredScopes(tf.Delegate)
	if err != nil {
		return nil, "", err
	}
	target := ""
	if tf.Delegate != "" {
		target = email
	}
	scopes := tf.Scopes
	if len(scopes) == 0 && target == "" {
		scopes = m.scopes
	} else if missing := missingGraphScopes(scopes, want); len(missing) > 0 {
		return nil, "", fmt.Errorf(
			"token for %s is missing Microsoft Graph scopes %s — run '%s' to re-authorize",
			email, strings.Join(missing, ", "), fmt.Sprintf(m.reauthCmd, email),
		)
	}

	refreshTenant := m.tenantID
	if tf.TenantID != "" {
		refreshTenant = tf.TenantID
	}
	oauthCfg := m.delegate().oauthConfigWithTenant(refreshTenant, scopes)
	// context.Background so refreshes outlive the caller's (sync-scoped) ctx.
	ts := oauthCfg.TokenSource(context.Background(), &tf.Token)
	return refreshingAccessToken(ts, tf, email, "Microsoft Graph", func(tok *oauth2.Token) error {
		updated := *tf
		updated.Token = *tok
		updated.Scopes = scopes
		return saveTokenFile(m.tokensDir, m.TokenPath(email), updated)
	}), target, nil
}

// HasScopes reports whether the saved token has the scopes needed at runtime.
func (m *GraphManager) HasScopes(email string) (bool, error) {
	tf, err := m.loadTokenFile(email)
	if err != nil {
		return false, err
	}
	want, err := m.requiredScopes(tf.Delegate)
	if err != nil {
		return false, err
	}
	return len(missingGraphScopes(tf.Scopes, want)) == 0, nil
}

// HasToken reports whether a persisted Graph token exists for the account.
func (m *GraphManager) HasToken(email string) bool {
	_, err := os.Stat(m.TokenPath(email))
	return err == nil
}

// DeleteToken removes the local Graph token file. Missing files are not an
// error. (Graph refresh tokens expire naturally; no remote revocation here.)
func (m *GraphManager) DeleteToken(email string) error {
	err := os.Remove(m.TokenPath(email))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// saveToken atomically persists the token in the same on-disk JSON format as
// the IMAP Manager (tokenFile), under the capability's filename prefix.
func (m *GraphManager) saveToken(email string, token *oauth2.Token, scopes []string, tenantID string) error {
	return saveTokenFile(m.tokensDir, m.TokenPath(email), tokenFile{Token: *token, Scopes: scopes, TenantID: tenantID})
}

func (m *GraphManager) loadTokenFile(email string) (*tokenFile, error) {
	return readTokenFile(m.TokenPath(email))
}

func missingGraphScopes(scopes, want []string) []string {
	have := make(map[string]struct{}, len(scopes))
	for _, scope := range scopes {
		have[scope] = struct{}{}
	}
	var missing []string
	for _, scope := range want {
		if scope == scopeProfile {
			continue // Profile supplies sign-in claims; existing grants can still sync.
		}
		if _, ok := have[scope]; !ok {
			missing = append(missing, scope)
		}
	}
	return missing
}
