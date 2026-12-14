package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestConvertServerAnswersHealthChecks(t *testing.T) {
	rec := httptest.NewRecorder()
	convertServer().Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	if or("", ":8080") != ":8080" || or(":9000", ":8080") != ":9000" {
		t.Fatal("or")
	}
}
