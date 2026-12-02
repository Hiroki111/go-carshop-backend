package smtpmailer_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/mailer"
	"github.com/stretchr/testify/require"
)

func TestSend_DeliversTheMessageToTheRecipient(t *testing.T) {
	server := startSMTPServer(t)

	err := newMailer(server).Send(context.Background(), aMessage())

	require.NoError(t, err)
	messages := server.Messages()
	require.Len(t, messages, 1)
	require.Equal(t, sender, messages[0].from, "the envelope sender is the configured one")
	require.Equal(t, []string{recipient}, messages[0].to, "the envelope has the recipient, and only the recipient")
}

func TestSend_TheMessageHasTheHeadersAMailProgramNeeds(t *testing.T) {
	server := startSMTPServer(t)
	msg := aMessage()

	require.NoError(t, newMailer(server).Send(context.Background(), msg))

	require.Len(t, server.Messages(), 1)
	got := read(t, server.Messages()[0])
	require.Equal(t, sender, got.from)
	require.Equal(t, recipient, got.to)
	require.Equal(t, msg.Subject, got.subject)
	require.WithinDuration(t, time.Now(), got.date, time.Minute, "the Date header says when the email was sent")
}

// A line that starts with a dot is doubled on the wire, and a line with only a
// dot would otherwise end the message early. Both must arrive as written.
func TestSend_TheBodyArrivesAsWritten(t *testing.T) {
	server := startSMTPServer(t)
	msg := aMessage()
	msg.Body = "Hi Alice,\n\n.hidden line\n.\nbye"

	require.NoError(t, newMailer(server).Send(context.Background(), msg))

	require.Len(t, server.Messages(), 1)
	require.Equal(t, msg.Body, read(t, server.Messages()[0]).body)
}

func TestSend_NonASCIIText(t *testing.T) {
	server := startSMTPServer(t)
	msg := aMessage()
	msg.Subject = "Škoda Octavia – order confirmed"
	msg.Body = "Hi Zoë,\n\nWe received your order for a Škoda Octavia (1 234 500 Kč)."

	require.NoError(t, newMailer(server).Send(context.Background(), msg))

	require.Len(t, server.Messages(), 1)
	got := read(t, server.Messages()[0])
	require.Equal(t, msg.Subject, got.subject)
	require.Equal(t, msg.Body, got.body)
	require.Equal(t, "utf-8", got.charset, "the message must say that it is UTF-8")
}

func TestSend_SeveralMessagesInARow(t *testing.T) {
	server := startSMTPServer(t)
	m := newMailer(server)
	first, second := aMessage(), aMessage()
	first.Subject, second.Subject = "First", "Second"

	require.NoError(t, m.Send(context.Background(), first))
	require.NoError(t, m.Send(context.Background(), second))

	messages := server.Messages()
	require.Len(t, messages, 2)
	require.Equal(t, "First", read(t, messages[0]).subject)
	require.Equal(t, "Second", read(t, messages[1]).subject)
}

// The address comes from user-service and the subject holds the car name, so
// neither may be allowed to add a header (or a recipient) of its own.
func TestSend_RefusesAMessageThatCouldInjectHeaders(t *testing.T) {
	tests := []struct {
		name   string
		change func(*mailer.Message)
	}{
		{name: "a line break in the recipient", change: func(m *mailer.Message) { m.To = recipient + "\r\nBcc: evil@example.com" }},
		{name: "a line feed in the recipient", change: func(m *mailer.Message) { m.To = recipient + "\nBcc: evil@example.com" }},
		{name: "a line break in the subject", change: func(m *mailer.Message) { m.Subject = "Hello\r\nBcc: evil@example.com" }},
		{name: "a line feed in the subject", change: func(m *mailer.Message) { m.Subject = "Hello\nBcc: evil@example.com" }},
		{name: "a carriage return in the subject", change: func(m *mailer.Message) { m.Subject = "Hello\rBcc: evil@example.com" }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := startSMTPServer(t)
			msg := aMessage()
			test.change(&msg)

			err := newMailer(server).Send(context.Background(), msg)

			require.Error(t, err)
			require.False(t, errors.Is(err, mailer.ErrRejected), "the server never had a say")
			require.Empty(t, server.Messages())
		})
	}
}

func TestSend_RefusesARecipientThatIsNotOneAddress(t *testing.T) {
	tests := []struct {
		name string
		to   string
	}{
		{name: "empty", to: ""},
		{name: "not an address", to: "alice"},
		{name: "two addresses", to: "alice@example.com, bob@example.com"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := startSMTPServer(t)
			msg := aMessage()
			msg.To = test.to

			err := newMailer(server).Send(context.Background(), msg)

			require.Error(t, err)
			require.False(t, errors.Is(err, mailer.ErrRejected), "the server never had a say")
			require.Empty(t, server.Messages())
		})
	}
}

// A 5xx answer is a final "no": sending the same message again will get the
// same answer, so the caller must be able to tell it from a temporary failure.
func TestSend_TheServerRefusesTheMessageForGood(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*fakeSMTPServer)
	}{
		{name: "the recipient is refused", setup: func(s *fakeSMTPServer) { s.RejectRecipientWith("550 5.1.1 no such mailbox") }},
		{name: "the message is refused", setup: func(s *fakeSMTPServer) { s.RejectDataWith("554 5.6.0 message refused") }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := startSMTPServer(t)
			test.setup(server)

			err := newMailer(server).Send(context.Background(), aMessage())

			require.ErrorIs(t, err, mailer.ErrRejected)
			require.Empty(t, server.Messages())
		})
	}
}

// A 4xx answer, a broken connection and a missing server may all go away by
// themselves. None of them may be reported as a final "no".
func TestSend_TroubleThatMayPassIsNotARefusal(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*fakeSMTPServer)
	}{
		{name: "the server is busy (421)", setup: func(s *fakeSMTPServer) { s.RejectRecipientWith("421 4.3.2 service not available") }},
		{name: "the server asks to try later (451)", setup: func(s *fakeSMTPServer) { s.RejectRecipientWith("451 4.3.0 try again later") }},
		{name: "the server is out of space (452)", setup: func(s *fakeSMTPServer) { s.RejectDataWith("452 4.3.1 insufficient storage") }},
		{name: "the server hangs up in the middle", setup: func(s *fakeSMTPServer) { s.DropOnMailFrom() }},
		{name: "nobody is listening", setup: func(s *fakeSMTPServer) { s.Close() }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := startSMTPServer(t)
			test.setup(server)

			err := sendWithin(t, context.Background(), newMailer(server), aMessage())

			require.Error(t, err)
			require.False(t, errors.Is(err, mailer.ErrRejected), "a retry may still succeed")
			require.Empty(t, server.Messages())
		})
	}
}

// The server accepts the connection and then never speaks. Only the context can
// end that, and the error must say that it was the context.
func TestSend_StopsWhenTheCallerGivesUp(t *testing.T) {
	t.Run("context cancelled", func(t *testing.T) {
		server := startSMTPServer(t)
		server.Stall()
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)
		defer cancel()

		err := sendWithin(t, ctx, newMailer(server), aMessage())

		require.ErrorIs(t, err, context.Canceled)
		require.False(t, errors.Is(err, mailer.ErrRejected))
	})

	t.Run("deadline exceeded", func(t *testing.T) {
		server := startSMTPServer(t)
		server.Stall()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		err := sendWithin(t, ctx, newMailer(server), aMessage())

		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.False(t, errors.Is(err, mailer.ErrRejected))
	})
}
