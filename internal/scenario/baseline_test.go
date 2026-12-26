package scenario

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestV011BaselineSampleIsValidJSON(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "baselines", "v0.1.1-gateway-api.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(data) {
		t.Fatalf("baseline sample is invalid JSON: %s", data)
	}
}
