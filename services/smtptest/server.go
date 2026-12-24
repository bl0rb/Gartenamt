// Package smtptest stellt für Tests einen kleinen SMTP-Server auf 127.0.0.1
// bereit, das Gegenstück zu net/http/httptest.
package smtptest

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"testing"
)

// Options beschreibt das Verhalten des Servers. Der Nullwert ist ein Server mit
// STARTTLS, der jede Nachricht annimmt.
type Options struct {
	ImplicitTLS   bool                         // TLS ab Verbindungsaufbau statt STARTTLS
	NoStartTLS    bool                         // STARTTLS nicht anbieten
	Silent        bool                         // Verbindung annehmen, aber nie antworten
	Reject        string                       // diesen Empfänger ablehnen
	DropAfterData bool                         // Nachricht annehmen, dann ohne Antwort trennen
	DropOnQuit    bool                         // bei QUIT ohne Antwort trennen
	OnMessage     func(to string, data []byte) // vor der Annahme aufgerufen
}

type Message struct {
	To        string
	Data      []byte
	Encrypted bool
}

type Server struct {
	Port    int
	RootCAs *x509.CertPool
	Closed  chan struct{} // ein Eintrag je beendeter Verbindung

	mu       sync.Mutex
	messages []Message
}

// Start startet den Server für die Dauer des Tests.
func Start(t *testing.T, opts Options) *Server {
	t.Helper()

	// Selbst signiertes Zertifikat für 127.0.0.1 aus der Standardbibliothek.
	certSource := httptest.NewTLSServer(nil)
	config := &tls.Config{Certificates: certSource.TLS.Certificates}
	roots := x509.NewCertPool()
	roots.AddCert(certSource.Certificate())
	certSource.Close()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Port: listener.Addr().(*net.TCPAddr).Port, RootCAs: roots, Closed: make(chan struct{}, 100)}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { s.Closed <- struct{}{} }()
				defer conn.Close()
				s.serve(conn, config, opts)
			}()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		wg.Wait() // hängt, wenn die Anwendung eine Verbindung offen lässt
	})
	return s
}

// Messages liefert alle angenommenen Nachrichten.
func (s *Server) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.messages...)
}

func (s *Server) serve(conn net.Conn, config *tls.Config, opts Options) {
	if opts.Silent {
		io.Copy(io.Discard, conn)
		return
	}
	encrypted := opts.ImplicitTLS
	if encrypted {
		conn = tls.Server(conn, config)
	}
	text := textproto.NewConn(conn)
	text.PrintfLine("220 test ESMTP")

	var to string
	for {
		line, err := text.ReadLine()
		if err != nil {
			return
		}
		command, _, _ := strings.Cut(strings.ToUpper(line), " ")
		switch command {
		case "EHLO", "HELO":
			if !encrypted && !opts.NoStartTLS {
				text.PrintfLine("250-test")
				text.PrintfLine("250 STARTTLS")
			} else {
				text.PrintfLine("250 test")
			}
		case "STARTTLS":
			text.PrintfLine("220 bereit")
			conn = tls.Server(conn, config)
			text, encrypted = textproto.NewConn(conn), true
		case "RCPT":
			to = line[strings.Index(line, "<")+1 : strings.Index(line, ">")]
			if to == opts.Reject {
				text.PrintfLine("550 Postfach unbekannt")
			} else {
				text.PrintfLine("250 ok")
			}
		case "DATA":
			text.PrintfLine("354 los")
			data, err := readData(text.R)
			if err != nil {
				return
			}
			if opts.OnMessage != nil {
				opts.OnMessage(to, data)
			}
			s.mu.Lock()
			s.messages = append(s.messages, Message{To: to, Data: data, Encrypted: encrypted})
			s.mu.Unlock()
			if opts.DropAfterData {
				return
			}
			text.PrintfLine("250 angenommen")
		case "QUIT":
			if !opts.DropOnQuit {
				text.PrintfLine("221 bye")
			}
			return
		default:
			text.PrintfLine("250 ok")
		}
	}
}

// readData liest bis zum Punkt allein auf einer Zeile und lässt die Zeilenenden
// unverändert, damit Tests die tatsächlich übertragenen Zeilen prüfen können.
func readData(r *bufio.Reader) ([]byte, error) {
	var data []byte
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		if string(line) == ".\r\n" {
			return data, nil
		}
		if line[0] == '.' {
			line = line[1:]
		}
		data = append(data, line...)
	}
}
