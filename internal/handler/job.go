package handler

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"opsdesk-agent/internal/middleware"
	"opsdesk-agent/internal/service"
)

// JobHandler translates diagnosis-job HTTP requests into service calls and responses.
type JobHandler struct {
	svc *service.JobService
}

// NewJobHandler returns a handler backed by svc.
func NewJobHandler(svc *service.JobService) *JobHandler {
	return &JobHandler{svc: svc}
}

// SubmitDiagnosis validates transport-level inputs and returns only the public job fields;
// request hashes and ticket snapshots remain internal to the persistence model.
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

	// This version has no diagnosis options; a stable empty JSON object is the canonical request body.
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

type jobResponse struct {
	ID           int64     `json:"id"`
	TicketID     int64     `json:"ticket_id"`
	Status       int16     `json:"status"`
	Attempt      int32     `json:"attempt"`
	MaxAttempts  int32     `json:"max_attempts"`
	ErrorMessage *string   `json:"error_message"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type jobStepResponse struct {
	ID         int64           `json:"id"`
	JobID      int64           `json:"job_id"`
	AttemptNo  int32           `json:"attempt_no"`
	StepNo     int32           `json:"step_no"`
	EventSeq   int32           `json:"event_seq"`
	ToolName   string          `json:"tool_name"`
	InputJSON  json.RawMessage `json:"input_json"`
	OutputJSON json.RawMessage `json:"output_json"`
	Status     int16           `json:"status"`
	DurationMS int32           `json:"duration_ms"`
	CreatedAt  time.Time       `json:"created_at"`
}

func parseJobID(c *gin.Context) (int64, bool) {
	jobID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || jobID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid job ID"})
		return 0, false
	}
	return jobID, true
}

// ListByTicket returns the owned ticket's diagnosis-job history as a safe public projection.
func (h *JobHandler) ListByTicket(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	ticketID, ok := parseTicketID(c)
	if !ok {
		return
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

	jobs, err := h.svc.ListByTicketID(c.Request.Context(), userID, ticketID, limit, offset)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	response := make([]jobResponse, 0, len(jobs))
	for _, job := range jobs {
		response = append(response, jobResponse{
			ID: job.ID, TicketID: job.TicketID, Status: job.Status,
			Attempt: job.Attempt, MaxAttempts: job.MaxAttempts, ErrorMessage: job.ErrorMessage,
			CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt,
		})
	}
	c.JSON(http.StatusOK, response)
}

// GetByID returns the authenticated user's public job status without internal request or snapshot fields.
func (h *JobHandler) GetByID(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	jobID, ok := parseJobID(c)
	if !ok {
		return
	}

	job, err := h.svc.GetByID(c.Request.Context(), userID, jobID)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, jobResponse{
		ID: job.ID, TicketID: job.TicketID, Status: job.Status,
		Attempt: job.Attempt, MaxAttempts: job.MaxAttempts, ErrorMessage: job.ErrorMessage,
		CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt,
	})
}

// ListSteps returns the authenticated user's ordered audit steps with JSON inputs and outputs embedded as JSON.
func (h *JobHandler) ListSteps(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	jobID, ok := parseJobID(c)
	if !ok {
		return
	}

	steps, err := h.svc.ListSteps(c.Request.Context(), userID, jobID)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	response := make([]jobStepResponse, 0, len(steps))
	for _, step := range steps {
		response = append(response, jobStepResponse{
			ID: step.ID, JobID: step.JobID, AttemptNo: step.AttemptNo, StepNo: step.StepNo, EventSeq: step.EventSeq,
			ToolName:   step.ToolName,
			InputJSON:  append(json.RawMessage(nil), step.InputJSON...),
			OutputJSON: append(json.RawMessage(nil), step.OutputJSON...),
			Status:     step.Status, DurationMS: step.DurationMS, CreatedAt: step.CreatedAt,
		})
	}
	c.JSON(http.StatusOK, response)
}

// GetTrace returns an owner-scoped, ordered timeline of safe model metadata and sanitized tool steps.
func (h *JobHandler) GetTrace(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	jobID, ok := parseJobID(c)
	if !ok {
		return
	}

	trace, err := h.svc.GetTrace(c.Request.Context(), userID, jobID)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.JSON(http.StatusOK, trace)
}

// GetReport returns the completed diagnosis JSON after the service verifies ownership and success status.
func (h *JobHandler) GetReport(c *gin.Context) {
	userID, ok := middleware.UserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}
	jobID, ok := parseJobID(c)
	if !ok {
		return
	}

	report, err := h.svc.GetReport(c.Request.Context(), userID, jobID)
	if err != nil {
		writeServiceError(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", report)
}
