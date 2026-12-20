package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// These tests drive openChannel and serve, the same path main uses. The
// listeners are loopback-only and have deadlines so a missing channel fails
// instead of leaving a goroutine behind.
func soh848ClearChannelEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{"TEAR_CHANNEL_FDS", "TEAR_CHANNEL_ADDR", "TEAR_SOCKET", "TEAR_SOCKET_TOKEN", "TEAR_HOST"} {
		t.Setenv(name, "")
	}
}

func soh848Listener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on loopback: %v", err)
	}
	if tcp, ok := ln.(*net.TCPListener); ok {
		if err := tcp.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			ln.Close()
			t.Fatalf("set listener deadline: %v", err)
		}
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

type soh848AcceptResult struct {
	conn net.Conn
	err  error
}

func soh848Accept(ln net.Listener) <-chan soh848AcceptResult {
	ch := make(chan soh848AcceptResult, 1)
	go func() {
		conn, err := ln.Accept()
		ch <- soh848AcceptResult{conn: conn, err: err}
	}()
	return ch
}

func soh848Serve(in io.Reader, out io.Writer) <-chan error {
	ch := make(chan error, 1)
	go func() {
		ch <- serve(in, out, func(req Request) (*Reply, error) {
			return newReply(req.ID, []string{nodeName}).okResult(req.Op), nil
		})
	}()
	return ch
}

func soh848CloseReader(in io.Reader) {
	if closer, ok := in.(io.Closer); ok {
		_ = closer.Close()
	}
}

func soh848ReadReply(t *testing.T, input io.Reader) map[string]any {
	t.Helper()
	line, err := bufio.NewReader(input).ReadString('\n')
	if err != nil {
		t.Fatalf("read reply: %v", err)
	}
	var reply map[string]any
	if err := json.Unmarshal([]byte(line), &reply); err != nil {
		t.Fatalf("reply is not JSON: %v (%q)", err, line)
	}
	return reply
}

func soh848CheckReply(t *testing.T, reply map[string]any) {
	t.Helper()
	if reply["id"] != float64(1) || reply["ok"] != true || reply["result"] != "describe" {
		t.Fatalf("reply = %+v, want id 1, ok=true and result describe", reply)
	}
}

func TestChannelAddrServesLoopback(t *testing.T) {
	soh848ClearChannelEnv(t)
	ln := soh848Listener(t)
	t.Setenv("TEAR_CHANNEL_ADDR", ln.Addr().String())
	accepted := soh848Accept(ln)
	in, out, err := openChannel()
	if err != nil {
		t.Fatalf("openChannel with TEAR_CHANNEL_ADDR: %v", err)
	}
	var conn net.Conn
	select {
	case result := <-accepted:
		if result.err != nil {
			t.Fatalf("accept address channel: %v", result.err)
		}
		conn = result.conn
	case <-time.After(5 * time.Second):
		t.Fatal("TEAR_CHANNEL_ADDR did not connect to the loopback listener")
	}
	defer conn.Close()
	if _, ok := os.LookupEnv("TEAR_CHANNEL_ADDR"); ok {
		t.Fatal("openChannel left TEAR_CHANNEL_ADDR in the environment")
	}
	serveDone := soh848Serve(in, out)
	defer soh848CloseReader(in)
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(conn, `{"v":4,"id":1,"op":"describe"}`); err != nil {
		t.Fatalf("write request: %v", err)
	}
	// The first line from the host must be the reply, not a socket hello.
	soh848CheckReply(t, soh848ReadReply(t, conn))
	_ = conn.Close()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("serve over address channel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not finish after the address channel closed")
	}
}

