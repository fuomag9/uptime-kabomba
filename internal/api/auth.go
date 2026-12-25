package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/config"
	"github.com/fuomag9/uptime-kabomba/internal/models"
)

var (
	errRefreshInvalid = errors.New("invalid or expired refresh token")
	errSetupComplete  = errors.New("setup already completed")
)

type contextKey string

const userContextKey contextKey = "user"

// UserFromContext returns the authenticated user stored by AuthMiddleware.
func UserFromContext(ctx context.Context) (*models.User, bool) {
	user, ok := ctx.Value(userContextKey).(*models.User)
	return user, ok && user != nil
}

// LoginRequest represents login credentials
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// LoginResponse represents login response. The access/refresh tokens
// themselves are never included here - they're set as HttpOnly cookies
// (see issueSession) so client-side JS can never read them, which is the
// whole point: a token sitting in a JSON response is one JSON.parse (or one
// XSS bug) away from being just as readable as if it were in localStorage.
type LoginResponse struct {
	User *models.User `json:"user"`
}

// HandleLogin handles user login
func HandleLogin(db *gorm.DB, cfg *config.Config, loginAttempts *LoginAttemptTracker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req LoginRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			log.Println("Login: Failed to decode request")
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}

		log.Println("Login: Authentication attempt")

		// Per-account lockout, independent of source IP: the IP-based
		// StrictRateLimitMiddleware in front of this handler is the first
		// line of defense, but it's still just one shared bucket per
		// (proxy-reported) IP. This ensures a single account can't be
		// brute-forced no matter how many source IPs/proxies are involved.
		attemptKey := strings.ToLower(strings.TrimSpace(req.Username))
		if attemptKey != "" && loginAttempts.IsLocked(attemptKey) {
			log.Println("Login: Account temporarily locked due to repeated failures")
			http.Error(w, "Too many failed login attempts. Please try again later.", http.StatusTooManyRequests)
			return
		}

		// Find user
		var user models.User
		// Find user by username or email
		err := db.Where("username = ? OR email = ?", req.Username, req.Username).First(&user).Error
		if err != nil {
			log.Println("Login: Authentication failed - user not found")
			if attemptKey != "" {
				loginAttempts.RecordFailure(attemptKey)
			}
			http.Error(w, "Invalid credentials", http.StatusUnauthorized)
			return
		}

		// Check if user has a password (OAuth-only users don't) — return
		// uniform error message and record failure to avoid account enumeration.
		if !user.HasPassword() {
			log.Println("Login: User has no password (OAuth-only account)")
			if attemptKey != "" {
				loginAttempts.RecordFailure(attemptKey)
			}
			loginAttempts.RecordFailure("uid:" + strconv.Itoa(user.ID))
			http.Error(w, "Invalid credentials", http.StatusUnauthorized)
			return
		}

		// Secondary per-user-ID lockout prevents doubling attempts via username vs email.
		userAttemptKey := "uid:" + strconv.Itoa(user.ID)
		if loginAttempts.IsLocked(userAttemptKey) {
			log.Println("Login: Account temporarily locked due to repeated failures")
			http.Error(w, "Too many failed login attempts. Please try again later.", http.StatusTooManyRequests)
			return
		}

		// Verify password
		if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(req.Password)); err != nil {
			log.Println("Login: Authentication failed - invalid password")
			if attemptKey != "" {
				loginAttempts.RecordFailure(attemptKey)
			}
			loginAttempts.RecordFailure(userAttemptKey)
			http.Error(w, "Invalid credentials", http.StatusUnauthorized)
			return
		}

		// Reject disabled accounts before issuing a session.
		if !user.Active {
			log.Println("Login: Disabled account attempted login")
			http.Error(w, "Account disabled", http.StatusUnauthorized)
			return
		}

		log.Println("Login: Successful authentication")
		if attemptKey != "" {
			loginAttempts.RecordSuccess(attemptKey)
		}
		loginAttempts.RecordSuccess(userAttemptKey)

		if err := issueSession(w, db, cfg, user.ID); err != nil {
			log.Println("Login: Failed to issue session:", err)
			http.Error(w, "Failed to generate token", http.StatusInternalServerError)
			return
		}

		// Return response
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(LoginResponse{
			User: &user,
		})
	}
}

