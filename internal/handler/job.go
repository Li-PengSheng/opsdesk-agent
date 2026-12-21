package handler

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"opsdesk-agent/internal/middleware"
	"opsdesk-agent/internal/service"
)

type JobHandler struct {
	svc *service.JobService
}

func NewJobHandler(svc *service.JobService) *JobHandler {
	return &JobHandler{svc: svc}
}
func (h *JobHandler) SubmitDiagnosis(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	ticketID, ok := parseTicketID(c)
	if !ok {
		return
	}

	key := c.GetHeader("Idempotency-Key")
	if strings.TrimSpace(key) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "idempotency key required"})
		return
	}

	job, err := h.svc.SubmitDiagnosis(c.Request.Context(), userID, ticketID, key, []byte("{}"))
	if err != nil {
		writeServiceError(c, err)
		return
	}
	jobDTO := struct {
		ID          int64     `json:"id"`
		TicketID    int64     `json:"ticket_id"`
		Status      int16     `json:"status"`
		Attempt     int32     `json:"attempt"`
		MaxAttempts int32     `json:"max_attempts"`
		CreatedAt   time.Time `json:"created_at"`
		UpdatedAt   time.Time `json:"updated_at"`
	}{
		ID:          job.ID,
		TicketID:    job.TicketID,
		Status:      job.Status,
		Attempt:     job.Attempt,
		MaxAttempts: job.MaxAttempts,
		CreatedAt:   job.CreatedAt,
		UpdatedAt:   job.UpdatedAt,
	}
	c.JSON(http.StatusAccepted, jobDTO)
}
