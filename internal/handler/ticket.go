package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"opsdesk-agent/internal/middleware"
	"opsdesk-agent/internal/service"
)

// TicketHandler handles HTTP requests for user-owned tickets.
type TicketHandler struct {
	svc *service.TicketService
}

// NewTicketHandler returns a handler backed by svc.
func NewTicketHandler(svc *service.TicketService) *TicketHandler {
	return &TicketHandler{svc: svc}
}

// writeServiceError keeps domain errors mapped consistently across ticket and job handlers;
// unexpected infrastructure errors are logged internally and never exposed in the response.
func writeServiceError(c *gin.Context, err error) {
	if errors.Is(err, service.ErrInvalidInput) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid input"})
		return
	}
	if errors.Is(err, service.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if errors.Is(err, service.ErrInvalidStatus) || errors.Is(err, service.ErrIdempotencyConflict) {
		c.JSON(http.StatusConflict, gin.H{"error": "conflict"})
		return
	}
	slog.Error("service request failed", "err", err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
}

type createTicketRequest struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	ServiceName string `json:"service_name"`
	Priority    int16  `json:"priority"`
}

// Create validates and creates a ticket for the authenticated user, returning 201 on success.
func (h *TicketHandler) Create(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	var req createTicketRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	ticket, err := h.svc.Create(c.Request.Context(), userID, req.Title, req.Description, req.ServiceName, req.Priority)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, ticket)
} // POST   /api/v1/tickets        -> 201

// List returns a page of the authenticated user's tickets, optionally filtered by status.
func (h *TicketHandler) List(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	var status *int16
	if rawStatus := c.Query("status"); rawStatus != "" {
		parsedStatus, err := strconv.ParseInt(rawStatus, 10, 16)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid status"})
			return
		}
		value := int16(parsedStatus)
		status = &value
	}

	limit := 0
	if rawLimit := c.Query("limit"); rawLimit != "" {
		parsedLimit, err := strconv.Atoi(rawLimit)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid limit"})
			return
		}
		limit = parsedLimit
	}

	offset := 0
	if rawOffset := c.Query("offset"); rawOffset != "" {
		parsedOffset, err := strconv.Atoi(rawOffset)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid offset"})
			return
		}
		offset = parsedOffset
	}

	tickets, err := h.svc.List(c.Request.Context(), userID, status, limit, offset)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, tickets)
} // GET    /api/v1/tickets        -> 200

// parseTicketID returns a positive path ID or writes a 400 response; callers should return
// immediately when ok is false to avoid writing a second response.
func parseTicketID(c *gin.Context) (int64, bool) {
	ticketID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || ticketID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid ticket ID"})
		return 0, false
	}
	return ticketID, true
}

// GetByID returns one ticket owned by the authenticated user; missing and foreign tickets share a 404.
func (h *TicketHandler) GetByID(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	ticketID, ok := parseTicketID(c)
	if !ok {
		return
	}

	ticket, err := h.svc.GetByID(c.Request.Context(), userID, ticketID)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, ticket)
} // GET    /api/v1/tickets/:id    -> 200

// A pointer distinguishes an omitted status from OPEN (0), which is a valid enum value.
type updateTicketStatusRequest struct {
	Status *int16 `json:"status"`
}

// UpdateStatus applies a permitted status transition to an authenticated user's ticket.
func (h *TicketHandler) UpdateStatus(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	ticketID, ok := parseTicketID(c)
	if !ok {
		return
	}

	var req updateTicketStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	if req.Status == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "status is required"})
		return
	}

	ticket, err := h.svc.UpdateStatus(c.Request.Context(), userID, ticketID, *req.Status)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, ticket)
} // PATCH  /api/v1/tickets/:id    -> 200
