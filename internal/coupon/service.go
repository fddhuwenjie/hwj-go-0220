package coupon

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrInvalidInput        = errors.New("invalid input")
	ErrNotFound            = errors.New("not found")
	ErrNotStarted          = errors.New("batch not started")
	ErrExpired             = errors.New("batch expired")
	ErrIneligible          = errors.New("user is not eligible")
	ErrOutOfStock          = errors.New("batch is out of stock")
	ErrUserLimit           = errors.New("user claim limit reached")
	ErrCouponUnavailable   = errors.New("coupon is unavailable")
	ErrOrderAlreadyUsed    = errors.New("order already has an active redemption")
	ErrIdempotencyConflict = errors.New("idempotency key conflicts with another request")
)

type Clock interface {
	Now() time.Time
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now().UTC() }

type Batch struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	ValidFrom       time.Time `json:"valid_from"`
	ValidUntil      time.Time `json:"valid_until"`
	TotalStock      int       `json:"total_stock"`
	PerUserLimit    int       `json:"per_user_limit"`
	Claimed         int       `json:"claimed"`
	EligibleUsers   []string  `json:"eligible_users,omitempty"`
	claimedByUser   map[string]int
	eligibleUserSet map[string]struct{}
}

type CreateBatchInput struct {
	ID            string
	Name          string
	ValidFrom     time.Time
	ValidUntil    time.Time
	TotalStock    int
	PerUserLimit  int
	EligibleUsers []string
}

type Coupon struct {
	Code       string     `json:"code"`
	BatchID    string     `json:"batch_id"`
	UserID     string     `json:"user_id"`
	Status     string     `json:"status"`
	ClaimedAt  time.Time  `json:"claimed_at"`
	RedeemedAt *time.Time `json:"redeemed_at,omitempty"`
	OrderID    string     `json:"order_id,omitempty"`
}

type claimRecord struct {
	batchID string
	userID  string
	coupon  Coupon
}

type redeemRecord struct {
	orderID string
	codes   []string
	result  []Coupon
}

type cancelRecord struct {
	orderID string
	result  []Coupon
}

type Service struct {
	mu           sync.RWMutex
	clock        Clock
	batches      map[string]*Batch
	coupons      map[string]*Coupon
	claims       map[string]claimRecord
	redeems      map[string]redeemRecord
	cancels      map[string]cancelRecord
	orderCoupons map[string][]string
}

func NewService(clock Clock) *Service {
	if clock == nil {
		clock = realClock{}
	}
	return &Service{
		clock:        clock,
		batches:      make(map[string]*Batch),
		coupons:      make(map[string]*Coupon),
		claims:       make(map[string]claimRecord),
		redeems:      make(map[string]redeemRecord),
		cancels:      make(map[string]cancelRecord),
		orderCoupons: make(map[string][]string),
	}
}

func (s *Service) CreateBatch(input CreateBatchInput) (Batch, error) {
	input.ID = strings.TrimSpace(input.ID)
	input.Name = strings.TrimSpace(input.Name)
	if !validID(input.ID) || input.Name == "" || input.TotalStock <= 0 || input.PerUserLimit <= 0 || input.PerUserLimit > input.TotalStock || !input.ValidFrom.Before(input.ValidUntil) {
		return Batch{}, ErrInvalidInput
	}
	eligible := make([]string, 0, len(input.EligibleUsers))
	eligibleSet := make(map[string]struct{}, len(input.EligibleUsers))
	for _, userID := range input.EligibleUsers {
		userID = strings.TrimSpace(userID)
		if !validID(userID) {
			return Batch{}, ErrInvalidInput
		}
		if _, exists := eligibleSet[userID]; exists {
			return Batch{}, ErrInvalidInput
		}
		eligibleSet[userID] = struct{}{}
		eligible = append(eligible, userID)
	}
	sort.Strings(eligible)

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.batches[input.ID]; exists {
		return Batch{}, ErrIdempotencyConflict
	}
	batch := &Batch{
		ID: input.ID, Name: input.Name, ValidFrom: input.ValidFrom.UTC(), ValidUntil: input.ValidUntil.UTC(),
		TotalStock: input.TotalStock, PerUserLimit: input.PerUserLimit, EligibleUsers: eligible,
		claimedByUser: make(map[string]int), eligibleUserSet: eligibleSet,
	}
	s.batches[batch.ID] = batch
	return cloneBatch(batch), nil
}

func (s *Service) Batch(id string) (Batch, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	batch, ok := s.batches[id]
	if !ok {
		return Batch{}, ErrNotFound
	}
	return cloneBatch(batch), nil
}

