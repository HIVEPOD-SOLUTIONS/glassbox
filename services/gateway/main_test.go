package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRejectsCallWithoutToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/mcp/treasury", nil)
	rec := httptest.NewRecorder()
	handleMCP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rec.Code)
	}
}
