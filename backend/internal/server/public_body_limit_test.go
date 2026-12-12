package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPublicGroupBodyLimit(t *testing.T) {
	srv := newProbeServer(t, nil, deadRedis(t))
	for _, size := range []int{65536, 65537} {
		body := `{"table_id":0}`
		body += strings.Repeat(" ", size-len(body))
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/sessions", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		srv.router.ServeHTTP(rec, req)
		var result struct{ Code, Message string }
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if rec.Code != 400 || result.Code != "VALIDATION_ERROR" {
			t.Fatalf("size %d: %d %s", size, rec.Code, rec.Body.String())
		}
		capMessage := "request body must not exceed 65536 bytes"
		if (result.Message == capMessage) != (size > 65536) {
			t.Errorf("size %d: %s", size, result.Message)
		}
	}
}
