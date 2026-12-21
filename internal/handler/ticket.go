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

type TicketHandler struct {
	svc *service.TicketService
}

func NewTicketHandler(svc *service.TicketService) *TicketHandler {
	return &TicketHandler{svc: svc}
}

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

func parseTicketID(c *gin.Context) (int64, bool) {
	ticketID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || ticketID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid ticket ID"})
		return 0, false
	}
	return ticketID, true
}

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

type updateTicketStatusRequest struct {
	Status *int16 `json:"status"`
}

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
