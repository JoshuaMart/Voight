// Package giftcard is a small lab: a shop where a gift card is good once, and where
// what checks it and what marks it as used are two queries.
package giftcard

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	random "math/rand/v2"
	"net"
	"net/http"
	"sync"
	"time"
)

// A Shop has one account for each card that it sells.
type Shop struct {
	// query is what each query to its database takes. The race is open during one.
	query time.Duration

	mu    sync.Mutex
	cards map[string]*card // by code
	users map[string]*user // by session
}

type card struct {
	value int
	used  bool
	times int // how often it was credited
}

type user struct{ balance int }

// New opens a shop whose queries take a time.
func New(query time.Duration) *Shop {
	return &Shop{query: query, cards: map[string]*card{}, users: map[string]*user{}}
}

// Sell makes a card of 25, and the session of who has it.
func (s *Shop) Sell() (code, session string) {
	code, session = "GIFT-"+rand.Text()[:12], rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cards[code], s.users[session] = &card{value: 25}, &user{}
	return code, session
}

// Credited is how many times a card was credited: once, unless the race is won.
func (s *Shop) Credited(code string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cards[code].times
}

// do is a query: it is safe alone, and nothing ties two of them together.
func (s *Shop) do(change func()) {
	time.Sleep(s.query)
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// ServeHTTP answers POST /redeem, with a card in the field code.
func (s *Shop) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/redeem" {
		fmt.Fprintln(w, "The shop is open.")
		return
	}
	cookie, err := r.Cookie("session")
	if err != nil || r.Method != "POST" {
		http.Error(w, "sign in first", http.StatusUnauthorized)
		return
	}
	code := r.PostFormValue("code") // the whole request is there from now on
	var u *user
	var c *card
	used := false
	s.do(func() {
		if u, c = s.users[cookie.Value], s.cards[code]; c != nil {
			used = c.used
		}
	})
	switch {
	case u == nil || c == nil:
		http.Error(w, "no such card", http.StatusNotFound)
		return
	case used:
		http.Error(w, "this card was used already", http.StatusConflict)
		return
	}
	// The flaw: until the next query, the card is still good for another request.
	balance := 0
	s.do(func() {
		c.used = true
		c.times++
		u.balance += c.value
		balance = u.balance
	})
	fmt.Fprintf(w, "your balance is %d\n", balance)
}

// segment is what one packet carries of a TCP connection.
const segment = 1448

// A Network stands before a server, and holds each packet that goes to it for a time
// of its own, up to Jitter. No packet passes the one before it: TCP would not give it
// to the server. On its own, a local network is too even to show what a packet is for.
//
// A TLS record is taken as one packet, or several when it is larger than one.
type Network struct {
	Server string
	Jitter time.Duration
}

// Serve accepts connections until the listener closes.
func (n Network) Serve(listener net.Listener) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go n.pass(conn)
	}
}

func (n Network) pass(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", n.Server)
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		defer client.Close()
		io.Copy(client, server)
	}()
	type packet struct {
		data []byte
		at   time.Time
	}
	packets := make(chan packet, 1000)
	defer close(packets)
	go func() {
		for p := range packets {
			time.Sleep(time.Until(p.at))
			if _, err := server.Write(p.data); err != nil {
				server.Close()
			}
		}
	}()
	for {
		record, err := readRecord(client)
		if err != nil {
			return
		}
		for len(record) > 0 {
			size := min(len(record), segment)
			packets <- packet{record[:size], time.Now().Add(delay(n.Jitter))}
			record = record[size:]
		}
	}
}

func delay(most time.Duration) time.Duration {
	if most <= 0 {
		return 0
	}
	return random.N(most)
}

func readRecord(from io.Reader) ([]byte, error) {
	head := make([]byte, 5)
	if _, err := io.ReadFull(from, head); err != nil {
		return nil, err
	}
	if head[0] < 20 || head[0] > 23 {
		return nil, errors.New("giftcard: not TLS")
	}
	size := int(head[3])<<8 | int(head[4])
	record := append(head, make([]byte, size)...)
	_, err := io.ReadFull(from, record[5:])
	return record, err
}
