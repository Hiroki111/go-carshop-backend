package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/mailer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/processor"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/userclient"
	"github.com/stretchr/testify/require"
)

func TestProcess_SendsOneEmailToTheCustomer(t *testing.T) {
	tests := []struct {
		testName  string
		eventType string
	}{
		{testName: "order confirmed", eventType: eventConfirmed},
		{testName: "order cancelled", eventType: eventCancelled},
	}

	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			f := setup(t)

			err := f.processor.Process(context.Background(), encode(t, newEvent("event-1", test.eventType)))

			require.NoError(t, err)
			require.Equal(t, []uint{userID}, f.users.calls, "the customer is looked up by the event's user_id")
			require.Len(t, f.mailer.sent, 1)
			msg := f.mailer.sent[0]
			require.Equal(t, userEmail, msg.To)
			require.NotEmpty(t, msg.Subject)
			require.Contains(t, msg.Body, carName, "the email must say which car the order is about")
		})
	}
}

func TestProcess_RecordsTheEventAsProcessed(t *testing.T) {
	f := setup(t)

	require.NoError(t, f.processor.Process(context.Background(), encode(t, newEvent("event-1", eventConfirmed))))

	require.Equal(t, []string{"event-1"}, processedEventIDs(t, f.db))
}

func TestProcess_SameEventTwiceSendsOneEmail(t *testing.T) {
	f := setup(t)
	value := encode(t, newEvent("event-1", eventConfirmed))

	require.NoError(t, f.processor.Process(context.Background(), value))
	require.NoError(t, f.processor.Process(context.Background(), value))

	require.Len(t, f.mailer.sent, 1)
	require.Len(t, f.users.calls, 1)
	require.Equal(t, []string{"event-1"}, processedEventIDs(t, f.db))
}

func TestProcess_ConfirmedThenCancelledSendsBothEmails(t *testing.T) {
	f := setup(t)

	require.NoError(t, f.processor.Process(context.Background(), encode(t, newEvent("event-1", eventConfirmed))))
	require.NoError(t, f.processor.Process(context.Background(), encode(t, newEvent("event-2", eventCancelled))))

	require.Len(t, f.mailer.sent, 2)
	require.NotEqual(t, f.mailer.sent[0].Subject, f.mailer.sent[1].Subject, "the customer can tell the two emails apart")
	require.Equal(t, []string{"event-1", "event-2"}, processedEventIDs(t, f.db))
}

func TestProcess_IgnoresFieldsItDoesNotKnow(t *testing.T) {
	f := setup(t)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(encode(t, newEvent("event-1", eventConfirmed)), &fields))
	fields["coupon_code"] = "SPRING"
	value, err := json.Marshal(fields)
	require.NoError(t, err)

	require.NoError(t, f.processor.Process(context.Background(), value))

	require.Len(t, f.mailer.sent, 1)
}

func TestProcess_TransientFailureCanBeRetried(t *testing.T) {
	tests := []struct {
		testName string
		fail     func(f *fixture, err error)
	}{
		{testName: "user-service is unavailable", fail: func(f *fixture, err error) { f.users.err = err }},
		{testName: "the mail server is unavailable", fail: func(f *fixture, err error) { f.mailer.err = err }},
	}

	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			f := setup(t)
			value := encode(t, newEvent("event-1", eventConfirmed))
			test.fail(f, errors.New("connection refused"))

			err := f.processor.Process(context.Background(), value)

			require.Error(t, err)
			require.NotErrorIs(t, err, processor.ErrPermanent, "a retry may still succeed")
			require.Empty(t, f.mailer.sent)
			require.Empty(t, processedEventIDs(t, f.db), "an unfinished event must not be recorded as done")

			test.fail(f, nil)
			require.NoError(t, f.processor.Process(context.Background(), value))

			require.Len(t, f.mailer.sent, 1)
			require.Equal(t, []string{"event-1"}, processedEventIDs(t, f.db))
		})
	}
}

