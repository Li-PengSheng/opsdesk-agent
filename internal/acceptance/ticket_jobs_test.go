//go:build integration

package acceptance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// TestAcceptance_TicketJobHistoryOwnershipPagination covers the Step 5 read-only
// GET /api/v1/tickets/:id/jobs contract: ownership isolation, empty history, stable
// created_at/id descending order, pagination, invalid parameters and safe projection.
func TestAcceptance_TicketJobHistoryOwnershipPagination(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	suffixA := newSuffix(t)
	suffixB := newSuffix(t)
	_ = env.createUser(t, suffixA)
	_ = env.createUser(t, suffixB)
	api := newAcceptanceAPI(t, env, suffixA)

	emptyTicketID := api.createTicket(t, "gateway-api", "No jobs yet")
	emptyBody := api.get(t, fmt.Sprintf("/api/v1/tickets/%d/jobs", emptyTicketID), http.StatusOK)
	var emptyJobs []map[string]any
	if err := json.Unmarshal(emptyBody, &emptyJobs); err != nil {
		t.Fatalf("decode empty history: %v; body %s", err, emptyBody)
	}
	if emptyJobs == nil || len(emptyJobs) != 0 {
		t.Fatalf("empty history = %s, want []", emptyBody)
	}

	ticketID := api.createTicket(t, "gateway-api", "Many jobs")
	jobIDs := []int64{api.submitDiagnosis(t, ticketID), api.submitDiagnosis(t, ticketID), api.submitDiagnosis(t, ticketID)}

	t1 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for id, createdAt := range map[int64]time.Time{jobIDs[0]: t1, jobIDs[1]: t2, jobIDs[2]: t2} {
		if _, err := env.pool.Exec(context.Background(), `UPDATE diagnosis_jobs SET created_at = $1 WHERE id = $2`, createdAt, id); err != nil {
			t.Fatalf("set job %d created_at: %v", id, err)
		}
	}

	decodeIDs := func(body []byte) []int64 {
		t.Helper()
		var rows []struct {
			ID       int64 `json:"id"`
			TicketID int64 `json:"ticket_id"`
		}
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatalf("decode job history: %v; body %s", err, body)
		}
		ids := make([]int64, 0, len(rows))
		for _, row := range rows {
			if row.TicketID != ticketID {
				t.Fatalf("job row ticket_id = %d, want %d", row.TicketID, ticketID)
			}
			ids = append(ids, row.ID)
		}
		return ids
	}

	allBody := api.get(t, fmt.Sprintf("/api/v1/tickets/%d/jobs", ticketID), http.StatusOK)
	allIDs := decodeIDs(allBody)
	wantAll := []int64{jobIDs[2], jobIDs[1], jobIDs[0]}
	if fmt.Sprint(allIDs) != fmt.Sprint(wantAll) {
		t.Fatalf("stable order = %v, want %v (created_at DESC, id DESC)", allIDs, wantAll)
	}

	page1 := api.get(t, fmt.Sprintf("/api/v1/tickets/%d/jobs?limit=2&offset=0", ticketID), http.StatusOK)
	page2 := api.get(t, fmt.Sprintf("/api/v1/tickets/%d/jobs?limit=2&offset=2", ticketID), http.StatusOK)
	if got := decodeIDs(page1); fmt.Sprint(got) != fmt.Sprint(wantAll[:2]) {
		t.Fatalf("page 1 = %v, want %v", got, wantAll[:2])
	}
	if got := decodeIDs(page2); fmt.Sprint(got) != fmt.Sprint(wantAll[2:]) {
		t.Fatalf("page 2 = %v, want %v", got, wantAll[2:])
	}

	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(allBody, &rows); err != nil {
		t.Fatal(err)
	}
	allowedKeys := map[string]bool{
		"id": true, "ticket_id": true, "status": true, "attempt": true, "max_attempts": true,
		"error_message": true, "created_at": true, "updated_at": true,
	}
	for _, row := range rows {
		if len(row) != len(allowedKeys) {
			t.Fatalf("job projection keys = %v, want exactly %d safe fields", row, len(allowedKeys))
		}
		for key := range row {
			if !allowedKeys[key] {
				t.Fatalf("job projection leaked field %q", key)
			}
		}
	}

	for _, path := range []string{
		fmt.Sprintf("/api/v1/tickets/%d/jobs?limit=101", ticketID),
		fmt.Sprintf("/api/v1/tickets/%d/jobs?limit=-1", ticketID),
		fmt.Sprintf("/api/v1/tickets/%d/jobs?limit=abc", ticketID),
		fmt.Sprintf("/api/v1/tickets/%d/jobs?offset=-1", ticketID),
		fmt.Sprintf("/api/v1/tickets/%d/jobs?offset=abc", ticketID),
	} {
		response := requestAs(api.router, http.MethodGet, path, api.key, "", "")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("GET %s status = %d, want 400; body %s", path, response.Code, response.Body.String())
		}
	}

	for _, path := range []string{
		fmt.Sprintf("/api/v1/tickets/%d/jobs", ticketID),
		fmt.Sprintf("/api/v1/tickets/%d/jobs", emptyTicketID),
	} {
		response := requestAs(api.router, http.MethodGet, path, acceptanceAPIKey(suffixB), "", "")
		if response.Code != http.StatusNotFound {
			t.Fatalf("cross-user GET %s status = %d, want 404; body %s", path, response.Code, response.Body.String())
		}
	}
	for _, path := range []string{
		"/api/v1/tickets/999999999/jobs",
		"/api/v1/tickets/not-a-number/jobs",
	} {
		want := http.StatusNotFound
		if path == "/api/v1/tickets/not-a-number/jobs" {
			want = http.StatusBadRequest
		}
		response := requestAs(api.router, http.MethodGet, path, api.key, "", "")
		if response.Code != want {
			t.Fatalf("GET %s status = %d, want %d; body %s", path, response.Code, want, response.Body.String())
		}
	}
}
