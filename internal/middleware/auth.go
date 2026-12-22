package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

// APIKeyLookup resolves a hashed API key to its user ID, returning pgx.ErrNoRows when not found.
type APIKeyLookup func(ctx context.Context, apiKeyHash string) (int64, error)

const userIDContextKey = "user_id"

// HashAPIKey returns the lowercase hex-encoded SHA-256 digest of apiKey.
func HashAPIKey(apiKey string) string {
	sum := sha256.Sum256([]byte(apiKey))
	return hex.EncodeToString(sum[:])
}

// Auth trims and hashes X-API-Key before lookup, then stores only the resolved user ID in Gin context.
// Missing and unknown keys share the same 401 response; lookup infrastructure failures return 500.
// The raw key is never included in a response or log, and every rejection aborts the handler chain.
func Auth(lookup APIKeyLookup) gin.HandlerFunc {
	return func(c *gin.Context) {
		apiKey := strings.TrimSpace(c.GetHeader("X-API-Key"))
		if apiKey == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			c.Abort()
			return
		}

		userID, err := lookup(c.Request.Context(), HashAPIKey(apiKey))
		if errors.Is(err, pgx.ErrNoRows) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			c.Abort()
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
			c.Abort()
			return
		}

		c.Set(userIDContextKey, userID)
		c.Next()
	}
}

// UserID retrieves the identity set by Auth. The bool is false when the route was not protected
// by Auth or when context state was overwritten with a value of an unexpected type.
func UserID(c *gin.Context) (int64, bool) {
	value, exists := c.Get(userIDContextKey)
	if !exists {
		return 0, false
	}

	userID, ok := value.(int64)
	return userID, ok
}