func TestProcess_PermanentFailure(t *testing.T) {
	withChange := func(change func(*orderEvent)) []byte {
		event := newEvent("event-1", eventConfirmed)
		change(&event)
		return encode(t, event)
	}

	tests := []struct {
		testName         string
		value            []byte
		expectUserLookup bool
	}{
		{testName: "the user doesn't exist", value: withChange(func(e *orderEvent) { e.UserID = 99 }), expectUserLookup: true},
		{testName: "not valid JSON", value: []byte(`{"event_id": `)},
		{testName: "not JSON at all", value: []byte(`hello`)},
		{testName: "unknown event type", value: withChange(func(e *orderEvent) { e.EventType = "order.shipped" })},
		{testName: "missing event type", value: withChange(func(e *orderEvent) { e.EventType = "" })},
		{testName: "missing event ID", value: withChange(func(e *orderEvent) { e.EventID = "" })},
		{testName: "missing user ID", value: withChange(func(e *orderEvent) { e.UserID = 0 })},
		{testName: "missing occurred_at", value: withChange(func(e *orderEvent) { e.OccurredAt = time.Time{} })},
		{testName: "missing order ID", value: withChange(func(e *orderEvent) { e.OrderID = 0 })},
	}

	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			f := setup(t)

			err := f.processor.Process(context.Background(), test.value)

			require.ErrorIs(t, err, processor.ErrPermanent)
			require.Empty(t, f.mailer.sent)
			require.Empty(t, processedEventIDs(t, f.db))
			if test.expectUserLookup {
				require.Len(t, f.users.calls, 1)
			} else {
				require.Empty(t, f.users.calls, "an invalid event must be rejected before user-service is asked")
			}
		})
	}
}

// The mail server said "no" for good (a mailbox that doesn't exist, say). Trying
// again would get the same answer and hold up every event behind this one, so
// the event is permanent, and leaves no trace.
func TestProcess_TheMailServerRefusesTheMessage(t *testing.T) {
	f := setup(t)
	f.mailer.err = fmt.Errorf("smtp: no such mailbox: %w", mailer.ErrRejected)

	err := f.processor.Process(context.Background(), encode(t, newEvent("event-1", eventConfirmed)))

	require.ErrorIs(t, err, processor.ErrPermanent)
	require.Len(t, f.users.calls, 1)
	require.Empty(t, f.mailer.sent)
	require.Empty(t, processedEventIDs(t, f.db))
}

// user-service said that the request itself is wrong (an impossible user ID, say).
// Asking again would get the same answer and hold up every event behind this one,
// so the event is permanent, and leaves no trace.
func TestProcess_UserServiceRejectsTheUserID(t *testing.T) {
	f := setup(t)
	f.users.err = fmt.Errorf("userclient: unexpected status code 400: %w", userclient.ErrRejected)

	err := f.processor.Process(context.Background(), encode(t, newEvent("event-1", eventConfirmed)))

	require.ErrorIs(t, err, processor.ErrPermanent)
	require.ErrorContains(t, err, "event-1", "the dead-letter reason says which event it is about")
	require.Len(t, f.users.calls, 1)
	require.Empty(t, f.mailer.sent)
	require.Empty(t, processedEventIDs(t, f.db))
}

// The stale-event guard. An event is stale when an email was already sent for a
// newer event of the same order. Sending the older one now would tell the
// customer something that is no longer true.

var firstEventAt = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// eventAt builds an event of the given order that happened at the given time.
func eventAt(eventID, eventType string, orderID uint, occurredAt time.Time) orderEvent {
	event := newEvent(eventID, eventType)
	event.OrderID = orderID
	event.OccurredAt = occurredAt
	return event
}

// The customer cancelled, and the older "confirmed" event only arrives now (a
// retry that finally went through, or a replay). Sending "thank you for your
// order" after "your order is cancelled" would be wrong.
func TestProcess_SkipsAnEventOlderThanOneAlreadySentForTheSameOrder(t *testing.T) {
	f := setup(t)
	cancelled := eventAt("event-2", eventCancelled, 10, firstEventAt.Add(time.Minute))
	confirmed := eventAt("event-1", eventConfirmed, 10, firstEventAt)
	require.NoError(t, f.processor.Process(context.Background(), encode(t, cancelled)))

	err := f.processor.Process(context.Background(), encode(t, confirmed))

	require.NoError(t, err, "a stale event is finished, not failed: retrying or dead-lettering it would help nobody")
	require.Len(t, f.mailer.sent, 1, "only the newer event's email was sent")
	require.Len(t, f.users.calls, 1, "a stale event is dropped before user-service is asked")
	require.Equal(t, []string{"event-2"}, processedEventIDs(t, f.db), "a skipped event is not recorded as sent")
}

