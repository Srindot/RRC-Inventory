package main

// Tests for taking over someone else's loan and for the sign-up rate limit.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckHandover(t *testing.T) {
	holderID, otherID := uint(1), uint(2)
	student := authUser{User: User{}, Perms: map[string]bool{PermBorrowItems: true}}
	student.ID = otherID
	staff := authUser{User: User{}, Perms: map[string]bool{PermBorrowItems: true, PermManageInventory: true}}
	staff.ID = 3
	holder := authUser{User: User{}, Perms: map[string]bool{PermBorrowItems: true}}
	holder.ID = holderID

	accountLoan := Loan{UserID: &holderID, BorrowerPhone: "+91 98765 43210"}
	legacyLoan := Loan{BorrowerPhone: "9876543210"} // made before accounts existed

	tests := []struct {
		name       string
		me         authUser
		phone      string
		loan       Loan
		wantDirect bool
		want       error // nil, errHandoverPhone, or any loanUserError
	}{
		// A phone number is no proof for a loan made with an account: the
		// holder confirms instead, whatever phone is given.
		{"account loan asks the holder", student, "", accountLoan, false, nil},
		{"account loan asks the holder even with their phone", student, "98765 43210", accountLoan, false, nil},
		{"legacy loan needs the phone", student, "", legacyLoan, false, errHandoverPhone},
		{"legacy loan with a wrong phone is refused", student, "9999999999", legacyLoan, false, errHandoverPhone},
		{"legacy loan with its phone moves", student, "+91-9876543210", legacyLoan, true, nil},
		{"staff move it directly", staff, "", accountLoan, true, nil},
		{"own loan is refused", holder, "9876543210", accountLoan, false, loanUserError("")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			direct, err := checkHandover(tt.me, tt.phone, tt.loan)
			var userErr loanUserError
			switch {
			case tt.want == nil && err != nil:
				t.Errorf("want allowed, got %v", err)
			case tt.want == errHandoverPhone && !errors.Is(err, errHandoverPhone):
				t.Errorf("want phone mismatch, got %v", err)
			case errors.As(tt.want, &userErr) && !errors.As(err, &userErr):
				t.Errorf("want a user-facing refusal, got %v", err)
			case err == nil && direct != tt.wantDirect:
				t.Errorf("direct = %v, want %v", direct, tt.wantDirect)
			}
		})
	}
}

func TestHandoverQuantity(t *testing.T) {
	loan := Loan{BorrowerName: "Asha", QuantityBorrowed: 4}
	for _, tt := range []struct {
		asked, want int
		wantErr     bool
	}{
		{0, 4, false}, // all of it by default
		{1, 1, false},
		{4, 4, false},
		{5, 0, true},
		{-1, 0, true},
	} {
		got, err := handoverQuantity(tt.asked, loan)
		if (err != nil) != tt.wantErr || got != tt.want {
			t.Errorf("handoverQuantity(%d) = %d, %v; want %d, err %v", tt.asked, got, err, tt.want, tt.wantErr)
		}
	}
}

func TestRegisterIsRateLimited(t *testing.T) {
	registerLimits = newLoginLimiter()
	t.Cleanup(func() { registerLimits = newLoginLimiter() })
	router := newRouter(nil, nil, nil, newLoginLimiter())

	post := func(ip string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/register", strings.NewReader("not json"))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":1234"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}

	// Malformed sign-ups are rejected before the database, but still count.
	for i := 0; i < loginMaxFailures; i++ {
		if code := post("192.0.2.1"); code != http.StatusBadRequest {
			t.Fatalf("attempt %d: want 400, got %d", i+1, code)
		}
	}
	if code := post("192.0.2.1"); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: want 429, got %d", code)
	}
	if code := post("192.0.2.2"); code != http.StatusBadRequest {
		t.Fatalf("another address is not limited: want 400, got %d", code)
	}
}