// HandleLogout handles user logout
func HandleLogout(db *gorm.DB, cfg *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Actually revoke the access token (by jti) and the refresh token,
		// rather than relying on the client to just forget them - a copied
		// cookie value would otherwise stay valid until its natural expiry.
		if raw := accessTokenFromRequest(r); raw != "" {
			if claims, err := parseAccessTokenClaims(raw, cfg.JWTSecret); err == nil {
				if jti, ok := claims["jti"].(string); ok {
					if exp, ok := claims["exp"].(float64); ok {
						revokeAccessToken(db, jti, time.Unix(int64(exp), 0))
					}
				}
			}
		}
		if cookie, err := r.Cookie(refreshCookieName); err == nil {
			revokeRefreshToken(db, cookie.Value)
		}

		clearAuthCookies(w, cfg)

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"message": "Logged out successfully"}`))
	}
}

// HandleRefreshToken exchanges a valid refresh token cookie for a new
// access+refresh token pair. Rotation: the presented refresh token is
// revoked as part of issuing its replacement, so if it's ever replayed
// again (e.g. because it was stolen and the legitimate user already
// refreshed) the replay fails closed rather than silently succeeding.
func HandleRefreshToken(db *gorm.DB, cfg *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(refreshCookieName)
		if err != nil || cookie.Value == "" {
			http.Error(w, "Missing refresh token", http.StatusUnauthorized)
			return
		}

		tokenHash := hashRefreshToken(cookie.Value)
		var userID int
		err = db.Transaction(func(tx *gorm.DB) error {
			var stored models.RefreshToken
			if err := tx.Where("token_hash = ?", tokenHash).First(&stored).Error; err != nil {
				return errRefreshInvalid
			}

			// Reuse detection: presenting an already-revoked refresh token
			// invalidates every active refresh token for that user.
			if stored.RevokedAt != nil {
				revokeAllRefreshTokensForUser(tx, stored.UserID)
				return errRefreshInvalid
			}
			if time.Now().After(stored.ExpiresAt) {
				return errRefreshInvalid
			}

			var user models.User
			if err := tx.Where("id = ? AND active = ?", stored.UserID, true).First(&user).Error; err != nil {
				return errRefreshInvalid
			}

			// Atomically rotate: only one concurrent request can claim this token.
			res := tx.Model(&models.RefreshToken{}).
				Where("id = ? AND revoked_at IS NULL AND expires_at > ?", stored.ID, time.Now()).
				Update("revoked_at", time.Now())
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				revokeAllRefreshTokensForUser(tx, stored.UserID)
				return errRefreshInvalid
			}

			userID = user.ID
			return nil
		})
		if err != nil {
			http.Error(w, "Refresh token expired or revoked", http.StatusUnauthorized)
			return
		}

		if err := issueSession(w, db, cfg, userID); err != nil {
			log.Println("Refresh: Failed to issue session:", err)
			http.Error(w, "Failed to refresh session", http.StatusInternalServerError)
			return
		}

		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"message": "Session refreshed"}`))
	}
}

// HandleSetup handles initial setup
func HandleSetup(db *gorm.DB, cfg *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req LoginRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}

		req.Username = strings.TrimSpace(req.Username)
		if req.Username == "" {
			http.Error(w, "Username is required", http.StatusBadRequest)
			return
		}
		if len(req.Password) < 8 || len(req.Password) > 72 {
			http.Error(w, "Password must be between 8 and 72 characters", http.StatusBadRequest)
			return
		}

		// Hash password outside the DB transaction/lock.
		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
		if err != nil {
			log.Println("Error hashing password:", err.Error())
			http.Error(w, "Failed to hash password", http.StatusInternalServerError)
			return
		}

		// Create user atomically guarded by a transaction-scoped advisory lock
		// so concurrent setup requests cannot create multiple accounts.
		newUser := models.User{
			Username:  req.Username,
			Password:  string(hashedPassword),
			Provider:  new("local"),
			Active:    true,
			CreatedAt: time.Now(),
		}

		err = db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(75432109)").Error; err != nil {
				return err
			}
			var count int64
			if err := tx.Model(&models.User{}).Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				return errSetupComplete
			}
			return tx.Create(&newUser).Error
		})
		if errors.Is(err, errSetupComplete) {
			http.Error(w, "Setup already completed", http.StatusForbidden)
			return
		}
		if err != nil {
			log.Println("Error creating user:", err.Error())
			http.Error(w, "Failed to create user", http.StatusInternalServerError)
			return
		}

		if err := issueSession(w, db, cfg, newUser.ID); err != nil {
			log.Println("Setup: Failed to issue session:", err)
			http.Error(w, "Failed to generate token", http.StatusInternalServerError)
			return
		}

		// Return response
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(LoginResponse{
			User: &newUser,
		})
	}
}

// HandleGetCurrentUser returns the current authenticated user
func HandleGetCurrentUser(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(user)
	}
}

// StatusResponse represents setup status response
type StatusResponse struct {
	SetupComplete bool `json:"setupComplete"`
}

// HandleGetSetupStatus checks if setup has been completed
func HandleGetSetupStatus(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var count int64
		err := db.Model(&models.User{}).Count(&count).Error
		if err != nil {
			log.Println("Error checking user count:", err.Error())
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(StatusResponse{
			SetupComplete: count > 0,
		})
	}
}

// AuthMiddleware validates JWT tokens, read from either the Authorization
// header (API/programmatic clients) or the access_token cookie (the web
// app - see setAuthCookies).
func AuthMiddleware(jwtSecret string, db *gorm.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tokenString := accessTokenFromRequest(r)
			if tokenString == "" {
				http.Error(w, "Missing authentication", http.StatusUnauthorized)
				return
			}

			claims, err := parseAccessTokenClaims(tokenString, jwtSecret)
			if err != nil {
				http.Error(w, "Invalid token", http.StatusUnauthorized)
				return
			}

			// Reject tokens without a jti or revoked before their natural expiry.
			// Fail closed on DB errors so revocation cannot be bypassed.
			jti, ok := claims["jti"].(string)
			if !ok || jti == "" {
				http.Error(w, "Invalid token", http.StatusUnauthorized)
				return
			}
			revoked, err := isAccessTokenRevoked(db, jti)
			if err != nil {
				log.Println("AuthMiddleware: Revocation check failed:", err.Error())
				http.Error(w, "Internal server error", http.StatusInternalServerError)
				return
			}
			if revoked {
				http.Error(w, "Token revoked", http.StatusUnauthorized)
				return
			}

			userIDFloat, ok := claims["user_id"].(float64)
			if !ok || userIDFloat <= 0 {
				http.Error(w, "Invalid token", http.StatusUnauthorized)
				return
			}
			userID := int(userIDFloat)

			// Load user from database
			var user models.User
			err = db.Where("id = ?", userID).First(&user).Error
			if err != nil {
				log.Println("AuthMiddleware: Failed to load user:", err.Error())
				http.Error(w, "Invalid token", http.StatusUnauthorized)
				return
			}

			// Check if user is active
			if !user.Active {
				http.Error(w, "Account disabled", http.StatusUnauthorized)
				return
			}

			ctx := context.WithValue(r.Context(), userContextKey, &user)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