func (s *Service) Claim(batchID, userID, requestID string) (Coupon, error) {
	if !validID(batchID) || !validID(userID) || !validID(requestID) {
		return Coupon{}, ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if prior, ok := s.claims[requestID]; ok {
		if prior.batchID != batchID || prior.userID != userID {
			return Coupon{}, ErrIdempotencyConflict
		}
		return prior.coupon, nil
	}
	batch, ok := s.batches[batchID]
	if !ok {
		return Coupon{}, ErrNotFound
	}
	now := s.clock.Now().UTC()
	if now.Before(batch.ValidFrom) {
		return Coupon{}, ErrNotStarted
	}
	if !now.Before(batch.ValidUntil) {
		return Coupon{}, ErrExpired
	}
	if len(batch.eligibleUserSet) > 0 {
		if _, ok := batch.eligibleUserSet[userID]; !ok {
			return Coupon{}, ErrIneligible
		}
	}
	if batch.Claimed >= batch.TotalStock {
		return Coupon{}, ErrOutOfStock
	}
	if batch.claimedByUser[userID] >= batch.PerUserLimit {
		return Coupon{}, ErrUserLimit
	}
	sequence := batch.Claimed + 1
	code := s.newCode(batchID, userID, requestID, sequence)
	coupon := &Coupon{Code: code, BatchID: batchID, UserID: userID, Status: "available", ClaimedAt: now}
	s.coupons[code] = coupon
	batch.Claimed++
	batch.claimedByUser[userID]++
	s.claims[requestID] = claimRecord{batchID: batchID, userID: userID, coupon: *coupon}
	return *coupon, nil
}

func (s *Service) Redeem(orderID, requestID string, codes []string) ([]Coupon, error) {
	if !validID(orderID) || !validID(requestID) {
		return nil, ErrInvalidInput
	}
	canonical, err := canonicalCodes(codes)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if prior, ok := s.redeems[requestID]; ok {
		if prior.orderID != orderID || !equalStrings(prior.codes, canonical) {
			return nil, ErrIdempotencyConflict
		}
		return cloneCoupons(prior.result), nil
	}
	if _, exists := s.orderCoupons[orderID]; exists {
		return nil, ErrOrderAlreadyUsed
	}
	now := s.clock.Now().UTC()
	// First pass: validate every coupon without mutating any state so that a
	// failure leaves all coupons and orders untouched (all-or-nothing).
	selected := make([]*Coupon, 0, len(canonical))
	for _, code := range canonical {
		coupon, ok := s.coupons[code]
		if !ok {
			return nil, ErrNotFound
		}
		batch := s.batches[coupon.BatchID]
		if now.Before(batch.ValidFrom) {
			return nil, ErrNotStarted
		}
		if !now.Before(batch.ValidUntil) {
			return nil, ErrExpired
		}
		if coupon.Status != "available" {
			return nil, ErrCouponUnavailable
		}
		selected = append(selected, coupon)
	}
	// Second pass: all validations passed, apply the redemption atomically.
	result := make([]Coupon, 0, len(selected))
	for _, coupon := range selected {
		coupon.Status = "redeemed"
		coupon.OrderID = orderID
		coupon.RedeemedAt = timePointer(now)
		result = append(result, *coupon)
	}
	s.orderCoupons[orderID] = append([]string(nil), canonical...)
	s.redeems[requestID] = redeemRecord{orderID: orderID, codes: append([]string(nil), canonical...), result: cloneCoupons(result)}
	return cloneCoupons(result), nil
}

func (s *Service) CancelRedemption(orderID, requestID string) ([]Coupon, error) {
	if !validID(orderID) || !validID(requestID) {
		return nil, ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if prior, ok := s.cancels[requestID]; ok {
		if prior.orderID != orderID {
			return nil, ErrIdempotencyConflict
		}
		return cloneCoupons(prior.result), nil
	}
	codes, ok := s.orderCoupons[orderID]
	if !ok {
		return nil, ErrNotFound
	}
	result := make([]Coupon, 0, len(codes))
	for _, code := range codes {
		coupon := s.coupons[code]
		if coupon.Status != "redeemed" || coupon.OrderID != orderID {
			return nil, fmt.Errorf("%w: inconsistent order state", ErrCouponUnavailable)
		}
	}
	for _, code := range codes {
		coupon := s.coupons[code]
		coupon.Status = "available"
		coupon.OrderID = ""
		coupon.RedeemedAt = nil
		result = append(result, *coupon)
	}
	delete(s.orderCoupons, orderID)
	s.cancels[requestID] = cancelRecord{orderID: orderID, result: cloneCoupons(result)}
	return cloneCoupons(result), nil
}

func (s *Service) Coupon(code string) (Coupon, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	coupon, ok := s.coupons[code]
	if !ok {
		return Coupon{}, ErrNotFound
	}
	return cloneCoupon(coupon), nil
}

func (s *Service) newCode(batchID, userID, requestID string, sequence int) string {
	for salt := 0; ; salt++ {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%d", batchID, userID, requestID, sequence, salt)))
		code := strings.ToUpper(hex.EncodeToString(sum[:8]))
		if _, exists := s.coupons[code]; !exists {
			return code
		}
	}
}

func validID(value string) bool {
	if value == "" || len(value) > 128 || value != strings.TrimSpace(value) {
		return false
	}
	for _, r := range value {
		if r <= ' ' || r == '/' || r == '\\' {
			return false
		}
	}
	return true
}

func canonicalCodes(codes []string) ([]string, error) {
	if len(codes) == 0 || len(codes) > 100 {
		return nil, ErrInvalidInput
	}
	result := append([]string(nil), codes...)
	for _, code := range result {
		if !validID(code) {
			return nil, ErrInvalidInput
		}
	}
	sort.Strings(result)
	for i := 1; i < len(result); i++ {
		if result[i] == result[i-1] {
			return nil, ErrInvalidInput
		}
	}
	return result, nil
}

func cloneBatch(batch *Batch) Batch {
	copy := *batch
	copy.EligibleUsers = append([]string(nil), batch.EligibleUsers...)
	copy.claimedByUser = nil
	copy.eligibleUserSet = nil
	return copy
}

func cloneCoupon(coupon *Coupon) Coupon {
	copy := *coupon
	if coupon.RedeemedAt != nil {
		value := *coupon.RedeemedAt
		copy.RedeemedAt = &value
	}
	return copy
}

func cloneCoupons(coupons []Coupon) []Coupon {
	result := make([]Coupon, len(coupons))
	for i := range coupons {
		result[i] = cloneCoupon(&coupons[i])
	}
	return result
}

func timePointer(value time.Time) *time.Time { return &value }

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
