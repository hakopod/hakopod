package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hakopod/hakopod/internal/store"
	"golang.org/x/oauth2"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func (s *Server) oauthConfig(provider string) (*oauth2.Config, error) {
	c := &oauth2.Config{RedirectURL: strings.TrimSuffix(s.Auth.PublicURL, "/") + "/api/v1/auth/oauth/" + provider + "/callback"}
	switch provider {
	case "github":
		c.ClientID = s.Auth.GitHubClientID
		c.ClientSecret = s.Auth.GitHubClientSecret
		c.Endpoint = oauth2.Endpoint{AuthURL: "https://github.com/login/oauth/authorize", TokenURL: "https://github.com/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams}
		c.Scopes = []string{"read:user", "user:email"}
		if s.Auth.GitHubAuthURL != "" {
			c.Endpoint.AuthURL = s.Auth.GitHubAuthURL
		}
		if s.Auth.GitHubTokenURL != "" {
			c.Endpoint.TokenURL = s.Auth.GitHubTokenURL
		}
	case "google":
		c.ClientID = s.Auth.GoogleClientID
		c.ClientSecret = s.Auth.GoogleClientSecret
		c.Endpoint = oauth2.Endpoint{AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token", AuthStyle: oauth2.AuthStyleInParams}
		c.Scopes = []string{"openid", "email", "profile"}
		if s.Auth.GoogleAuthURL != "" {
			c.Endpoint.AuthURL = s.Auth.GoogleAuthURL
		}
		if s.Auth.GoogleTokenURL != "" {
			c.Endpoint.TokenURL = s.Auth.GoogleTokenURL
		}
	case "gitlab":
		c.ClientID = s.Auth.GitLabClientID
		c.ClientSecret = s.Auth.GitLabClientSecret
		c.Endpoint = oauth2.Endpoint{AuthURL: "https://gitlab.com/oauth/authorize", TokenURL: "https://gitlab.com/oauth/token", AuthStyle: oauth2.AuthStyleInParams}
		c.Scopes = []string{"openid", "email", "profile"}
		if s.Auth.GitLabAuthURL != "" {
			c.Endpoint.AuthURL = s.Auth.GitLabAuthURL
		}
		if s.Auth.GitLabTokenURL != "" {
			c.Endpoint.TokenURL = s.Auth.GitLabTokenURL
		}
	default:
		return nil, store.ErrInput
	}
	u, err := url.Parse(s.Auth.PublicURL)
	if err != nil || u.Host == "" || c.ClientID == "" || c.ClientSecret == "" {
		return c, fmt.Errorf("%w: identity provider is not configured", store.ErrInput)
	}
	return c, nil
}

// oauthAuthorization begins one provider round trip. The state holds what the
// callback may do, and the cookie ties the callback to this browser.
func (s *Server) oauthAuthorization(w http.ResponseWriter, r *http.Request, provider string, config *oauth2.Config, settings loginProvider, pending map[string]string) (string, error) {
	verifier := oauth2.GenerateVerifier()
	binding := store.NewID() + store.NewID()
	pending["provider"], pending["verifier"], pending["binding"], pending["nonce"], pending["fingerprint"] = provider, verifier, binding, binding, providerFingerprint(settings)
	state, err := s.Store.NewChallenge(r.Context(), "oauth", pending, 5*time.Minute)
	if err != nil {
		return "", err
	}
	http.SetCookie(w, &http.Cookie{Name: "hakopod_oauth", Value: binding, Path: "/", HttpOnly: true, Secure: strings.HasPrefix(s.Auth.PublicURL, "https://"), SameSite: http.SameSiteLaxMode, MaxAge: 300})
	return config.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("nonce", binding)), nil
}

// authOAuthConnect adds a provider to the signed-in account. It is the way in
// for an account whose address was never proven, which a provider sign-in alone
// may not join: here the password and session prove the account.
func (s *Server) authOAuthConnect(w http.ResponseWriter, r *http.Request) {
	if !human(w, r) {
		return
	}
	var in struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := s.reauthenticateHuman(r.Context(), who(r), in.Password, in.Code); err != nil {
		authFailure(w, err)
		return
	}
	if err := s.Store.RequireProvenFactor(r.Context(), who(r)); err != nil {
		authFailure(w, err)
		return
	}
	provider := r.PathValue("provider")
	config, _, settings, err := s.configuredOAuth(r.Context(), provider)
	if err != nil {
		if errors.Is(err, store.ErrLicenseRequired) {
			authFailure(w, err)
			return
		}
		problem(w, 409, "provider_not_configured", "this sign-in provider has not been configured by the operator")
		return
	}
	address, err := s.oauthAuthorization(w, r, provider, config, settings, map[string]string{"intent": "connect", "identity_id": who(r).ID, "key_id": who(r).KeyID})
	if err != nil {
		authFailure(w, err)
		return
	}
	write(w, 200, map[string]string{"authorization_url": address})
}
func (s *Server) authOAuthStart(w http.ResponseWriter, r *http.Request) {
	intent := r.URL.Query().Get("intent")
	if intent != "" && intent != "login" && intent != "register" {
		authFailure(w, store.ErrInput)
		return
	}
	provider := r.PathValue("provider")
	config, _, settings, err := s.configuredOAuth(r.Context(), provider)
	if err != nil {
		if errors.Is(err, store.ErrLicenseRequired) {
			authFailure(w, err)
			return
		}
		problem(w, 409, "provider_not_configured", "this sign-in provider has not been configured by the operator")
		return
	}
	// Public Cloud uses one provider flow for both new and returning accounts.
	// Record enrollment permission in the one-use state and recheck it at callback.
	if s.Auth.PublicSignupEnabled() {
		intent = "register"
	}
	if intent == "register" && r.URL.Query().Get("invite_token") == "" && !s.signupOpen(w, r) {
		return
	}
	if invite := r.URL.Query().Get("invite_token"); invite != "" {
		if _, err := s.Store.InviteDetails(r.Context(), invite); err != nil {
			authFailure(w, err)
			return
		}
	}
	address, err := s.oauthAuthorization(w, r, provider, config, settings, map[string]string{"intent": intent, "invite_token": r.URL.Query().Get("invite_token")})
	if err != nil {
		authFailure(w, err)
		return
	}
	http.Redirect(w, r, address, http.StatusFound)
}

type oauthIdentity struct{ Subject, Email, Name string }

func decodeProvider(ctx context.Context, client *http.Client, endpoint, token string, v any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return store.ErrUnauthorized
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return store.ErrUnauthorized
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(v)
}
func (s *Server) providerIdentity(ctx context.Context, client *http.Client, provider, token string) (oauthIdentity, error) {
	if provider == "github" {
		base := "https://api.github.com"
		if s.Auth.GitHubAPIURL != "" {
			base = strings.TrimSuffix(s.Auth.GitHubAPIURL, "/")
		}
		var u struct {
			ID    int64  `json:"id"`
			Name  string `json:"name"`
			Login string `json:"login"`
		}
		if err := decodeProvider(ctx, client, base+"/user", token, &u); err != nil || u.ID <= 0 {
			return oauthIdentity{}, store.ErrUnauthorized
		}
		var emails []struct {
			Email    string `json:"email"`
			Verified bool   `json:"verified"`
			Primary  bool   `json:"primary"`
		}
		if err := decodeProvider(ctx, client, base+"/user/emails", token, &emails); err != nil {
			return oauthIdentity{}, store.ErrUnauthorized
		}
		for _, email := range emails {
			if email.Verified && email.Primary {
				normalized, err := store.NormalizeEmail(email.Email)
				if err != nil {
					return oauthIdentity{}, store.ErrUnauthorized
				}
				name := u.Name
				if name == "" {
					name = u.Login
				}
				return oauthIdentity{strconv.FormatInt(u.ID, 10), normalized, name}, nil
			}
		}
		return oauthIdentity{}, store.ErrUnauthorized
	}
	var endpoint string
	switch provider {
	case "google":
		endpoint = "https://openidconnect.googleapis.com/v1/userinfo"
		if s.Auth.GoogleUserInfoURL != "" {
			endpoint = s.Auth.GoogleUserInfoURL
		}
	case "gitlab":
		endpoint = "https://gitlab.com/oauth/userinfo"
		if s.Auth.GitLabUserInfoURL != "" {
			endpoint = s.Auth.GitLabUserInfoURL
		}
	default:
		return oauthIdentity{}, store.ErrUnauthorized
	}
	var u struct {
		Sub      string `json:"sub"`
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
		Name     string `json:"name"`
	}
	if err := decodeProvider(ctx, client, endpoint, token, &u); err != nil || !u.Verified || u.Sub == "" || len(u.Sub) > 512 {
		return oauthIdentity{}, store.ErrUnauthorized
	}
	normalized, err := store.NormalizeEmail(u.Email)
	if err != nil {
		return oauthIdentity{}, store.ErrUnauthorized
	}
	return oauthIdentity{u.Sub, normalized, u.Name}, nil
}
func (s *Server) authOAuthCallback(w http.ResponseWriter, r *http.Request) {
	if len(r.URL.Query().Get("code")) > 4096 || len(r.URL.Query().Get("state")) > 512 {
		authFailure(w, store.ErrUnauthorized)
		return
	}
	provider := r.PathValue("provider")
	config, discovery, settings, err := s.configuredOAuth(r.Context(), provider)
	if err != nil {
		authFailure(w, err)
		return
	}
	cookie, err := r.Cookie("hakopod_oauth")
	if err != nil {
		authFailure(w, store.ErrUnauthorized)
		return
	}
	challenge, err := s.Store.ConsumeChallenge(r.Context(), r.URL.Query().Get("state"), "oauth")
	if err != nil {
		authFailure(w, err)
		return
	}
	var pending map[string]string
	if json.Unmarshal(challenge.Data, &pending) != nil || pending["provider"] != provider || pending["fingerprint"] != providerFingerprint(settings) || subtle.ConstantTimeCompare([]byte(pending["binding"]), []byte(cookie.Value)) != 1 {
		authFailure(w, store.ErrUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "hakopod_oauth", Value: "", Path: "/", HttpOnly: true, Secure: strings.HasPrefix(s.Auth.PublicURL, "https://"), SameSite: http.SameSiteLaxMode, MaxAge: -1})
	if r.URL.Query().Get("error") != "" || r.URL.Query().Get("code") == "" {
		authFailure(w, store.ErrUnauthorized)
		return
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(context.WithValue(r.Context(), oauth2.HTTPClient, client), 15*time.Second)
	defer cancel()
	token, err := config.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(pending["verifier"]))
	if err != nil {
		authFailure(w, store.ErrUnauthorized)
		return
	}
	var verified oauthIdentity
	if discovery != nil {
		verified, err = verifyOIDC(ctx, discovery, settings, token, pending["nonce"])
	} else {
		verified, err = s.providerIdentity(ctx, client, provider, token.AccessToken)
	}
	if err != nil {
		authFailure(w, store.ErrUnauthorized)
		return
	}
	identityProvider := provider
	if provider == "oidc" {
		identityProvider += ":" + settings.IssuerURL
	}
	if err = s.loginAllowed(ctx, provider); err != nil {
		authFailure(w, err)
		return
	}
	latest, err := s.readLoginProvider(ctx, provider)
	if err != nil || !latest.Enabled || providerFingerprint(latest) != pending["fingerprint"] {
		authFailure(w, store.ErrUnauthorized)
		return
	}
	if pending["intent"] == "connect" {
		if err = s.Store.ConnectProvider(ctx, pending["identity_id"], pending["key_id"], identityProvider, verified.Subject, verified.Email); err != nil {
			authFailure(w, err)
			return
		}
		write(w, 200, map[string]any{"connected": true, "provider": provider})
		return
	}
	id, err := s.Store.ResolveOAuthAccount(ctx, identityProvider, verified.Subject, verified.Email, verified.Name, s.Auth.PublicSignupEnabled() && pending["intent"] == "register", pending["invite_token"])
	if err != nil {
		authFailure(w, err)
		return
	}
	var mfa bool
	if err = s.Store.Pool.QueryRow(ctx, "SELECT totp_secret IS NOT NULL FROM identities WHERE id=$1", id).Scan(&mfa); err != nil {
		authFailure(w, err)
		return
	}
	if mfa {
		challenge, err := s.Store.NewChallenge(ctx, "mfa-login", map[string]string{"identity_id": id}, 5*time.Minute)
		if err != nil {
			authFailure(w, err)
			return
		}
		write(w, 200, map[string]any{"mfa_required": true, "challenge": challenge})
		return
	}
	session, err := s.Store.NewSession(ctx, id, "browser", "", "", nil)
	if err != nil {
		authFailure(w, err)
		return
	}
	s.sessionResponse(w, r, session)
}
func (s *Server) authMFAComplete(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Challenge string `json:"challenge"`
		Code      string `json:"code"`
	}
	if !decode(w, r, &in) {
		return
	}
	c, err := s.Store.ConsumeChallenge(r.Context(), in.Challenge, "mfa-login")
	if err != nil {
		authFailure(w, err)
		return
	}
	var pending map[string]string
	if json.Unmarshal(c.Data, &pending) != nil {
		authFailure(w, store.ErrUnauthorized)
		return
	}
	var encrypted []byte
	var step int64
	if err = s.Store.Pool.QueryRow(r.Context(), "SELECT totp_secret,totp_step FROM identities WHERE id=$1 AND NOT disabled AND (locked_until IS NULL OR locked_until<now())", pending["identity_id"]).Scan(&encrypted, &step); err != nil {
		authFailure(w, store.ErrUnauthorized)
		return
	}
	if err = s.verifyMFA(r.Context(), pending["identity_id"], encrypted, step, in.Code); err != nil {
		authFailure(w, err)
		return
	}
	session, err := s.Store.NewVerifiedSession(r.Context(), pending["identity_id"], "browser", "", "", nil, true)
	if err != nil {
		authFailure(w, err)
		return
	}
	s.sessionResponse(w, r, session)
}
