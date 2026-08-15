package coupon

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fixedClock struct {
	mu  sync.RWMutex
	now time.Time
}

func (c *fixedClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *fixedClock) Set(value time.Time) {
	c.mu.Lock()
	c.now = value
	c.mu.Unlock()
}

func newTestService(t *testing.T, stock, limit int, eligible ...string) (*Service, *fixedClock) {
	t.Helper()
	now := time.Date(2032, time.March, 4, 5, 6, 7, 0, time.UTC)
	clock := &fixedClock{now: now}
	service := NewService(clock)
	_, err := service.CreateBatch(CreateBatchInput{
		ID: "spring", Name: "春季券", ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour),
		TotalStock: stock, PerUserLimit: limit, EligibleUsers: eligible,
	})
	if err != nil {
		t.Fatalf("CreateBatch() error = %v", err)
	}
	return service, clock
}

func TestClaimTimeBoundariesAndEligibility(t *testing.T) {
	from := time.Date(2035, time.January, 2, 3, 4, 5, 0, time.UTC)
	clock := &fixedClock{now: from.Add(-time.Nanosecond)}
	service := NewService(clock)
	_, err := service.CreateBatch(CreateBatchInput{
		ID: "limited", Name: "定向券", ValidFrom: from, ValidUntil: from.Add(time.Hour),
		TotalStock: 2, PerUserLimit: 1, EligibleUsers: []string{"u2", "u1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Claim("limited", "u1", "before"); !errors.Is(err, ErrNotStarted) {
		t.Fatalf("before start error = %v", err)
	}
	clock.Set(from)
	if _, err := service.Claim("limited", "other", "not-eligible"); !errors.Is(err, ErrIneligible) {
		t.Fatalf("ineligible error = %v", err)
	}
	if _, err := service.Claim("limited", "u1", "at-start"); err != nil {
		t.Fatalf("claim at start: %v", err)
	}
	clock.Set(from.Add(time.Hour))
	if _, err := service.Claim("limited", "u2", "at-end"); !errors.Is(err, ErrExpired) {
		t.Fatalf("claim at exclusive end error = %v", err)
	}
}

func TestConcurrentClaimHonorsPerUserLimit(t *testing.T) {
	service, _ := newTestService(t, 100, 3)
	var successes atomic.Int32
	var unexpected atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			_, err := service.Claim("spring", "same-user", fmt.Sprintf("request-%d", index))
			switch {
			case err == nil:
				successes.Add(1)
			case errors.Is(err, ErrUserLimit):
			default:
				unexpected.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if got := successes.Load(); got != 3 {
		t.Fatalf("successful claims = %d, want 3", got)
	}
	if got := unexpected.Load(); got != 0 {
		t.Fatalf("unexpected errors = %d", got)
	}
	batch, _ := service.Batch("spring")
	if batch.Claimed != 3 {
		t.Fatalf("batch claimed = %d, want 3", batch.Claimed)
	}
}

func TestConcurrentClaimHonorsTotalStock(t *testing.T) {
	service, _ := newTestService(t, 5, 1)
	var successes atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			if _, err := service.Claim("spring", fmt.Sprintf("user-%d", index), fmt.Sprintf("stock-%d", index)); err == nil {
				successes.Add(1)
			} else if !errors.Is(err, ErrOutOfStock) {
				t.Errorf("Claim() error = %v", err)
			}
		}(i)
	}
	wg.Wait()
	if got := successes.Load(); got != 5 {
		t.Fatalf("successful claims = %d, want 5", got)
	}
}

func TestClaimIdempotencyRejectsChangedPayload(t *testing.T) {
	service, _ := newTestService(t, 4, 2)
	first, err := service.Claim("spring", "user-a", "same-request")
	if err != nil {
		t.Fatal(err)
	}
	again, err := service.Claim("spring", "user-a", "same-request")
	if err != nil || again != first {
		t.Fatalf("idempotent claim = %#v, %v; want %#v", again, err, first)
	}
	if _, err := service.Claim("spring", "user-b", "same-request"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed payload error = %v", err)
	}
	batch, _ := service.Batch("spring")
	if batch.Claimed != 1 {
		t.Fatalf("claimed = %d, want 1", batch.Claimed)
	}
}

func TestBatchRedemptionIsAtomic(t *testing.T) {
	service, _ := newTestService(t, 3, 1)
	first, _ := service.Claim("spring", "user-a", "claim-a")
	second, _ := service.Claim("spring", "user-b", "claim-b")
	if _, err := service.Redeem("order-existing", "redeem-existing", []string{second.Code}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Redeem("order-atomic", "redeem-atomic", []string{first.Code, second.Code}); !errors.Is(err, ErrCouponUnavailable) {
		t.Fatalf("batch redeem error = %v", err)
	}
	unchanged, _ := service.Coupon(first.Code)
	if unchanged.Status != "available" || unchanged.OrderID != "" || unchanged.RedeemedAt != nil {
		t.Fatalf("valid coupon changed after rejected batch: %#v", unchanged)
	}
}

// TestBatchRedemptionLeavesPriorCouponsUntouchedOnFailure deterministically
// reproduces the partial-mutation bug: when a batch redeem fails because one
// coupon is already redeemed, every coupon whose canonical (sorted) code is
// processed before the failing one must remain unchanged.
func TestBatchRedemptionLeavesPriorCouponsUntouchedOnFailure(t *testing.T) {
	service, _ := newTestService(t, 10, 1)
	const count = 6
	codes := make([]string, 0, count)
	for i := 0; i < count; i++ {
		coupon, err := service.Claim("spring", fmt.Sprintf("user-%d", i), fmt.Sprintf("claim-%d", i))
		if err != nil {
			t.Fatalf("Claim(%d) error = %v", i, err)
		}
		codes = append(codes, coupon.Code)
	}
	sort.Strings(codes)
	// Redeem the coupon whose code sorts last so that every other code is
	// visited before it during the canonical sorted iteration inside Redeem.
	lastCode := codes[len(codes)-1]
	if _, err := service.Redeem("order-existing", "redeem-existing", []string{lastCode}); err != nil {
		t.Fatalf("Redeem(existing) error = %v", err)
	}
	if _, err := service.Redeem("order-atomic", "redeem-atomic", codes); !errors.Is(err, ErrCouponUnavailable) {
		t.Fatalf("batch redeem error = %v, want ErrCouponUnavailable", err)
	}
	// The already-redeemed coupon must still be bound to its original order.
	redeemed, _ := service.Coupon(lastCode)
	if redeemed.Status != "redeemed" || redeemed.OrderID != "order-existing" {
		t.Fatalf("already-redeemed coupon changed after rejected batch: %#v", redeemed)
	}
	// Every other coupon must remain available and unbound.
	for _, code := range codes[:len(codes)-1] {
		got, _ := service.Coupon(code)
		if got.Status != "available" || got.OrderID != "" || got.RedeemedAt != nil {
			t.Fatalf("coupon %s mutated after rejected batch: %#v", code, got)
		}
	}
	// The failed request must not create an order, so cancelling it is not found.
	if _, err := service.CancelRedemption("order-atomic", "cancel-atomic"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel rejected-order error = %v, want ErrNotFound", err)
	}
}

func TestRedeemIdempotencyAcceptsReorderedCodes(t *testing.T) {
	service, _ := newTestService(t, 2, 1)
	first, _ := service.Claim("spring", "user-a", "claim-a")
	second, _ := service.Claim("spring", "user-b", "claim-b")
	result, err := service.Redeem("order-1", "redeem-1", []string{second.Code, first.Code})
	if err != nil {
		t.Fatal(err)
	}
	again, err := service.Redeem("order-1", "redeem-1", []string{first.Code, second.Code})
	if err != nil || len(again) != 2 || again[0].Code != result[0].Code || again[1].Code != result[1].Code {
		t.Fatalf("idempotent redeem = %#v, %v; want %#v", again, err, result)
	}
	if _, err := service.Redeem("another-order", "redeem-1", []string{first.Code, second.Code}); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed idempotency payload error = %v", err)
	}
}

func TestCancelRestoresEveryCouponAndIsIdempotent(t *testing.T) {
	service, _ := newTestService(t, 2, 1)
	first, _ := service.Claim("spring", "user-a", "claim-a")
	second, _ := service.Claim("spring", "user-b", "claim-b")
	if _, err := service.Redeem("order-1", "redeem-1", []string{first.Code, second.Code}); err != nil {
		t.Fatal(err)
	}
	cancelled, err := service.CancelRedemption("order-1", "cancel-1")
	if err != nil || len(cancelled) != 2 {
		t.Fatalf("CancelRedemption() = %#v, %v", cancelled, err)
	}
	for _, item := range cancelled {
		if item.Status != "available" || item.OrderID != "" || item.RedeemedAt != nil {
			t.Fatalf("cancelled coupon = %#v", item)
		}
	}
	again, err := service.CancelRedemption("order-1", "cancel-1")
	if err != nil || len(again) != 2 {
		t.Fatalf("idempotent cancel = %#v, %v", again, err)
	}
	if _, err := service.CancelRedemption("other-order", "cancel-1"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed cancel payload error = %v", err)
	}
	if _, err := service.Redeem("order-2", "redeem-2", []string{first.Code, second.Code}); err != nil {
		t.Fatalf("redeem after cancel: %v", err)
	}
}

func TestReturnedBatchCannotMutateEligibility(t *testing.T) {
	service, _ := newTestService(t, 2, 1, "user-a")
	batch, _ := service.Batch("spring")
	batch.EligibleUsers[0] = "user-b"
	if _, err := service.Claim("spring", "user-b", "claim-b"); !errors.Is(err, ErrIneligible) {
		t.Fatalf("external mutation affected service, error = %v", err)
	}
}
