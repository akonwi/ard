package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

var (
	abusers  = flag.Int("abusers", 0, "workers that send malformed requests and hang up mid-request")
	abuseRan atomic.Int64
)

// abuse sends one of several bad requests and checks the server's answer,
// where it can give one.
func abuse(kind int) {
	abuseRan.Add(1)
	switch kind % 9 {
	case 0, 1, 2:
		bodies := []string{`{"title":`, `[1,2]`, `{"title":7,"body":""}`, `not json`, `{"title":"","body":""}`, "\xff\xfe", `{"title":"a","body":"` + strings.Repeat("x", 70000) + `"}`}
		body := bodies[(int(abuseRan.Load())+kind)%len(bodies)]
		resp, err := http.Post("http://"+*addr+"/notes", "application/json", strings.NewReader(body))
		if err != nil {
			fail("abuse bad json: %v", err)
			return
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 400 || !bytes.HasPrefix(data, []byte(`{"error":`)) {
			fail("abuse bad json %q: %d %q", trunc([]byte(body)), resp.StatusCode, trunc(data))
		}
	case 3:
		// Larger than the server takes: refused with 413 before it is read.
		status, err := raw("POST /notes HTTP/1.1\r\nHost: x\r\nContent-Length: 11000000\r\n\r\n", true)
		if err == nil && status != 413 {
			fail("abuse too large: %d", status)
		}
	case 4:
		status, err := raw("HELLO\r\n\r\n", true)
		if err == nil && status != 400 {
			fail("abuse not http: %d", status)
		}
	case 5:
		// A body cut short, then gone.
		raw("POST /notes HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n{\"ti", false)
	case 6:
		// Headers cut short, then gone.
		raw("GET /notes/1 HTTP/1.1\r\nHost: x", false)
	case 7:
		// A whole request, and gone before the answer.
		raw("POST /notes HTTP/1.1\r\nHost: x\r\nContent-Length: 27\r\n\r\n{\"title\":\"t\",\"body\":\"gone\"}", false)
	case 8:
		// Connects, says nothing for a while, and goes.
		conn, err := net.Dial("tcp", *addr)
		if err != nil {
			fail("abuse idle: %v", err)
			return
		}
		time.Sleep(200 * time.Millisecond)
		conn.Close()
	}
}

// raw writes bytes to a new connection, and reads the status line if asked.
func raw(text string, read bool) (int, error) {
	conn, err := net.Dial("tcp", *addr)
	if err != nil {
		fail("abuse dial: %v", err)
		return 0, err
	}
	defer conn.Close()
	conn.Write([]byte(text))
	if !read {
		return 0, nil
	}
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		fail("abuse %q: reading: %v", trunc([]byte(text)), err)
		return 0, err
	}
	var status int
	fmt.Sscanf(line, "HTTP/1.1 %d", &status)
	return status, nil
}

func init() {
	_ = http.StatusOK
}
