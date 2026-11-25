package laravel

import (
	"context"
	"log/slog"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/queue"
	"go.laravel.com/sms"
)

// newTexter returns the application's texter, with Laravel's senders and
// those that config.SMS.Senders adds.
func newTexter(cfg *config.Config, logger *slog.Logger, app *App) (*sms.Texter, error) {
	return sms.New(sms.Options{Config: cfg.SMS, Queue: app.queueSMS, Logger: logger})
}

// queueSMS dispatches a job that sends the message, encrypted with the
// application key.
func (a *App) queueSMS(ctx context.Context, message sms.QueuedMessage, encoded []byte) error {
	sealed, err := a.seal(encoded)
	if err != nil {
		return err
	}

	return a.dispatchDelivery(ctx, message.Connection, message.Queue, message.Delay, deliverSMS{Sender: message.Sender, Message: sealed})
}

// deliverSMS is the job that sends a queued text message through a
// sender. Sender names the sender in the clear, so a failed job shows
// where it was going, while the message stays encrypted.
type deliverSMS struct {
	Sender  string `json:"sender"`
	Message string `json:"message"`
}

func (deliverSMS) JobName() string { return "laravel.sms.deliver" }

func (deliverSMS) JobOptions() queue.Options { return deliveryOptions }

func (j deliverSMS) Handle(ctx context.Context) error {
	data, err := openDelivery(ctx, j.Message)
	if err != nil {
		return err
	}
	texter := scope.Get[interface{ SMS() *sms.Texter }](ctx, "laravel.deliverSMS").SMS()

	return settle(texter.Deliver(ctx, j.Sender, data))
}
