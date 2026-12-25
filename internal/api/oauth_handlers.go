package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/config"
	"github.com/fuomag9/uptime-kabomba/internal/models"
	"github.com/fuomag9/uptime-kabomba/internal/oauth"
)

const oauthStateCookieName = "oauth_state"

var errOAuthSessionInvalid = errors.New("invalid or expired OAuth session")

// HandleOAuthAuthorize initiates the OAuth authorization flow
func HandleOAuthAuthorize(db *gorm.DB, cfg *config.Config, oauthClient *oauth.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg.OAuth == nil || !cfg.OAuth.Enabled {
			http.Error(w, "OAuth is not enabled", http.StatusNotFound)
			return
		}

		// Generate state and code verifier for PKCE
		state, err := oauth.GenerateState()
		if err != nil {
			log.Println("OAuth: Failed to generate state:", err)
			http.Error(w, "Failed to initiate OAuth", http.StatusInternalServerError)
			return
		}

		codeVerifier, err := oauth.GenerateCodeVerifier()
		if err != nil {
			log.Println("OAuth: Failed to generate code verifier:", err)
			http.Error(w, "Failed to initiate OAuth", http.StatusInternalServerError)
			return
		}

		// redirect_uri is always derived from APP_URL (config.Validate enforces
		// this is non-empty whenever OAuth is enabled) - never from
		// request headers, which are attacker-controlled and would let a
		// caller redirect the IdP's authorization code to their own host.
		redirectURL := cfg.OAuth.RedirectURL

		// Store session in database (10 minute expiry)
		session := models.OAuthSession{
			State:        state,
			CodeVerifier: codeVerifier,
			RedirectURI:  &redirectURL,
			ExpiresAt:    time.Now().Add(10 * time.Minute),
			CreatedAt:    time.Now(),
		}

		if err := db.Create(&session).Error; err != nil {
			log.Println("OAuth: Failed to create session:", err)
			http.Error(w, "Failed to initiate OAuth", http.StatusInternalServerError)
			return
		}

		// Generate code challenge for PKCE
		codeChallenge := oauth.GenerateCodeChallenge(codeVerifier)

		// Redirect to authorization endpoint
		authURL, err := oauthClient.GetAuthorizationURL(state, codeChallenge, redirectURL)
		if err != nil {
			log.Println("OAuth: OIDC provider unavailable:", err)
			// Clean up the session we just created since we can't proceed
			db.Delete(&session)
			http.Error(w, "OAuth provider is temporarily unavailable. Please try again later.", http.StatusServiceUnavailable)
			return
		}
		// Bind OAuth state to the initiating browser to prevent Login CSRF.
		http.SetCookie(w, &http.Cookie{
			Name:     oauthStateCookieName,
			Value:    state,
			Path:     "/",
			Expires:  time.Now().Add(10 * time.Minute),
			HttpOnly: true,
			Secure:   cfg.Environment != "development",
			SameSite: http.SameSiteLaxMode,
		})

		log.Println("OAuth: Redirecting to authorization URL")
		http.Redirect(w, r, authURL, http.StatusFound)
	}
}

// OAuthCallbackResponse represents the OAuth callback response. No token
// field: a successful "login"/"register" sets HttpOnly session cookies
// directly on the response (see handleOAuthUser/issueSession) instead of
// handing the token to client-side JS.
type OAuthCallbackResponse struct {
	Action       string       `json:"action"` // "login", "link_required", "register", "error"
	User         *models.User `json:"user,omitempty"`
	LinkingToken *string      `json:"linking_token,omitempty"`
	Email        *string      `json:"email,omitempty"`
	Message      string       `json:"message,omitempty"`
}

