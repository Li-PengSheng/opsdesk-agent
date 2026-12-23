package handler

import (
	"encoding/json"
	"testing"
)

func TestJobStepResponseEmbedsJSONFields(t *testing.T) {
	response := jobStepResponse{
		InputJSON:  json.RawMessage(`{"ticket_id":42}`),
		OutputJSON: json.RawMessage(`{"service_name":"gateway-api"}`),
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal job step response: %v", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if got := string(fields["input_json"]); got != `{"ticket_id":42}` {
		t.Errorf("input_json = %s, want embedded JSON object", got)
	}
	if got := string(fields["output_json"]); got != `{"service_name":"gateway-api"}` {
		t.Errorf("output_json = %s, want embedded JSON object", got)
	}
}

func TestJobResponseDoesNotExposeInternalFields(t *testing.T) {
	encoded, err := json.Marshal(jobResponse{})
	if err != nil {
		t.Fatalf("marshal job response: %v", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	for _, privateField := range []string{"request_hash", "ticket_snapshot", "idempotency_key", "result"} {
		if _, exists := fields[privateField]; exists {
			t.Errorf("job response unexpectedly exposes %q", privateField)
		}
	}
}
