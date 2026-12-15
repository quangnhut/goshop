// Package events defines the messages services exchange through Redis Streams.
package events

const (
	// OrdersStream carries order events.
	OrdersStream = "goshop:orders"
	// DeadLetterStream keeps the events that failed every attempt.
	DeadLetterStream = "goshop:orders:dead"
	// WorkerGroup is the consumer group shared by every worker replica.
	WorkerGroup = "worker"

	// TypeOrderCreated is published once stock is reserved and the order is placed.
	TypeOrderCreated = "order.created"
)

// Fields of a stream entry.
const (
	FieldType    = "type"
	FieldPayload = "payload"
	FieldTrace   = "trace"
	FieldError   = "error"
)

// OrderCreated is the payload of TypeOrderCreated. It carries IDs only: consumers
// look up personal data instead of leaving copies of it in the stream.
type OrderCreated struct {
	OrderID string `json:"order_id"`
	UserID  string `json:"user_id"`
}
