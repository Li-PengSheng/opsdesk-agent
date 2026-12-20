package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

func TestAuth(t *testing.T) {
	previousMode := gin.Mode()
	gin.SetMode(gin.TestMode)
	defer gin.SetMode(previousMode)

	const validAPIKey = "valid-test-key"
	const invalidAPIKey = "invalid-test-key"

	tests := []struct {
		name           string
		apiKey         string
		lookup         APIKeyLookup
		wantStatus     int
		wantUserID     int64
		wantLookupCall bool
	}{
		{
			name:       "missing key returns 401 without lookup",
			lookup:     func(context.Context, string) (int64, error) { return 0, pgx.ErrNoRows },
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:   "unknown key returns 401",
			apiKey: invalidAPIKey,
			lookup: func(_ context.Context, hash string) (int64, error) {
				if hash != HashAPIKey(invalidAPIKey) {
					t.Errorf("lookup received hash %q, want hash of supplied key", hash)
				}
				return 0, pgx.ErrNoRows
			},
			wantStatus:     http.StatusUnauthorized,
			wantLookupCall: true,
		},
		{
			name:   "lookup error returns 500",
			apiKey: invalidAPIKey,
			lookup: func(context.Context, string) (int64, error) {
				return 0, errors.New("database unavailable")
			},
			wantStatus:     http.StatusInternalServerError,
			wantLookupCall: true,
		},
		{
			name:   "valid key returns user ID",
			apiKey: validAPIKey,
			lookup: func(_ context.Context, hash string) (int64, error) {
				if hash != HashAPIKey(validAPIKey) {
					t.Errorf("lookup received hash %q, want hash of supplied key", hash)
				}
				return 42, nil
			},
			wantStatus:     http.StatusOK,
			wantUserID:     42,
			wantLookupCall: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookupCalled := false
			handlerCalled := false
			lookup := func(ctx context.Context, hash string) (int64, error) {
				lookupCalled = true
				return tt.lookup(ctx, hash)
			}

			router := gin.New()
			router.GET("/protected", Auth(lookup), func(c *gin.Context) {
				handlerCalled = true
				userID, ok := UserID(c)
				if !ok {
					c.JSON(http.StatusInternalServerError, gin.H{"error": "missing user ID"})
					return
				}
				c.JSON(http.StatusOK, gin.H{"user_id": userID})
			})

			request := httptest.NewRequest(http.MethodGet, "/protected", nil)
			if tt.apiKey != "" {
				request.Header.Set("X-API-Key", tt.apiKey)
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, request)

			if recorder.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body: %s", recorder.Code, tt.wantStatus, recorder.Body.String())
			}
			if lookupCalled != tt.wantLookupCall {
				t.Errorf("lookup called = %t, want %t", lookupCalled, tt.wantLookupCall)
			}
			if handlerCalled != (tt.wantStatus == http.StatusOK) {
				t.Errorf("protected handler called = %t, want %t", handlerCalled, tt.wantStatus == http.StatusOK)
			}
			if strings.Contains(recorder.Body.String(), tt.apiKey) && tt.apiKey != "" {
				t.Error("response body contains the raw API key")
			}

			var response struct {
				Error  string `json:"error"`
				UserID int64  `json:"user_id"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if tt.wantStatus == http.StatusOK && response.UserID != tt.wantUserID {
				t.Errorf("user_id = %d, want %d", response.UserID, tt.wantUserID)
			}
			if tt.wantStatus == http.StatusUnauthorized && response.Error != "unauthorized" {
				t.Errorf("error = %q, want %q", response.Error, "unauthorized")
			}
			if tt.wantStatus == http.StatusInternalServerError && response.Error != "internal server error" {
				t.Errorf("error = %q, want %q", response.Error, "internal server error")
			}
		})
	}
}
