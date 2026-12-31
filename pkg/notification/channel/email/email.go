// Package email sends messages by email, through an SMTP server.
package email

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/spec"
)

const (
	// acceptTimeout is how long the server has to accept a message once it has all of
	// it, which is when it scans it.
	acceptTimeout = 5 * time.Minute
	// quitTimeout is how long the server has to answer once the message is accepted.
	quitTimeout = 5 * time.Second
	// recipientTimeout is what each recipient adds to the time the server has before the
	// message itself. Some servers are slow to check an address.
	recipientTimeout = 10 * time.Second
)

// Spec holds the settings of the channel.
type Spec struct {
	// Host is the SMTP server, as host:port. The connection is encrypted with STARTTLS
	// when the server offers it.
	Host string
	From string
	// To lists the recipients, unless the rules set their own.
	To []string
	// Helo is the name Udash gives itself to the server, the name of the host by default.
	// Some servers want a full domain name.
	Helo string
	// Username and Password are only needed when the server asks for them. They are never
	// sent over an unencrypted connection, except to localhost.
	Username     string
	Password     string
	PasswordEnv  string
	PasswordFile string
}

// Channel sends messages by email, through an SMTP server.
type Channel struct {
	addr string
	// host is the name the certificate of the server must be valid for.
	host string
	auth smtp.Auth
	helo string
	from *mail.Address
	to   []*mail.Address
	// commandTimeout is how long the server has to answer a command.
	commandTimeout time.Duration
}

var (
	_ channel.Slow      = (*Channel)(nil)
	_ channel.Addressed = (*Channel)(nil)
)

// New builds a channel from its spec.
func New(raw map[string]any) (channel.Channel, error) {
	settings := Spec{}
	if err := spec.Decode(raw, &settings); err != nil {
		return nil, err
	}

	host, port, err := net.SplitHostPort(settings.Host)
	if err != nil || host == "" || port == "" {
		return nil, fmt.Errorf("host must look like \"smtp.example.com:587\", got %q", settings.Host)
	}
	if port == "465" {
		return nil, errors.New("port 465 expects TLS from the start, which is not supported: use the STARTTLS port of the server, usually 587")
	}

	from, err := mail.ParseAddress(settings.From)
	if err != nil {
		return nil, fmt.Errorf("from %q is not an email address: %w", settings.From, err)
	}
	recipients, err := parseRecipients(settings.To)
	if err != nil {
		return nil, fmt.Errorf("to: %w", err)
	}

	if strings.ContainsAny(settings.Helo, " \t\r\n") {
		return nil, fmt.Errorf("helo must be a host name, got %q", settings.Helo)
	}
	helo := settings.Helo
	if helo == "" {
		if name, err := os.Hostname(); err == nil && name != "" {
			helo = name
		} else {
			helo = "localhost"
		}
	}

	password, err := spec.ResolveSecret("password", settings.Password, settings.PasswordEnv, settings.PasswordFile)
	if err != nil {
		return nil, err
	}
	if (settings.Username == "") != (password == "") {
		return nil, errors.New("username and password must be set together")
	}

	c := &Channel{addr: settings.Host, host: host, helo: helo, from: from, to: recipients, commandTimeout: channel.SendTimeout}
	if settings.Username != "" {
		c.auth = smtp.PlainAuth("", settings.Username, password, host)
	}
	return c, nil
}

func parseRecipients(list []string) ([]*mail.Address, error) {
	recipients := make([]*mail.Address, 0, len(list))
	for _, address := range list {
		recipient, err := mail.ParseAddress(address)
		if err != nil {
			return nil, fmt.Errorf("%q is not an email address: %w", address, err)
		}
		recipients = append(recipients, recipient)
	}
	return recipients, nil
}

// HasRecipients tells whether the channel has recipients of its own.
func (c *Channel) HasRecipients() bool {
	return len(c.to) > 0
}

// WithRecipients returns a copy of the channel for other recipients.
func (c *Channel) WithRecipients(list []string) (channel.Channel, error) {
	recipients, err := parseRecipients(list)
	if err != nil {
		return nil, err
	}
	other := *c
	other.to = recipients
	return &other, nil
}

// Timeout leaves a server the time to scan a message before accepting it. Giving up on one
// which accepts it in the end would send it again.
func (c *Channel) Timeout() time.Duration {
	return c.envelopeTimeout() + acceptTimeout
}

// envelopeTimeout is how long the server has to take everything but the message itself.
func (c *Channel) envelopeTimeout() time.Duration {
	return channel.SendTimeout + time.Duration(len(c.to))*recipientTimeout
}