// HandleOAuthCallback processes the OAuth callback
func HandleOAuthCallback(db *gorm.DB, cfg *config.Config, oauthClient *oauth.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("code")
		state := r.URL.Query().Get("state")

		// Always clear the state cookie immediately.
		stateCookie, cookieErr := r.Cookie(oauthStateCookieName)
		http.SetCookie(w, &http.Cookie{
			Name:     oauthStateCookieName,
			Value:    "",
			Path:     "/",
			Expires:  time.Unix(0, 0),
			MaxAge:   -1,
			HttpOnly: true,
			Secure:   cfg.Environment != "development",
			SameSite: http.SameSiteLaxMode,
		})

		if code == "" || state == "" {
			log.Println("OAuth: Invalid callback - missing code or state")
			http.Error(w, "Invalid OAuth callback", http.StatusBadRequest)
			return
		}

		// Verify state matches the initiating browser's cookie (Login CSRF protection).
		if cookieErr != nil || subtle.ConstantTimeCompare([]byte(stateCookie.Value), []byte(state)) != 1 {
			log.Println("OAuth: State cookie mismatch or missing")
			http.Error(w, "Invalid or expired OAuth session", http.StatusBadRequest)
			return
		}

		// Atomically consume the one-time OAuth session to prevent replay races.
		var session models.OAuthSession
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("state = ? AND expires_at > ?", state, time.Now()).First(&session).Error; err != nil {
				return errOAuthSessionInvalid
			}
			res := tx.Where("id = ?", session.ID).Delete(&models.OAuthSession{})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return errOAuthSessionInvalid
			}
			return nil
		})
		if err != nil {
			log.Println("OAuth: Invalid or expired state:", err)
			http.Error(w, "Invalid or expired OAuth session", http.StatusBadRequest)
			return
		}

		// Get redirect URL from session
		redirectURL := cfg.OAuth.RedirectURL
		if session.RedirectURI != nil && *session.RedirectURI != "" {
			redirectURL = *session.RedirectURI
		}

		// Exchange code for access token
		ctx := r.Context()
		accessToken, err := oauthClient.ExchangeCode(ctx, code, session.CodeVerifier, redirectURL)
		if err != nil {
			log.Println("OAuth: Token exchange failed:", err)
			http.Error(w, "Failed to exchange authorization code", http.StatusInternalServerError)
			return
		}

		// Get user info from provider
		userInfo, err := oauthClient.GetUserInfo(ctx, accessToken)
		if err != nil {
			log.Println("OAuth: Failed to get user info:", err)
			http.Error(w, "Failed to get user information", http.StatusInternalServerError)
			return
		}

		// Handle user authentication/registration/linking
		response := handleOAuthUser(w, db, cfg, userInfo)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
	}
}

// handleOAuthUser processes OAuth user login/registration/linking. On a
// successful login/register it sets session cookies directly on w (see
// issueSession) - the returned response never carries the token itself.
func handleOAuthUser(w http.ResponseWriter, db *gorm.DB, cfg *config.Config, userInfo *oauth.UserInfo) OAuthCallbackResponse {
	provider := "oidc"

	// Scenario 1: Check if user already exists with this provider+subject
	var existingOAuthUser models.User
	err := db.Where("provider = ? AND subject = ?", provider, userInfo.Subject).First(&existingOAuthUser).Error
	if err == nil {
		if !existingOAuthUser.Active {
			log.Printf("OAuth: Disabled user attempted login: %s", userInfo.Email)
			return OAuthCallbackResponse{
				Action:  "error",
				Message: "Account disabled",
			}
		}
		// User exists with OAuth, log them in
		log.Printf("OAuth: Existing OAuth user logging in: %s", userInfo.Email)
		if err := issueSession(w, db, cfg, existingOAuthUser.ID); err != nil {
			log.Println("OAuth: Failed to issue session:", err)
			return OAuthCallbackResponse{
				Action:  "error",
				Message: "Failed to generate authentication token",
			}
		}

		return OAuthCallbackResponse{
			Action: "login",
			User:   &existingOAuthUser,
		}
	}

	// Scenario 2: Check if email exists in system (potential account linking)
	if userInfo.Email != "" {
		var existingEmailUser models.User
		err = db.Where("email = ?", userInfo.Email).First(&existingEmailUser).Error
		if err == nil {
			if !existingEmailUser.Active {
				return OAuthCallbackResponse{
					Action:  "error",
					Message: "Account disabled",
				}
			}
			// Email exists - require manual linking with password verification
			log.Printf("OAuth: Email collision detected for %s - requiring account linking", userInfo.Email)

			linkingToken, err := generateLinkingToken()
			if err != nil {
				log.Println("OAuth: Failed to generate linking token:", err)
				return OAuthCallbackResponse{
					Action:  "error",
					Message: "Failed to create account linking token",
				}
			}

			// Store linking token in database
			oauthDataJSON, _ := json.Marshal(userInfo)
			linking := models.OAuthLinkingToken{
				Token:     linkingToken,
				UserID:    existingEmailUser.ID,
				Provider:  provider,
				Subject:   userInfo.Subject,
				Email:     userInfo.Email,
				OAuthData: new(string(oauthDataJSON)),
				ExpiresAt: time.Now().Add(5 * time.Minute),
				CreatedAt: time.Now(),
			}

			if err := db.Create(&linking).Error; err != nil {
				log.Println("OAuth: Failed to create linking token:", err)
				return OAuthCallbackResponse{
					Action:  "error",
					Message: "Failed to create account linking token",
				}
			}

			return OAuthCallbackResponse{
				Action:       "link_required",
				LinkingToken: &linkingToken,
				Email:        &userInfo.Email,
				Message:      "An account with this email already exists. Please verify your password to link accounts.",
			}
		}
	}

	// Scenario 3: New user - create account
	log.Printf("OAuth: Creating new user from OAuth: %s", userInfo.Email)

	username, err := generateUsername(userInfo.Email, db)
	if err != nil {
		log.Println("OAuth: Failed to generate unique username:", err)
		return OAuthCallbackResponse{
			Action:  "error",
			Message: "Failed to create user account",
		}
	}
	oauthDataJSON, _ := json.Marshal(userInfo)
	newUser := models.User{
		Username:  username,
		Email:     &userInfo.Email,
		Password:  "oauth-no-password", // Placeholder for OAuth-only users
		Provider:  &provider,
		Subject:   &userInfo.Subject,
		OAuthData: new(string(oauthDataJSON)),
		Active:    true,
		CreatedAt: time.Now(),
	}

	if err := db.Create(&newUser).Error; err != nil {
		log.Println("OAuth: Failed to create user:", err)
		return OAuthCallbackResponse{
			Action:  "error",
			Message: "Failed to create user account",
		}
	}

	if err := issueSession(w, db, cfg, newUser.ID); err != nil {
		log.Println("OAuth: Failed to issue session:", err)
		return OAuthCallbackResponse{
			Action:  "error",
			Message: "Failed to generate authentication token",
		}
	}

	return OAuthCallbackResponse{
		Action: "register",
		User:   &newUser,
	}
}

