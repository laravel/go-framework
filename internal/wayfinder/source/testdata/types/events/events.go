package events

import (
	"fmt"

	"go.laravel.com/broadcast"
)

// OrderShipped is sent when an order ships.
type OrderShipped struct {
	OrderID int64  `json:"order_id"`
	Note    string `json:"-"`
}

func (e OrderShipped) BroadcastOn() []broadcast.Channel {
	return []broadcast.Channel{broadcast.Private(fmt.Sprintf("orders.%d", e.OrderID))}
}

// Pinged has a custom name and payload.
type Pinged struct{}

func (Pinged) BroadcastOn() []broadcast.Channel { return nil }
func (Pinged) BroadcastAs() string              { return "ping" }
func (Pinged) BroadcastWith() any {
	return map[string]any{"at": "now"}
}