// Send does not rely on notify, whose email service can neither be interrupted nor time
// out: a message it was given up on could still be sent, once per attempt.
func (c *Channel) Send(ctx context.Context, m channel.Message) error {
	err := c.send(ctx, m)
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("waiting for the SMTP server: %w", ctx.Err())
	}
	return err
}

func (c *Channel) send(ctx context.Context, m channel.Message) error {
	if len(c.to) == 0 {
		return errors.New("no recipient")
	}

	dialer := net.Dialer{Timeout: channel.SendTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", c.addr)
	if err != nil {
		return fmt.Errorf("connecting to the SMTP server: %w", err)
	}
	defer func() { _ = conn.Close() }()

	// Closing the connection is what interrupts the exchange once ctx is done.
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()

	// Every step gets its own time, so that a long list of recipients does not use it all up.
	// A limit still covers the steps together.
	envelopeDeadline := time.Now().Add(c.envelopeTimeout())
	extend := func() error {
		deadline := time.Now().Add(c.commandTimeout)
		if deadline.After(envelopeDeadline) {
			deadline = envelopeDeadline
		}
		return conn.SetDeadline(deadline)
	}
	if err := extend(); err != nil {
		return err
	}

	client, err := smtp.NewClient(conn, c.host)
	if err != nil {
		return fmt.Errorf("greeting the SMTP server: %w", err)
	}

	if err := client.Hello(c.helo); err != nil {
		return fmt.Errorf("introducing itself as %q to the SMTP server: %w", c.helo, err)
	}

	if ok, _ := client.Extension("STARTTLS"); ok {
		if err := client.StartTLS(&tls.Config{ServerName: c.host, MinVersion: tls.VersionTLS12}); err != nil {
			return fmt.Errorf("encrypting the SMTP connection: %w", err)
		}
	}
	if c.auth != nil {
		if ok, _ := client.Extension("AUTH"); !ok {
			return errors.New("the SMTP server does not support authentication")
		}
		if err := client.Auth(c.auth); err != nil {
			return fmt.Errorf("authenticating to the SMTP server: %w", err)
		}
	}

	if err := client.Mail(c.from.Address); err != nil {
		return fmt.Errorf("sending from %q: %w", c.from.Address, err)
	}
	refused := []error{}
	for _, to := range c.to {
		if err := extend(); err != nil {
			return err
		}
		err := client.Rcpt(to.Address)
		if err == nil {
			continue
		}
		err = fmt.Errorf("sending to %q: %w", to.Address, err)

		// A refused address, such as a deleted or full mailbox, must not keep the others from
		// getting the message. Trying it again later would send it to them twice. 421 is not
		// about the address: the server is closing the connection.
		var answer *textproto.Error
		if !errors.As(err, &answer) || answer.Code == 421 {
			return err
		}
		refused = append(refused, err)
	}
	if len(refused) == len(c.to) {
		return errors.Join(refused...)
	}
	for _, err := range refused {
		logrus.Warnf("notification email: %s", channel.CleanError(err))
	}

	if err := extend(); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("sending the email: %w", err)
	}
	if _, err := w.Write(c.content(m, time.Now())); err != nil {
		return fmt.Errorf("sending the email: %w", err)
	}
	if err := conn.SetDeadline(time.Now().Add(acceptTimeout)); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("sending the email: %w", err)
	}

	// The server accepted the message, so failing to say goodbye does not matter.
	if err := conn.SetDeadline(time.Now().Add(quitTimeout)); err == nil {
		_ = client.Quit()
	}
	return nil
}

// content writes m as an email. The headers are folded, since a line cannot be longer than
// 998 characters.
func (c *Channel) content(m channel.Message, now time.Time) []byte {
	to := make([]string, 0, len(c.to))
	for _, recipient := range c.to {
		to = append(to, recipient.String())
	}
	_, domain, _ := strings.Cut(c.from.Address, "@")

	b := bytes.Buffer{}
	for _, header := range [][2]string{
		{"From", c.from.String()},
		{"To", strings.Join(to, ",\r\n ")},
		// A long subject is encoded as several words.
		{"Subject", strings.ReplaceAll(mime.QEncoding.Encode("UTF-8", m.Subject), "?= =?", "?=\r\n =?")},
		{"Date", now.Format(time.RFC1123Z)},
		{"Message-ID", "<" + rand.Text() + "@" + domain + ">"},
		{"MIME-Version", "1.0"},
		// The text holds titles coming from reports, which HTML would interpret.
		{"Content-Type", "text/plain; charset=UTF-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
	} {
		b.WriteString(header[0] + ": " + header[1] + "\r\n")
	}
	b.WriteString("\r\n")

	// Writing to a buffer never fails.
	w := quotedprintable.NewWriter(&b)
	_, _ = w.Write([]byte(m.Text))
	_ = w.Close()
	return b.Bytes()
}
