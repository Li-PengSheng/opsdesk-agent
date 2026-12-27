package mq

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/rabbitmq/amqp091-go"
)

// Publisher owns an AMQP channel and its confirmation streams. publishMu enforces one in-flight
// publish so the next notification consumed always belongs to the current message.
type Publisher struct {
	ch        *amqp091.Channel
	queueName string
	confirms  <-chan amqp091.Confirmation
	returns   <-chan amqp091.Return
	closed    <-chan *amqp091.Error
	publishMu sync.Mutex
}

// Dial opens an AMQP connection to url; the caller owns and must close it.
func Dial(url string) (*amqp091.Connection, error) {
	return amqp091.Dial(url)
}

// DeclareQueue creates a durable queue that survives broker restarts; redeclaring it with the
// same properties is safe for both the API publisher and worker startup paths.
func DeclareQueue(ch *amqp091.Channel, queueName string) error {
	_, err := ch.QueueDeclare(
		queueName,
		true,  // durable
		false, // autoDelete
		false, // exclusive
		false, // noWait
		nil,   // arguments
	)
	return err
}

// NewPublisher declares the queue, enables publisher confirms, and registers notifications
// before returning so the first Publish cannot race listener setup.
func NewPublisher(conn *amqp091.Connection, queueName string) (*Publisher, error) {
	ch, err := conn.Channel()
	if err != nil {
		return nil, err
	}
	err = DeclareQueue(ch, queueName)
	if err != nil {
		_ = ch.Close()
		return nil, err
	}
	err = ch.Confirm(false)
	if err != nil {
		_ = ch.Close()
		return nil, err
	}

	confirms := ch.NotifyPublish(make(chan amqp091.Confirmation, 1))
	returns := ch.NotifyReturn(make(chan amqp091.Return, 1))
	closed := ch.NotifyClose(make(chan *amqp091.Error, 1))
	return &Publisher{
		ch:        ch,
		queueName: queueName,
		confirms:  confirms,
		returns:   returns,
		closed:    closed,
	}, nil
}

// Publish sends a persistent JSON message as mandatory and waits for both routing outcome and
// publisher confirmation. It returns nil only when the broker ACKs and no basic.return was received.
func (p *Publisher) Publish(ctx context.Context, body []byte) error {
	p.publishMu.Lock()
	defer p.publishMu.Unlock()

	msg := amqp091.Publishing{
		DeliveryMode: amqp091.Persistent,
		ContentType:  "application/json",
		Body:         body,
	}
	if err := p.ch.PublishWithContext(
		ctx, "", p.queueName, true, false, msg,
	); err != nil {
		_ = p.ch.Close()
		return fmt.Errorf("publish message: %w", err)
	}

	returned := false
	for {
		select {
		case ret, ok := <-p.returns:
			if !ok {
				return errors.New("AMQP return channel closed")
			}
			_ = ret // 可保存 ret，用于错误信息
			returned = true
			// Return arrives before its ACK; consume that ACK before returning or the next
			// Publish could mistake the stale confirmation for its own.

		case confirmation, ok := <-p.confirms:
			if !ok {
				return errors.New("AMQP confirmation channel closed")
			}

			// confirm 可能先被 select 选中；再非阻塞检查一次 return。
			if !returned {
				select {
				case _, ok := <-p.returns:
					returned = ok
				default:
				}
			}

			if returned {
				return errors.New("message was returned as unroutable")
			}
			if !confirmation.Ack {
				return errors.New("broker negatively acknowledged publish")
			}
			return nil

		case closeErr, ok := <-p.closed:
			if ok && closeErr != nil {
				return fmt.Errorf("AMQP channel closed: %w", closeErr)
			}
			return errors.New("AMQP channel closed")

		case <-ctx.Done():
			_ = p.ch.Close() // 取消后当前 Publisher 不再复用
			return ctx.Err()
		}
	}

}

// Close closes the channel owned by this publisher; the caller retains ownership of the connection.
func (p *Publisher) Close() error {
	if p == nil || p.ch == nil {
		return nil
	}
	return p.ch.Close()
}

// Consume configures a finite prefetch and disables auto-ack. An optional consumerTag lets the
// caller stop intake with Channel.Cancel while leaving in-flight deliveries unacknowledged.
func Consume(ch *amqp091.Channel, queueName string, prefetch int, consumerTags ...string) (<-chan amqp091.Delivery, error) {
	if prefetch <= 0 {
		return nil, errors.New("prefetch must be positive")
	}
	err := DeclareQueue(ch, queueName)
	if err != nil {
		return nil, err
	}
	if err := ch.Qos(prefetch, 0, false); err != nil {
		return nil, err
	}
	consumerTag := ""
	if len(consumerTags) > 0 {
		consumerTag = consumerTags[0]
	}
	msgs, err := ch.Consume(queueName, consumerTag, false, false, false, false, nil)
	if err != nil {
		return nil, err
	}
	return msgs, nil
}