// LinkAccountRequest represents account linking request
type LinkAccountRequest struct {
	LinkingToken string `json:"linking_token"`
	Password     string `json:"password"`
}

// HandleOAuthLinkAccount links an OAuth account to existing user
func HandleOAuthLinkAccount(db *gorm.DB, cfg *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req LinkAccountRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}

		// Atomically consume the linking token (prevents concurrent replay)
		var linking models.OAuthLinkingToken
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("token = ? AND expires_at > ?", req.LinkingToken, time.Now()).First(&linking).Error; err != nil {
				return err
			}
			res := tx.Where("id = ?", linking.ID).Delete(&models.OAuthLinkingToken{})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return gorm.ErrRecordNotFound
			}
			return nil
		})
		if err != nil {
			log.Println("OAuth: Invalid or expired linking token:", err)
			http.Error(w, "Invalid or expired linking token", http.StatusBadRequest)
			return
		}

		// Get user
		var user models.User
		if err := db.First(&user, linking.UserID).Error; err != nil {
			log.Println("OAuth: User not found for linking:", err)
			http.Error(w, "User not found", http.StatusNotFound)
			return
		}

		if !user.Active {
			http.Error(w, "Account disabled", http.StatusUnauthorized)
			return
		}
		if !user.HasPassword() {
			http.Error(w, "Account does not support password verification", http.StatusBadRequest)
			return
		}

		// Verify password
		if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(req.Password)); err != nil {
			log.Printf("OAuth: Password verification failed for user %d", user.ID)
			http.Error(w, "Invalid password", http.StatusUnauthorized)
			return
		}

		log.Printf("OAuth: Linking OAuth account to user %d (%s)", user.ID, user.Username)

		// Link accounts - update user with OAuth provider and subject
		user.Provider = &linking.Provider
		user.Subject = &linking.Subject
		if user.Email == nil {
			user.Email = &linking.Email
		}
		user.OAuthData = linking.OAuthData

		if err := db.Save(&user).Error; err != nil {
			log.Println("OAuth: Failed to link account:", err)
			http.Error(w, "Failed to link account", http.StatusInternalServerError)
			return
		}

		if err := issueSession(w, db, cfg, user.ID); err != nil {
			log.Println("OAuth: Failed to issue session after linking:", err)
			http.Error(w, "Failed to generate authentication token", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(LoginResponse{
			User: &user,
		})
	}
}

// HandleGetOAuthConfig returns OAuth configuration for frontend
func HandleGetOAuthConfig(cfg *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		response := struct {
			Enabled bool   `json:"enabled"`
			Issuer  string `json:"issuer,omitempty"`
		}{
			Enabled: cfg.OAuth != nil && cfg.OAuth.Enabled,
		}

		if response.Enabled {
			response.Issuer = cfg.OAuth.Issuer
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
	}
}

// Helper functions

// generateLinkingToken generates a random token for account linking
func generateLinkingToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}

// generateUsername generates a unique username from email
func generateUsername(email string, db *gorm.DB) (string, error) {
	// Extract base username from email
	parts := strings.Split(email, "@")
	baseUsername := parts[0]
	if baseUsername == "" {
		baseUsername = "user"
	}

	username := baseUsername
	for counter := 1; counter <= 100; counter++ {
		var existingUser models.User
		err := db.Where("username = ?", username).First(&existingUser).Error
		if err == gorm.ErrRecordNotFound {
			return username, nil
		}
		if err != nil {
			return "", err
		}
		username = fmt.Sprintf("%s%d", baseUsername, counter+1)
	}

	return "", fmt.Errorf("failed to find available username after 100 attempts")
}
