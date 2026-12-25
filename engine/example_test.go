package engine_test

import (
	"context"
	"fmt"
	"log"
	"net"
	"time"

	"github.com/JoshuaMart/voight/engine"
)

// A plain request is one connection, one send, one read.
func ExampleRun() {
	server, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	defer server.Close()
	go func() {
		conn, err := server.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.Read(make([]byte, 1024))
		conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello"))
	}()

	result, err := engine.Run(context.Background(), new(net.Dialer).DialContext, engine.Sequence{
		Target: engine.Target{Scheme: engine.SchemeHTTP, Host: "127.0.0.1", Port: server.Addr().(*net.TCPAddr).Port},
		Connections: []engine.Connection{{ID: "main", Steps: []engine.Step{
			engine.Send{Data: []byte("GET / HTTP/1.1\nHost: lab.test\n\n")},
			engine.Read{Responses: 1, Timeout: 5 * time.Second},
		}}},
	})
	if err != nil {
		log.Fatal(err)
	}
	exchange := result.Connection("main").Exchanges[0]
	fmt.Println(exchange.Response.Status, string(exchange.Response.Content()))
	fmt.Println(exchange.Request.Notices[0])
	// Output:
	// 200 hello
	// bare-lf at offset 14: line that ends with LF alone (3 times)
}
