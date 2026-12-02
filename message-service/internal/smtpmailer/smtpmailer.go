package smtpmailer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strings"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/mailer"
)

type SMTPMailer struct {
	addr string
	from string
}

func New(addr, from string) *SMTPMailer {
	return &SMTPMailer{addr: addr, from: from}
}

// sessionTimeout bounds one whole conversation with the mail server, in case
// the caller's context has no deadline of its own.
const sessionTimeout = 10 * time.Second

// Send delivers msg to its recipient. A refusal that will not change, such as a
// mailbox that doesn't exist, is reported as mailer.ErrRejected. Any other
// error may go away by itself, so the caller may try again.
func (m *SMTPMailer) Send(ctx context.Context, msg mailer.Message) error {
	recipient, err := mail.ParseAddress(msg.To)
	if err != nil {
		return fmt.Errorf("smtpmailer: the recipient is not a single valid address: %w", err)
	}
	if hasNewLine(recipient.Address) {
		return errors.New("smtpmailer: new line found in the recipient")
	}
	if hasNewLine(msg.Subject) {
		return errors.New("smtpmailer: new line found in the subject")
	}

	if err := m.deliver(ctx, recipient.Address, msg); err != nil {
		// A call that was interrupted by the context fails with a network error
		// ("use of closed network connection"). Say what really happened.
		if ctx.Err() != nil {
			return fmt.Errorf("smtpmailer: stopped: %w: %w", ctx.Err(), err)
		}
		return err
	}
	return nil
}

// deliver has one conversation with the mail server: connect, say who the
// message is from and for, send it, and say goodbye.
func (m *SMTPMailer) deliver(ctx context.Context, to string, msg mailer.Message) error {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", m.addr)
	if err != nil {
		return fmt.Errorf("smtpmailer: connect to %s: %w", m.addr, err)
	}
	defer conn.Close()

	// Closing the connection is what interrupts a call that is waiting for the
	// server. stop takes this back once we are done.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(sessionTimeout))

	host, _, err := net.SplitHostPort(m.addr)
	if err != nil {
		return fmt.Errorf("smtpmailer: address %q: %w", m.addr, err)
	}
	client, err := smtp.NewClient(conn, host) // reads the server's greeting
	if err != nil {
		return fmt.Errorf("smtpmailer: greeting: %w", err)
	}

	if err := client.Mail(m.from); err != nil {
		return fmt.Errorf("smtpmailer: MAIL FROM: %w", err)
	}
	if err := client.Rcpt(to); err != nil {
		return replyError("RCPT TO", err)
	}

	wc, err := client.Data()
	if err != nil {
		return replyError("DATA", err)
	}
	if err := writeMessage(wc, m.from, to, msg); err != nil {
		return fmt.Errorf("smtpmailer: write the message: %w", err)
	}
	if err := wc.Close(); err != nil { // the server's verdict on the whole message
		return replyError("end of message", err)
	}

	// The server has accepted the message. Whether it says goodbye properly is of
	// no interest: reporting a failure now would make the caller send it again.
	_ = client.Quit()
	return nil
}

// replyError describes a failed step. If the server answered with a permanent
// failure (a 5xx code), the error is also a mailer.ErrRejected; anything else
// (a 4xx code, a broken connection) may pass, so it is not.
func replyError(step string, err error) error {
	var reply *textproto.Error
	if errors.As(err, &reply) && reply.Code >= 500 {
		return fmt.Errorf("smtpmailer: %s: %w: %w", step, mailer.ErrRejected, err)
	}
	return fmt.Errorf("smtpmailer: %s: %w", step, err)
}

func hasNewLine(target string) bool {
	return strings.Contains(target, "\r") || strings.Contains(target, "\n")
}

// writeMessage writes a complete email: the header lines, an empty line, then the body.
func writeMessage(w io.Writer, from, to string, msg mailer.Message) error {
	headers := []string{
		"From: " + from,
		"To: " + to,
		"Subject: " + mime.QEncoding.Encode("utf-8", msg.Subject),
		"Date: " + time.Now().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"Content-Transfer-Encoding: quoted-printable",
	}
	// Each header ends with \r\n, and one more \r\n makes the empty line that ends the headers.
	if _, err := io.WriteString(w, strings.Join(headers, "\r\n")+"\r\n\r\n"); err != nil {
		return err
	}

	qp := quotedprintable.NewWriter(w)
	if _, err := qp.Write([]byte(msg.Body)); err != nil {
		return err
	}
	return qp.Close()
}
