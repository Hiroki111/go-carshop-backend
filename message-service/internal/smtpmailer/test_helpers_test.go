package smtpmailer_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/mailer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/smtpmailer"
	"github.com/stretchr/testify/require"
)

const (
	sender    = "carshop@example.com"
	recipient = "alice@example.com"
)

// aMessage is an ordinary email to the recipient.
func aMessage() mailer.Message {
	return mailer.Message{
		To:      recipient,
		Subject: "Thank you for your order!",
		Body:    "Hi Alice,\n\nWe received your order for a Skoda Octavia.",
	}
}

// received is what the fake server was handed by the mailer: the SMTP
// envelope, and the raw message that came after DATA.
type received struct {
	from string
	to   []string
	data []byte
}

type behaviour int

const (
	behaveNormally behaviour = iota
	// behaveStalling accepts the connection and then says nothing at all.
	behaveStalling
	// behaveDroppingOnMailFrom hangs up when it receives MAIL FROM.
	behaveDroppingOnMailFrom
)

// fakeSMTPServer is a small SMTP server, just enough for the mailer to talk to.
// It listens on a random local port and keeps what it was sent. Behaviour is
// chosen before the mailer connects.
type fakeSMTPServer struct {
	addr string
	ln   net.Listener

	mu        sync.Mutex
	behaviour behaviour
	// rcptReply and dataReply, if set, are sent as the answer to RCPT TO and DATA
	// instead of the usual success, e.g. "550 5.1.1 no such mailbox".
	rcptReply string
	dataReply string
	conns     []net.Conn
	messages  []received
}

func startSMTPServer(t *testing.T) *fakeSMTPServer {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	s := &fakeSMTPServer{addr: ln.Addr().String(), ln: ln}
	go s.serve()
	t.Cleanup(s.Close)
	return s
}

// Close stops the server and hangs up on every client. It is safe to call twice.
func (s *fakeSMTPServer) Close() {
	_ = s.ln.Close()

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, conn := range s.conns {
		_ = conn.Close()
	}
}

func (s *fakeSMTPServer) Stall() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.behaviour = behaveStalling
}

func (s *fakeSMTPServer) DropOnMailFrom() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.behaviour = behaveDroppingOnMailFrom
}

func (s *fakeSMTPServer) RejectRecipientWith(reply string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rcptReply = reply
}

func (s *fakeSMTPServer) RejectDataWith(reply string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dataReply = reply
}

// Messages returns every message the server accepted.
func (s *fakeSMTPServer) Messages() []received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.messages)
}

func (s *fakeSMTPServer) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return // the listener was closed
		}
		s.mu.Lock()
		s.conns = append(s.conns, conn)
		s.mu.Unlock()
		go s.handle(conn)
	}
}

func (s *fakeSMTPServer) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	s.mu.Lock()
	behaviour, rcptReply, dataReply := s.behaviour, s.rcptReply, s.dataReply
	s.mu.Unlock()

	if behaviour == behaveStalling {
		_, _ = io.Copy(io.Discard, conn) // returns when the client gives up
		return
	}

	reply := func(line string) { _, _ = fmt.Fprintf(conn, "%s\r\n", line) }
	reader := bufio.NewReader(conn)
	reply("220 fake ESMTP ready")

	var from string
	var to []string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")

		switch command := strings.ToUpper(line); {
		case strings.HasPrefix(command, "MAIL FROM:"):
			if behaviour == behaveDroppingOnMailFrom {
				return
			}
			from, to = addressIn(line), nil
			reply("250 OK")
		case strings.HasPrefix(command, "RCPT TO:"):
			if rcptReply != "" {
				reply(rcptReply)
				continue
			}
			to = append(to, addressIn(line))
			reply("250 OK")
		case command == "DATA":
			if dataReply != "" {
				reply(dataReply)
				continue
			}
			reply("354 go ahead, end with <CRLF>.<CRLF>")
			data, ok := readData(reader)
			if !ok {
				return
			}
			s.mu.Lock()
			s.messages = append(s.messages, received{from: from, to: to, data: data})
			s.mu.Unlock()
			reply("250 OK queued")
		case command == "QUIT":
			reply("221 bye")
			return
		default: // EHLO, HELO, RSET, NOOP
			reply("250 OK")
		}
	}
}

// addressIn returns what sits between < and > in a MAIL FROM or RCPT TO line.
func addressIn(line string) string {
	start, end := strings.Index(line, "<"), strings.LastIndex(line, ">")
	if start == -1 || end < start {
		return ""
	}
	return line[start+1 : end]
}

// readData reads a message up to the line holding a single dot, and undoes the
// dot-stuffing: a line the client started with a dot had one more put in front.
func readData(reader *bufio.Reader) (data []byte, ok bool) {
	var buf bytes.Buffer
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, false
		}
		if line == ".\r\n" || line == ".\n" {
			return buf.Bytes(), true
		}
		buf.WriteString(strings.TrimPrefix(line, "."))
	}
}

// delivered is a received message, read the way a mail program would read it.
type delivered struct {
	from, to string
	subject  string
	date     time.Time
	charset  string
	// body has its transfer encoding undone, its line endings turned into \n and
	// its trailing newlines removed.
	body string
}

// read parses what the server received. It doesn't care how the mailer chose to
// encode the message (plain, quoted-printable, base64), only what it decodes to.
func read(t *testing.T, msg received) delivered {
	t.Helper()

	parsed, err := mail.ReadMessage(bytes.NewReader(msg.data))
	require.NoError(t, err, "the message must be a valid email")

	address := func(header string) string {
		a, err := mail.ParseAddress(parsed.Header.Get(header))
		require.NoError(t, err, "the %s header must hold an address", header)
		return a.Address
	}

	subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	require.NoError(t, err)

	date, err := parsed.Header.Date()
	require.NoError(t, err, "the message must have a valid Date header")

	_, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	require.NoError(t, err, "the message must say what its content is")

	raw, err := io.ReadAll(parsed.Body)
	require.NoError(t, err)
	switch strings.ToLower(parsed.Header.Get("Content-Transfer-Encoding")) {
	case "quoted-printable":
		raw, err = io.ReadAll(quotedprintable.NewReader(bytes.NewReader(raw)))
		require.NoError(t, err)
	case "base64":
		raw, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(raw)), ""))
		require.NoError(t, err)
	}

	return delivered{
		from:    address("From"),
		to:      address("To"),
		subject: subject,
		date:    date,
		charset: strings.ToLower(params["charset"]),
		body:    strings.TrimRight(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n"),
	}
}

func newMailer(server *fakeSMTPServer) *smtpmailer.SMTPMailer {
	return smtpmailer.New(server.addr, sender)
}

// sendWithin calls Send and fails the test if it doesn't return within a few
// seconds, instead of letting the whole test run hang.
func sendWithin(t *testing.T, ctx context.Context, m *smtpmailer.SMTPMailer, msg mailer.Message) error {
	t.Helper()

	done := make(chan error, 1)
	go func() { done <- m.Send(ctx, msg) }()

	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("Send did not return in time")
		return nil
	}
}