func TestChannelAddrClose(t *testing.T) {
	soh848ClearChannelEnv(t)
	ln := soh848Listener(t)
	t.Setenv("TEAR_CHANNEL_ADDR", ln.Addr().String())
	accepted := soh848Accept(ln)
	in, _, err := openChannel()
	if err != nil {
		t.Fatalf("openChannel with TEAR_CHANNEL_ADDR: %v", err)
	}
	var conn net.Conn
	select {
	case result := <-accepted:
		if result.err != nil {
			t.Fatalf("accept address channel: %v", result.err)
		}
		conn = result.conn
	case <-time.After(5 * time.Second):
		t.Fatal("TEAR_CHANNEL_ADDR did not connect to the loopback listener")
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	closeChannel(in)
	one := make([]byte, 1)
	if n, err := conn.Read(one); n != 0 || err != io.EOF {
		t.Fatalf("closeChannel read = %d, %v; want EOF", n, err)
	}
}

func TestChannelAddrPortNumberForms(t *testing.T) {
	for _, tc := range []struct {
		value string
		port  int
		ok    bool
	}{
		{value: "1234", port: 1234, ok: true},
		{value: " 42 ", port: 42, ok: true},
		{value: "1e3", port: 1000, ok: true},
		{value: "0x10", port: 16, ok: true},
		{value: "0b10", port: 2, ok: true},
		{value: "0o10", port: 8, ok: true},
		{value: "1.5", ok: false},
		{value: "-1", ok: false},
		{value: "65536", ok: false},
	} {
		t.Run(tc.value, func(t *testing.T) {
			port, ok := channelAddrPort(tc.value)
			if ok != tc.ok || ok && port != tc.port {
				t.Fatalf("channelAddrPort(%q) = %d, %v; want %d, %v", tc.value, port, ok, tc.port, tc.ok)
			}
		})
	}
}

func TestChannelAddrRejectsMalformed(t *testing.T) {
	for _, addr := range []string{"not-an-address", "127.0.0.1:not-a-port", "127.0.0.1:70000"} {
		t.Run(addr, func(t *testing.T) {
			soh848ClearChannelEnv(t)
			t.Setenv("TEAR_CHANNEL_ADDR", addr)
			if _, _, err := openChannel(); err == nil {
				t.Fatalf("openChannel accepted malformed TEAR_CHANNEL_ADDR %q", addr)
			}
		})
	}
}

func TestChannelSocketTokenHello(t *testing.T) {
	for _, tc := range []struct {
		name     string
		token    string
		accepted bool
	}{
		{name: "accepted", token: "expected-token", accepted: true},
		{name: "refused", token: "wrong-token", accepted: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			soh848ClearChannelEnv(t)
			ln := soh848Listener(t)
			t.Setenv("TEAR_SOCKET", "tcp://"+ln.Addr().String())
			t.Setenv("TEAR_SOCKET_TOKEN", tc.token)
			t.Setenv("TEAR_HOST", "host-from-env")
			accepted := soh848Accept(ln)
			in, out, err := openChannel()
			if err != nil {
				t.Fatalf("openChannel with TEAR_SOCKET: %v", err)
			}
			defer soh848CloseReader(in)
			if _, ok := os.LookupEnv("TEAR_SOCKET_TOKEN"); ok {
				t.Fatal("openChannel left TEAR_SOCKET_TOKEN in the environment")
			}
			var conn net.Conn
			select {
			case result := <-accepted:
				if result.err != nil {
					t.Fatalf("accept socket channel: %v", result.err)
				}
				conn = result.conn
			case <-time.After(5 * time.Second):
				t.Fatal("TEAR_SOCKET did not connect to the loopback listener")
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err != nil {
				t.Fatalf("read token hello: %v", err)
			}
			var hello map[string]any
			if err := json.Unmarshal([]byte(line), &hello); err != nil {
				t.Fatalf("hello is not JSON: %v (%q)", err, line)
			}
			if hello["v"] != float64(4) || hello["hello"] != "host" || hello["name"] != "host-from-env" || hello["token"] != tc.token {
				t.Fatalf("hello = %+v, want v=4, hello=host, name and token %q", hello, tc.token)
			}
			// The listener independently accepts only the expected token. A
			// wrong token is refused by closing before any request is sent.
			listenerAccepted := hello["token"] == "expected-token"
			if listenerAccepted != tc.accepted {
				t.Fatalf("listener accepted=%v, want %v", listenerAccepted, tc.accepted)
			}
			if !tc.accepted {
				return
			}
			serveDone := soh848Serve(in, out)
			if _, err := fmt.Fprintln(conn, `{"v":4,"id":1,"op":"describe"}`); err != nil {
				t.Fatalf("write request after hello: %v", err)
			}
			soh848CheckReply(t, soh848ReadReply(t, conn))
			_ = conn.Close()
			select {
			case err := <-serveDone:
				if err != nil {
					t.Fatalf("serve over socket: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("serve did not finish after the socket closed")
			}
		})
	}
}

func TestChannelSocketRefusesNonLoopback(t *testing.T) {
	soh848ClearChannelEnv(t)
	t.Setenv("TEAR_SOCKET", "example.com:12345")
	if _, _, err := openChannel(); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback TEAR_SOCKET error = %v, want a loopback refusal", err)
	}
}

// TestChannelSocketTargetRefusesNonLoopback exercises the real target parser
// without dialing a non-loopback host. It is the safe discriminating case for
// the loopback-guard mutant; the openChannel test above covers the full path.
func TestChannelSocketTargetRefusesNonLoopback(t *testing.T) {
	if _, err := channelSocketTarget("example.com:12345"); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("non-loopback target error = %v, want a loopback refusal", err)
	}
}

func TestChannelPrecedence(t *testing.T) {
	t.Run("fds before address and socket", func(t *testing.T) {
		soh848ClearChannelEnv(t)
		ln := soh848Listener(t)
		t.Setenv("TEAR_CHANNEL_ADDR", ln.Addr().String())
		t.Setenv("TEAR_SOCKET", ln.Addr().String())
		requestR, requestW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		replyR, replyW, err := os.Pipe()
		if err != nil {
			requestR.Close()
			requestW.Close()
			t.Fatal(err)
		}
		defer requestR.Close()
		defer requestW.Close()
		defer replyR.Close()
		defer replyW.Close()
		t.Setenv("TEAR_CHANNEL_FDS", fmt.Sprintf("%d,%d", requestR.Fd(), replyW.Fd()))
		in, out, err := openChannel()
		if err != nil {
			t.Fatalf("openChannel with FDS: %v", err)
		}
		if _, ok := in.(*os.File); !ok {
			t.Fatalf("FDS did not win over ADDR/SOCKET: reader is %T, want *os.File", in)
		}
		serveDone := soh848Serve(in, out)
		if _, err := fmt.Fprintln(requestW, `{"v":4,"id":1,"op":"describe"}`); err != nil {
			t.Fatal(err)
		}
		_ = requestW.Close()
		soh848CheckReply(t, soh848ReadReply(t, replyR))
		select {
		case err := <-serveDone:
			if err != nil {
				t.Fatalf("serve over FDS: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("serve did not finish over FDS")
		}
		if _, ok := os.LookupEnv("TEAR_CHANNEL_FDS"); ok {
			t.Fatal("openChannel left TEAR_CHANNEL_FDS in the environment")
		}
		soh848CloseReader(in)
	})

	t.Run("address before socket", func(t *testing.T) {
		soh848ClearChannelEnv(t)
		addrListener := soh848Listener(t)
		socketListener := soh848Listener(t)
		t.Setenv("TEAR_CHANNEL_ADDR", addrListener.Addr().String())
		t.Setenv("TEAR_SOCKET", socketListener.Addr().String())
		addrAccepted := soh848Accept(addrListener)
		socketAccepted := soh848Accept(socketListener)
		in, out, err := openChannel()
		if err != nil {
			t.Fatalf("openChannel with ADDR and SOCKET: %v", err)
		}
		defer soh848CloseReader(in)
		select {
		case result := <-addrAccepted:
			if result.err != nil {
				t.Fatal(result.err)
			}
			result.conn.Close()
		case <-time.After(5 * time.Second):
			t.Fatal("ADDR did not win over SOCKET")
		}
		select {
		case result := <-socketAccepted:
			if result.conn != nil {
				result.conn.Close()
			}
			t.Fatal("SOCKET connected despite ADDR")
		case <-time.After(100 * time.Millisecond):
		}
		_ = out
	})

	t.Run("stdio fallback", func(t *testing.T) {
		soh848ClearChannelEnv(t)
		oldIn, oldOut := os.Stdin, os.Stdout
		stdinR, stdinW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stdoutR, stdoutW, err := os.Pipe()
		if err != nil {
			stdinR.Close()
			stdinW.Close()
			t.Fatal(err)
		}
		os.Stdin, os.Stdout = stdinR, stdoutW
		defer func() {
			os.Stdin, os.Stdout = oldIn, oldOut
			stdinR.Close()
			stdinW.Close()
			stdoutR.Close()
			stdoutW.Close()
		}()
		in, out, err := openChannel()
		if err != nil {
			t.Fatalf("openChannel stdio fallback: %v", err)
		}
		if in != stdinR || out != stdoutW {
			t.Fatalf("stdio fallback returned %T/%T, want the current stdin/stdout", in, out)
		}
		serveDone := soh848Serve(in, out)
		if _, err := fmt.Fprintln(stdinW, `{"v":4,"id":1,"op":"describe"}`); err != nil {
			t.Fatal(err)
		}
		_ = stdinW.Close()
		soh848CheckReply(t, soh848ReadReply(t, stdoutR))
		select {
		case err := <-serveDone:
			if err != nil {
				t.Fatalf("serve over stdio: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("serve did not finish over stdio")
		}
	})
}
