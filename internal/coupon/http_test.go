package coupon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHTTPEndToEnd(t *testing.T) {
	now := time.Date(2033, time.June, 7, 8, 9, 10, 0, time.UTC)
	service := NewService(&fixedClock{now: now})
	server := httptest.NewServer(NewHandler(service))
	defer server.Close()

	requestJSON(t, server.Client(), http.MethodPost, server.URL+"/v1/batches", map[string]any{
		"id": "http-batch", "name": "接口券", "valid_from": now.Add(-time.Minute).Format(time.RFC3339Nano),
		"valid_until": now.Add(time.Minute).Format(time.RFC3339Nano), "total_stock": 2, "per_user_limit": 1,
	}, http.StatusCreated, nil)
	var first Coupon
	requestJSON(t, server.Client(), http.MethodPost, server.URL+"/v1/batches/http-batch/claims", map[string]any{
		"user_id": "user-a", "request_id": "claim-a",
	}, http.StatusOK, &first)
	var second Coupon
	requestJSON(t, server.Client(), http.MethodPost, server.URL+"/v1/batches/http-batch/claims", map[string]any{
		"user_id": "user-b", "request_id": "claim-b",
	}, http.StatusOK, &second)
	requestJSON(t, server.Client(), http.MethodPost, server.URL+"/v1/redemptions", map[string]any{
		"order_id": "order-http", "request_id": "redeem-http", "coupon_codes": []string{first.Code, second.Code},
	}, http.StatusOK, nil)
	requestJSON(t, server.Client(), http.MethodPost, server.URL+"/v1/redemptions/order-http/cancel", map[string]any{
		"request_id": "cancel-http",
	}, http.StatusOK, nil)
	var queried Coupon
	requestJSON(t, server.Client(), http.MethodGet, server.URL+"/v1/coupons/"+first.Code, nil, http.StatusOK, &queried)
	if queried.Status != "available" {
		t.Fatalf("coupon status = %q, want available", queried.Status)
	}
}

func TestHTTPRejectsUnknownAndTrailingFields(t *testing.T) {
	server := httptest.NewServer(NewHandler(NewService(nil)))
	defer server.Close()
	for _, body := range []string{
		`{"id":"batch","name":"券","valid_from":"2030-01-01T00:00:00Z","valid_until":"2030-01-02T00:00:00Z","total_stock":1,"per_user_limit":1,"extra":true}`,
		`{"id":"batch","name":"券","valid_from":"2030-01-01T00:00:00Z","valid_until":"2030-01-02T00:00:00Z","total_stock":1,"per_user_limit":1} {}`,
	} {
		response, err := server.Client().Post(server.URL+"/v1/batches", "application/json", bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", response.StatusCode)
		}
	}
}

func requestJSON(t *testing.T, client *http.Client, method, url string, body any, wantStatus int, target any) {
	t.Helper()
	var payload bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&payload).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	request, err := http.NewRequest(method, url, &payload)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != wantStatus {
		t.Fatalf("%s %s status = %d, want %d", method, url, response.StatusCode, wantStatus)
	}
	if target != nil {
		if err := json.NewDecoder(response.Body).Decode(target); err != nil {
			t.Fatal(err)
		}
	}
}
