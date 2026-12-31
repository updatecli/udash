package email

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/updatecli/udash/pkg/notification/channel"
	"github.com/updatecli/udash/pkg/notification/channel/channeltest"
)

// serveSMTP accepts one message on conn, and returns what it got as data. It refuses the
// recipients whose address holds "gone" for good, and "full" for now.
func serveSMTP(conn net.Conn) string {
	defer conn.Close()
	r := bufio.NewReader(conn)
	reply := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
	reply("220 test")
	data := strings.Builder{}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return data.String()
		}
		if strings.Contains(line, "slow") {
			time.Sleep(100 * time.Millisecond)
		}
		if strings.HasPrefix(line, "RCPT") && strings.Contains(line, "gone") {
			reply("550 5.1.1 user unknown")
			continue
		}
		if strings.HasPrefix(line, "RCPT") && strings.Contains(line, "full") {
			reply("452 4.2.2 mailbox full")
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(line)) {
		case "DATA":
			reply("354 go")
			for {
				line, err := r.ReadString('\n')
				if err != nil || line == ".\r\n" {
					break
				}
				data.WriteString(line)
			}
			reply("250 ok")
		case "QUIT":
			reply("221 bye")
			return data.String()
		default:
			reply("250 ok")
		}
	}
}

func TestChannel(t *testing.T) {
	newChannel := func(t *testing.T) (channel.Channel, net.Listener) {
		t.Helper()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = l.Close() })
		c, err := New(map[string]any{"host": l.Addr().String(), "from": "udash@example.com", "to": []any{"a@example.com", "b@example.com"}})
		require.NoError(t, err)
		return c, l
	}

	t.Run("sends plain text", func(t *testing.T) {
		c, l := newChannel(t)
		got := make(chan string, 1)
		go func() {
			conn, err := l.Accept()
			if err != nil {
				got <- ""
				return
			}
			got <- serveSMTP(conn)
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		require.NoError(t, c.Send(ctx, channeltest.Message))
		data := <-got
		assert.Contains(t, data, "Subject: Subject\r\n")
		assert.Contains(t, data, "text/plain")
		assert.NotContains(t, data, "text/html")
		assert.Contains(t, data, "Some <!channel> & text")
	})

	t.Run("a refused address does not stop the others", func(t *testing.T) {
		for _, tt := range []struct {
			to   []any
			want string
		}{
			{[]any{"gone@example.com", "b@example.com"}, ""},
			{[]any{"a@example.com", "full@example.com"}, ""},
			{[]any{"full@example.com"}, "mailbox full"},
			{[]any{"gone@example.com", "gone2@example.com"}, "user unknown"},
		} {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			got := make(chan string, 1)
			go func() {
				conn, err := l.Accept()
				if err != nil {
					got <- ""
					return
				}
				got <- serveSMTP(conn)
			}()

			c, err := New(map[string]any{"host": l.Addr().String(), "from": "udash@example.com", "to": tt.to})
			require.NoError(t, err)
			err = c.Send(context.Background(), channeltest.Message)
			data := <-got
			if tt.want == "" {
				require.NoError(t, err)
				assert.Contains(t, data, "Subject: Subject")
			} else {
				require.ErrorContains(t, err, tt.want)
				assert.Empty(t, data)
			}
			require.NoError(t, l.Close())
		}
	})

	t.Run("each address gets its own time", func(t *testing.T) {
		c, l := newChannel(t)
		recipients := []string{}
		for i := range 10 {
			recipients = append(recipients, fmt.Sprintf("slow%d@example.com", i))
		}
		c, err := c.(*Channel).WithRecipients(recipients)
		require.NoError(t, err)
		// Enough for a few of them only.
		c.(*Channel).commandTimeout = 500 * time.Millisecond
		got := make(chan string, 1)
		go func() {
			conn, err := l.Accept()
			if err != nil {
				got <- ""
				return
			}
			got <- serveSMTP(conn)
		}()
		require.NoError(t, c.Send(context.Background(), channeltest.Message))
		assert.Contains(t, <-got, "Subject: Subject")
	})

	t.Run("gives up on a server which never answers", func(t *testing.T) {
		c, _ := newChannel(t)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		assert.ErrorIs(t, c.Send(ctx, channeltest.Message), context.DeadlineExceeded)
	})

	t.Run("giving up closes the connection", func(t *testing.T) {
		c, l := newChannel(t)
		closed := make(chan error, 1)
		go func() {
			conn, err := l.Accept()
			if err != nil {
				closed <- err
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			_, err = io.Copy(io.Discard, conn)
			closed <- err
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		require.Error(t, c.Send(ctx, channeltest.Message))
		assert.NoError(t, <-closed, "the server sees the end of the connection, not its own deadline")
	})
}

func TestContent(t *testing.T) {
	to := []any{}
	for i := range 60 {
		to = append(to, fmt.Sprintf("Person %d <person%d@example.com>", i, i))
	}
	c, err := New(map[string]any{"host": "smtp.example.com:587", "from": "Udash é <udash@example.com>", "to": to})
	require.NoError(t, err)

	m := channel.Message{Subject: strings.Repeat("é", 300), Text: strings.Repeat("é", 2000) + "\n.\nend\n"}
	content := c.(*Channel).content(m, time.Now())
	for _, line := range strings.Split(string(content), "\r\n") {
		assert.LessOrEqual(t, len(line), 998)
	}

	parsed, err := mail.ReadMessage(bytes.NewReader(content))
	require.NoError(t, err)
	for _, name := range []string{"From", "Date", "MIME-Version", "Content-Type"} {
		assert.NotEmpty(t, parsed.Header.Get(name), name)
	}
	assert.Regexp(t, `^<\w+@example\.com>$`, parsed.Header.Get("Message-ID"))
	assert.Len(t, parsed.Header, 8, "no other header")
	recipients, err := parsed.Header.AddressList("To")
	require.NoError(t, err)
	assert.Len(t, recipients, 60)
	subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
	require.NoError(t, err)
	assert.Equal(t, m.Subject, subject)
	body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
	require.NoError(t, err)
	assert.Equal(t, strings.ReplaceAll(m.Text, "\n", "\r\n"), string(body))
}
