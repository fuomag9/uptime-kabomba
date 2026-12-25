package api

import (
	"encoding/json"
	"net/http"
	"time"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/fuomag9/uptime-kabomba/internal/config"
	"github.com/fuomag9/uptime-kabomba/internal/models"
)

// HandleGetUserSettings returns the current user's settings
func HandleGetUserSettings(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)

		var settings models.UserSettings
		result := db.Where("user_id = ?", user.ID).First(&settings)

		// Create default settings if not exist
		if result.Error == gorm.ErrRecordNotFound {
			settings = models.DefaultUserSettings(user.ID)
			settings.CreatedAt = time.Now()
			settings.UpdatedAt = time.Now()
			if err := db.Create(&settings).Error; err != nil {
				http.Error(w, "Failed to create default settings", http.StatusInternalServerError)
				return
			}
		} else if result.Error != nil {
			http.Error(w, "Failed to fetch settings", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(settings)
	}
}

// ChangePasswordRequest represents the request body for changing password
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// HandleChangePassword changes the current user's password
func HandleChangePassword(db *gorm.DB, cfg *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)

		var req ChangePasswordRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}

		if req.CurrentPassword == "" || req.NewPassword == "" {
			http.Error(w, "Current password and new password are required", http.StatusBadRequest)
			return
		}

		if len(req.NewPassword) < 8 || len(req.NewPassword) > 72 {
			http.Error(w, "New password must be between 8 and 72 characters", http.StatusBadRequest)
			return
		}

		// Reload user to get password hash (it's excluded from JSON)
		var dbUser models.User
		if err := db.First(&dbUser, user.ID).Error; err != nil {
			http.Error(w, "User not found", http.StatusNotFound)
			return
		}

		if !dbUser.HasPassword() {
			http.Error(w, "Password change is not available for OAuth-only accounts", http.StatusBadRequest)
			return
		}

		// Verify current password
		if err := bcrypt.CompareHashAndPassword([]byte(dbUser.Password), []byte(req.CurrentPassword)); err != nil {
			http.Error(w, "Current password is incorrect", http.StatusUnauthorized)
			return
		}

		// Hash new password
		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
		if err != nil {
			http.Error(w, "Failed to hash password", http.StatusInternalServerError)
			return
		}

		// Update password
		if err := db.Model(&dbUser).Update("password", string(hashedPassword)).Error; err != nil {
			http.Error(w, "Failed to update password", http.StatusInternalServerError)
			return
		}

		// Revoke all other refresh tokens for this account, then reissue a
		// fresh session for the caller so they aren't abruptly logged out.
		revokeAllRefreshTokensForUser(db, user.ID)
		_ = issueSession(w, db, cfg, user.ID)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"message": "Password changed successfully"})
	}
}

// UpdateUserSettingsRequest represents the request body for updating settings
type UpdateUserSettingsRequest struct {
	HeartbeatRetentionDays  int `json:"heartbeat_retention_days"`
	HourlyStatRetentionDays int `json:"hourly_stat_retention_days"`
	DailyStatRetentionDays  int `json:"daily_stat_retention_days"`
}

// HandleUpdateUserSettings updates the user's settings
func HandleUpdateUserSettings(db *gorm.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := r.Context().Value(userContextKey).(*models.User)

		var req UpdateUserSettingsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}

		// Create settings object for validation
		newSettings := models.UserSettings{
			HeartbeatRetentionDays:  req.HeartbeatRetentionDays,
			HourlyStatRetentionDays: req.HourlyStatRetentionDays,
			DailyStatRetentionDays:  req.DailyStatRetentionDays,
		}

		// Validate retention values
		if err := newSettings.Validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		// Get or create existing settings
		var settings models.UserSettings
		result := db.Where("user_id = ?", user.ID).First(&settings)

		if result.Error == gorm.ErrRecordNotFound {
			// Create new settings
			settings = models.UserSettings{
				UserID:                  user.ID,
				HeartbeatRetentionDays:  req.HeartbeatRetentionDays,
				HourlyStatRetentionDays: req.HourlyStatRetentionDays,
				DailyStatRetentionDays:  req.DailyStatRetentionDays,
				CreatedAt:               time.Now(),
				UpdatedAt:               time.Now(),
			}
			if err := db.Create(&settings).Error; err != nil {
				http.Error(w, "Failed to create settings", http.StatusInternalServerError)
				return
			}
		} else if result.Error != nil {
			http.Error(w, "Failed to fetch settings", http.StatusInternalServerError)
			return
		} else {
			// Update existing settings
			settings.HeartbeatRetentionDays = req.HeartbeatRetentionDays
			settings.HourlyStatRetentionDays = req.HourlyStatRetentionDays
			settings.DailyStatRetentionDays = req.DailyStatRetentionDays
			settings.UpdatedAt = time.Now()

			if err := db.Save(&settings).Error; err != nil {
				http.Error(w, "Failed to update settings", http.StatusInternalServerError)
				return
			}
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(settings)
	}
}
