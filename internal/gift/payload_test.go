package gift

import (
	"testing"

	"github.com/google/uuid"
)

func TestGiftBroadcastPayload(t *testing.T) {
	msg := "nice one"
	p := giftBroadcastPayload(uuid.New(), uuid.New(), uuid.New(), uuid.New(),
		"sender_handle_value", "rose", "Rose", nil, 5, 250, 1250, 5000, &msg)
	if p["sender_handle"] != "sender_handle_value" {
		t.Errorf("sender_handle = %v", p["sender_handle"])
	}
	if p["stage_raised_coins"] != 1250 || p["stage_goal_coins"] != 5000 {
		t.Errorf("stage totals = %v/%v", p["stage_raised_coins"], p["stage_goal_coins"])
	}
}
