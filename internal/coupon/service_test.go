package coupon

import (
	"errors"
	"fmt"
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

func TestCancelFreesOrderForRedeemSameOrder(t *testing.T) {
	service, _ := newTestService(t, 3, 1)
	first, _ := service.Claim("spring", "user-a", "claim-a")
	if _, err := service.Redeem("order-1", "redeem-1", []string{first.Code}); err != nil {
		t.Fatalf("initial redeem: %v", err)
	}
	if _, err := service.CancelRedemption("order-1", "cancel-1"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	got, _ := service.Coupon(first.Code)
	if got.Status != "available" {
		t.Fatalf("coupon status = %q, want available", got.Status)
	}
	second, _ := service.Claim("spring", "user-b", "claim-b")
	redeemed, err := service.Redeem("order-1", "redeem-2", []string{second.Code})
	if err != nil {
		t.Fatalf("redeem same order after cancel: %v", err)
	}
	if len(redeemed) != 1 || redeemed[0].Code != second.Code || redeemed[0].Status != "redeemed" || redeemed[0].OrderID != "order-1" {
		t.Fatalf("redeemed coupon = %#v", redeemed[0])
	}
}

func TestCancelAfterRedeemSameOrderIsIdempotent(t *testing.T) {
	service, _ := newTestService(t, 3, 1)
	first, _ := service.Claim("spring", "user-a", "claim-a")
	second, _ := service.Claim("spring", "user-b", "claim-b")
	if _, err := service.Redeem("order-1", "redeem-1", []string{first.Code}); err != nil {
		t.Fatalf("initial redeem: %v", err)
	}
	if _, err := service.CancelRedemption("order-1", "cancel-1"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := service.Redeem("order-1", "redeem-2", []string{second.Code}); err != nil {
		t.Fatalf("redeem same order after cancel: %v", err)
	}
	again, err := service.CancelRedemption("order-1", "cancel-1")
	if err != nil || len(again) != 1 || again[0].Code != first.Code {
		t.Fatalf("idempotent cancel after re-redeem = %#v, %v", again, err)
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