func TestProcess_SendsAnEventNewerThanOneAlreadySentForTheSameOrder(t *testing.T) {
	f := setup(t)
	confirmed := eventAt("event-1", eventConfirmed, 10, firstEventAt)
	cancelled := eventAt("event-2", eventCancelled, 10, firstEventAt.Add(time.Minute))

	require.NoError(t, f.processor.Process(context.Background(), encode(t, confirmed)))
	require.NoError(t, f.processor.Process(context.Background(), encode(t, cancelled)))

	require.Len(t, f.mailer.sent, 2)
	require.Equal(t, []string{"event-1", "event-2"}, processedEventIDs(t, f.db))
}

// Two events with the same timestamp can't be ordered, so neither is called
// stale. Skipping one of them could lose an email the customer should get.
func TestProcess_AnEventAtTheSameTimeAsOneAlreadySentIsNotStale(t *testing.T) {
	f := setup(t)
	first := eventAt("event-1", eventConfirmed, 10, firstEventAt)
	second := eventAt("event-2", eventCancelled, 10, firstEventAt)

	require.NoError(t, f.processor.Process(context.Background(), encode(t, first)))
	require.NoError(t, f.processor.Process(context.Background(), encode(t, second)))

	require.Len(t, f.mailer.sent, 2)
	require.Equal(t, []string{"event-1", "event-2"}, processedEventIDs(t, f.db))
}

// A newer event of order 11 says nothing about order 10.
func TestProcess_AnEventOfAnotherOrderIsNeverStale(t *testing.T) {
	f := setup(t)
	otherOrder := eventAt("event-2", eventCancelled, 11, firstEventAt.Add(time.Minute))
	thisOrder := eventAt("event-1", eventConfirmed, 10, firstEventAt)
	require.NoError(t, f.processor.Process(context.Background(), encode(t, otherOrder)))

	require.NoError(t, f.processor.Process(context.Background(), encode(t, thisOrder)))

	require.Len(t, f.mailer.sent, 2)
	require.Equal(t, []string{"event-1", "event-2"}, processedEventIDs(t, f.db))
}

// Only an email that was really sent makes an older event stale. A newer event
// that failed for good sent nothing, so the customer still needs the older one.
func TestProcess_ANewerEventThatSentNothingDoesNotMakeAnOlderOneStale(t *testing.T) {
	f := setup(t)
	f.users.err = userclient.ErrUserNotFound
	cancelled := eventAt("event-2", eventCancelled, 10, firstEventAt.Add(time.Minute))
	confirmed := eventAt("event-1", eventConfirmed, 10, firstEventAt)
	require.ErrorIs(t, f.processor.Process(context.Background(), encode(t, cancelled)), processor.ErrPermanent)
	f.users.err = nil

	require.NoError(t, f.processor.Process(context.Background(), encode(t, confirmed)))

	require.Len(t, f.mailer.sent, 1)
	require.Equal(t, []string{"event-1"}, processedEventIDs(t, f.db))
}

// The guard can only work if the table remembers which order an email was
// about and when the event happened.
func TestProcess_RecordsTheOrderAndTheTimeOfTheEvent(t *testing.T) {
	f := setup(t)
	event := eventAt("event-1", eventConfirmed, 10, firstEventAt)

	require.NoError(t, f.processor.Process(context.Background(), encode(t, event)))

	rows := processedRows(t, f.db)
	require.Len(t, rows, 1)
	require.Equal(t, "event-1", rows[0].EventID)
	require.Equal(t, uint(10), rows[0].OrderID)
	require.True(t, firstEventAt.Equal(rows[0].OccurredAt), "stored %v, want %v", rows[0].OccurredAt, firstEventAt)
}
