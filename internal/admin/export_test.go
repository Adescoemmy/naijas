package admin

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"naija-stream-auth/internal/payment"
)

func TestWriteTransactionsCSV(t *testing.T) {
	expires := time.Date(2026, 12, 27, 11, 15, 0, 0, time.UTC)
	txs := []payment.Transaction{{
		ID: uuid.New(), TxRef: "ref-1", Gateway: "paystack",
		PaymentMethod: "bank_transfer", Purpose: "event_pass", TargetID: "tier-1",
		Currency: "NGN", AmountMinor: 500000, Status: "pending",
		ExpiresAt: &expires, CreatedAt: expires, UpdatedAt: expires,
	}}
	var buf bytes.Buffer
	if err := writeTransactionsCSV(&buf, txs); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want header + 1 row, got %d lines:\n%s", len(lines), buf.String())
	}
	if !strings.HasPrefix(lines[0], "id,tx_ref,user_id,guest_email,gateway,payment_method,") {
		t.Errorf("unexpected header: %s", lines[0])
	}
	if !strings.Contains(lines[1], "ref-1") || !strings.Contains(lines[1], "bank_transfer") ||
		!strings.Contains(lines[1], "2026-12-27T11:15:00Z") {
		t.Errorf("row missing expected fields: %s", lines[1])
	}
}
