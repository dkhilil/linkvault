package mail

import (
	"bufio"
	"encoding/base64"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// smtpRecorder is a stand-in SMTP server that offers AUTH, the way many relays
// do even when they also accept mail without it, and records what the client
// does.
type smtpRecorder struct {
	listener net.Listener
	mu       sync.Mutex
	commands []string
	done     chan struct{}
}

func newSMTPRecorder(t *testing.T) *smtpRecorder {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &smtpRecorder{listener: listener, done: make(chan struct{})}
	t.Cleanup(func() { listener.Close() })
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer close(s.done)
		defer conn.Close()
		s.serve(conn)
	}()
	return s
}

func (s *smtpRecorder) serve(conn net.Conn) {
	reader := bufio.NewReader(conn)
	reply := func(lines string) { conn.Write([]byte(lines + "\r\n")) }
	reply("220 smtp.test ESMTP")
	inData := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if inData {
			if line == "." {
				inData = false
				reply("250 queued")
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch command := strings.ToUpper(fields[0]); command {
		case "EHLO":
			reply("250-smtp.test\r\n250 AUTH PLAIN LOGIN")
		case "AUTH":
			user := ""
			if len(fields) > 2 {
				decoded, _ := base64.StdEncoding.DecodeString(fields[2])
				if parts := strings.Split(string(decoded), "\x00"); len(parts) > 1 {
					user = parts[1]
				}
			}
			s.record("AUTH " + user)
			reply("235 ok")
		case "DATA":
			inData = true
			reply("354 go")
		case "QUIT":
			reply("221 bye")
			return
		default:
			s.record(command)
			reply("250 ok")
		}
	}
}

func (s *smtpRecorder) record(command string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.commands = append(s.commands, command)
}

func (s *smtpRecorder) send(t *testing.T, emailServer string) []string {
	t.Helper()
	sender, err := NewSender(strings.ReplaceAll(emailServer, "ADDR", s.listener.Addr().String()), "linkwarden@lab.test", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := sender.send(t.Context(), "user@lab.test", "Test", "Hello", "<p>Hello</p>"); err != nil {
		t.Fatal(err)
	}
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commands
}

func TestSendLogsInOnlyWithCredentials(t *testing.T) {
	if got := newSMTPRecorder(t).send(t, "smtp://ADDR"); !reflect.DeepEqual(got, []string{"MAIL", "RCPT"}) {
		t.Errorf("without credentials: %v", got)
	}
	got := newSMTPRecorder(t).send(t, "smtp://smtp-user:smtp-pass@ADDR")
	if want := []string{"AUTH smtp-user", "MAIL", "RCPT"}; !reflect.DeepEqual(got, want) {
		t.Errorf("with credentials: %v", got)
	}
}
