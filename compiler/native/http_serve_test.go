package native

import (
	"os/exec"
	"runtime"
	"testing"
)

// A server that runs out of file descriptors cannot accept the next
// connection for the moment. It must go on listening, and accept the
// connections that come once some are free again: a server that stopped
// would stop for good at its busiest.
//
// The program uses up its descriptors with listeners, leaves one for a
// client to connect with, and frees the rest once the server has had time
// to fail to accept that client. The system may drop that connection, as
// macOS does, so it is a second client that is answered. The program is
// run with few descriptors, so using them up is quick.
func TestHTTPServeOutlastsRunningOutOfDescriptors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("descriptor limits are set with ulimit")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh available")
	}
	const source = `use ard/async
use ard/http
use ard/net
use ard/time

use go:fmt

fn main() {
  let server = http::listen("127.0.0.1:0").expect("a port to listen at")
  let address = server.address()
  let stopped = Chan::new<Bool>(1)
  async::start(fn() {
    server.serve(fn() {
      fn(request: http::Request, response: &mut http::Response) {
        response.write_text("hello")
      }
    })
    stopped.send(true)
  })
  let held: &mut [net::Listener] = &mut []
  mut more = true
  while more {
    match net::listen("127.0.0.1:0") {
      ok(listener) => held.push(listener),
      err(_) => { more = false },
    }
  }
  held.at(held.size() - 1).expect("a listener").close()
  let conn = net::dial(address).expect("a connection")
  time::sleep(300 * time::millisecond)
  for listener in held.* {
    listener.close()
  }
  conn.close()
  let next = net::dial(address).expect("a second connection")
  next.write("GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n".bytes()).expect("sent")
  match next.read(4096, 5 * time::second) {
    ok(data) => fmt::Println(Str::split(Str::from(data), "\r\n").at(0).or("")),
    err(problem) => fmt::Println("no answer: {problem}"),
  }
  server.close()
  stopped.recv()
  fmt::Println("stopped once closed")
}
`
	binary := buildForTest(t, source)
	cmd := exec.Command("sh", "-c", `ulimit -n 64 && exec "$0"`, binary)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("program failed: %v\n%s", err, output)
	}
	want := "HTTP/1.1 200 OK\nstopped once closed\n"
	if string(output) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", output, want)
	}
}
