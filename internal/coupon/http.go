package coupon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

type Handler struct {
	service *Service
}

func NewHandler(service *Service) http.Handler {
	return &Handler{service: service}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	path := strings.Trim(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	switch {
	case r.Method == http.MethodGet && path == "healthz":
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	case r.Method == http.MethodPost && path == "v1/batches":
		h.createBatch(w, r)
	case len(parts) == 3 && parts[0] == "v1" && parts[1] == "batches" && r.Method == http.MethodGet:
		h.getBatch(w, parts[2])
	case len(parts) == 4 && parts[0] == "v1" && parts[1] == "batches" && parts[3] == "claims" && r.Method == http.MethodPost:
		h.claim(w, r, parts[2])
	case r.Method == http.MethodPost && path == "v1/redemptions":
		h.redeem(w, r)
	case len(parts) == 4 && parts[0] == "v1" && parts[1] == "redemptions" && parts[3] == "cancel" && r.Method == http.MethodPost:
		h.cancel(w, r, parts[2])
	case len(parts) == 3 && parts[0] == "v1" && parts[1] == "coupons" && r.Method == http.MethodGet:
		h.getCoupon(w, parts[2])
	default:
		writeError(w, ErrNotFound)
	}
}

type createBatchRequest struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ValidFrom     string   `json:"valid_from"`
	ValidUntil    string   `json:"valid_until"`
	TotalStock    int      `json:"total_stock"`
	PerUserLimit  int      `json:"per_user_limit"`
	EligibleUsers []string `json:"eligible_users"`
}

func (h *Handler) createBatch(w http.ResponseWriter, r *http.Request) {
	var body createBatchRequest
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, ErrInvalidInput)
		return
	}
	from, errFrom := time.Parse(time.RFC3339Nano, body.ValidFrom)
	until, errUntil := time.Parse(time.RFC3339Nano, body.ValidUntil)
	if errFrom != nil || errUntil != nil {
		writeError(w, ErrInvalidInput)
		return
	}
	batch, err := h.service.CreateBatch(CreateBatchInput{
		ID: body.ID, Name: body.Name, ValidFrom: from, ValidUntil: until,
		TotalStock: body.TotalStock, PerUserLimit: body.PerUserLimit, EligibleUsers: body.EligibleUsers,
	})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, batch)
}

func (h *Handler) getBatch(w http.ResponseWriter, id string) {
	batch, err := h.service.Batch(id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, batch)
}

func (h *Handler) claim(w http.ResponseWriter, r *http.Request, batchID string) {
	var body struct {
		UserID    string `json:"user_id"`
		RequestID string `json:"request_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, ErrInvalidInput)
		return
	}
	coupon, err := h.service.Claim(batchID, body.UserID, body.RequestID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, coupon)
}

func (h *Handler) redeem(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OrderID   string   `json:"order_id"`
		RequestID string   `json:"request_id"`
		Codes     []string `json:"coupon_codes"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, ErrInvalidInput)
		return
	}
	coupons, err := h.service.Redeem(body.OrderID, body.RequestID, body.Codes)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"coupons": coupons})
}

func (h *Handler) cancel(w http.ResponseWriter, r *http.Request, orderID string) {
	var body struct {
		RequestID string `json:"request_id"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, ErrInvalidInput)
		return
	}
	coupons, err := h.service.CancelRedemption(orderID, body.RequestID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"coupons": coupons})
}

func (h *Handler) getCoupon(w http.ResponseWriter, code string) {
	coupon, err := h.service.Coupon(code)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, coupon)
}

func decodeJSON(r *http.Request, target any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return ErrInvalidInput
	}
	return nil
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusConflict
	code := "conflict"
	switch {
	case errors.Is(err, ErrInvalidInput):
		status, code = http.StatusBadRequest, "invalid_input"
	case errors.Is(err, ErrNotFound):
		status, code = http.StatusNotFound, "not_found"
	case errors.Is(err, ErrIneligible):
		status, code = http.StatusForbidden, "ineligible"
	case errors.Is(err, ErrNotStarted):
		status, code = http.StatusConflict, "not_started"
	case errors.Is(err, ErrExpired):
		status, code = http.StatusConflict, "expired"
	case errors.Is(err, ErrOutOfStock):
		status, code = http.StatusConflict, "out_of_stock"
	case errors.Is(err, ErrUserLimit):
		status, code = http.StatusConflict, "user_limit"
	case errors.Is(err, ErrCouponUnavailable):
		status, code = http.StatusConflict, "coupon_unavailable"
	case errors.Is(err, ErrOrderAlreadyUsed):
		status, code = http.StatusConflict, "order_already_redeemed"
	case errors.Is(err, ErrIdempotencyConflict):
		status, code = http.StatusConflict, "idempotency_conflict"
	}
	writeJSON(w, status, map[string]string{"code": code, "message": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
