package models

import "time"

// MCPOAuthClient represents a dynamically registered OAuth 2.1 client for the MCP server.
type MCPOAuthClient struct {
	ID                      int       `json:"id" gorm:"primaryKey;autoIncrement"`
	ClientID                string    `json:"client_id" gorm:"uniqueIndex;not null"`
	ClientSecretHash        *string   `json:"-" gorm:"column:client_secret_hash"`
	ClientName              string    `json:"client_name" gorm:"not null"`
	RedirectURIs            string    `json:"redirect_uris" gorm:"not null"`
	GrantTypes              string    `json:"grant_types" gorm:"not null;default:'[\"authorization_code\",\"refresh_token\"]'"`
	TokenEndpointAuthMethod string    `json:"token_endpoint_auth_method" gorm:"not null;default:'none'"`
	CreatedAt               time.Time `json:"created_at" gorm:"not null"`
}

// TableName specifies the table name for MCPOAuthClient.
func (MCPOAuthClient) TableName() string {
	return "mcp_oauth_clients"
}

// MCPOAuthCode represents a short-lived, single-use OAuth 2.1 authorization code.
type MCPOAuthCode struct {
	ID                  int        `json:"id" gorm:"primaryKey;autoIncrement"`
	CodeHash            string     `json:"-" gorm:"column:code_hash;uniqueIndex;not null"`
	ClientID            string     `json:"client_id" gorm:"not null"`
	UserID              int        `json:"user_id" gorm:"not null"`
	RedirectURI         string     `json:"redirect_uri" gorm:"not null"`
	Scopes              string     `json:"scopes" gorm:"not null"`
	Resource            string     `json:"resource" gorm:"not null"`
	CodeChallenge       string     `json:"-" gorm:"column:code_challenge;not null"`
	CodeChallengeMethod string     `json:"-" gorm:"column:code_challenge_method;not null;default:'S256'"`
	ExpiresAt           time.Time  `json:"expires_at" gorm:"not null"`
	UsedAt              *time.Time `json:"used_at,omitempty"`
	CreatedAt           time.Time  `json:"created_at" gorm:"not null"`
}

// TableName specifies the table name for MCPOAuthCode.
func (MCPOAuthCode) TableName() string {
	return "mcp_oauth_codes"
}

// MCPOAuthAccessToken represents an opaque OAuth 2.1 bearer access token for the MCP server.
type MCPOAuthAccessToken struct {
	ID         int        `json:"id" gorm:"primaryKey;autoIncrement"`
	TokenHash  string     `json:"-" gorm:"column:token_hash;uniqueIndex;not null"`
	ClientID   string     `json:"client_id" gorm:"not null"`
	UserID     int        `json:"user_id" gorm:"not null"`
	Scopes     string     `json:"scopes" gorm:"not null"`
	Resource   string     `json:"resource" gorm:"not null"`
	ExpiresAt  time.Time  `json:"expires_at" gorm:"not null"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at" gorm:"not null"`
}

// TableName specifies the table name for MCPOAuthAccessToken.
func (MCPOAuthAccessToken) TableName() string {
	return "mcp_oauth_access_tokens"
}

// MCPOAuthRefreshToken represents a rotating OAuth 2.1 refresh token for the MCP server.
type MCPOAuthRefreshToken struct {
	ID        int        `json:"id" gorm:"primaryKey;autoIncrement"`
	TokenHash string     `json:"-" gorm:"column:token_hash;uniqueIndex;not null"`
	ClientID  string     `json:"client_id" gorm:"not null"`
	UserID    int        `json:"user_id" gorm:"not null"`
	Scopes    string     `json:"scopes" gorm:"not null"`
	Resource  string     `json:"resource" gorm:"not null"`
	ExpiresAt time.Time  `json:"expires_at" gorm:"not null"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at" gorm:"not null"`
}

// TableName specifies the table name for MCPOAuthRefreshToken.
func (MCPOAuthRefreshToken) TableName() string {
	return "mcp_oauth_refresh_tokens"
}
