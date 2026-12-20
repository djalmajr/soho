package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The address and socket channels mirror @anomaly/tear's host channel. The
// reference is dist/host/channel.js:30-68 (socket target), 77-117 (dial and
// hello), and 127-285 (channel precedence). Keep the two channel kinds
// distinct: TEAR_CHANNEL_ADDR is a plain TCP address, while TEAR_SOCKET may
// be an IPC path or a loopback TCP address with a token hello.
var channelFDSPattern = regexp.MustCompile(`^\s*(\d+)\s*,\s*(\d+)\s*$`)
var channelSocketBracketPattern = regexp.MustCompile(`^\[(.+)\]:(\d+)$`)
var channelLoopbackPattern = regexp.MustCompile(`^127\.\d+\.\d+\.\d+$`)

// channelFds is the reference's channelFds: whitespace around the two
// decimal descriptors is allowed, and a malformed value means "not FDS" so
// openChannel can try the next channel (channel.js:119-121).
func channelFds(value string) (int, int, bool) {
	match := channelFDSPattern.FindStringSubmatch(value)
	if match == nil {
		return 0, 0, false
	}
	input, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, 0, false
	}
	output, err := strconv.Atoi(match[2])
	if err != nil {
		return 0, 0, false
	}
	return input, output, true
}

// channelAddrParts implements the address branch's last-colon rule
// (channel.js:180-183). A bare number is a port on 127.0.0.1; a colon at
// index zero is not a host/port separator. Brackets are removed only for
// the Go dialer, which expects an IPv6 host without them.
func channelAddrParts(value string) (string, int, error) {
	host := "127.0.0.1"
	portText := value
	if at := strings.LastIndex(value, ":"); at > 0 {
		host = value[:at]
		portText = value[at+1:]
	}
	port, ok := channelAddrPort(portText)
	if !ok {
		return "", 0, fmt.Errorf("TEAR_CHANNEL_ADDR %q is not a TCP port (0-65535)", value)
	}
	if len(host) >= 2 && strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return host, port, nil
}

// channelAddrPort is the Number conversion used by the reference's address
// branch (channel.js:182). It accepts the decimal forms Number accepts,
// including whitespace and exponents, and rejects non-integral or out-of-range
// ports before the dialer sees them.
func channelAddrPort(value string) (int, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, true
	}
	if strings.Contains(value, "_") {
		return 0, false
	}
	unsigned := value
	hasSign := false
	if strings.HasPrefix(unsigned, "+") || strings.HasPrefix(unsigned, "-") {
		hasSign = true
		unsigned = unsigned[1:]
	}
	if len(unsigned) > 2 && unsigned[0] == '0' {
		base := 0
		switch unsigned[1] {
		case 'x', 'X':
			base = 16
		case 'b', 'B':
			base = 2
		case 'o', 'O':
			base = 8
		}
		if base != 0 {
			// Number does not accept a sign with a non-decimal literal.
			if hasSign {
				return 0, false
			}
			parsed, err := strconv.ParseUint(unsigned[2:], base, 64)
			if err != nil || parsed > 65535 {
				return 0, false
			}
			return int(parsed), true
		}
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || math.Trunc(parsed) != parsed || parsed < 0 || parsed > 65535 {
		return 0, false
	}
	return int(parsed), true
}

// openChannelAddr opens the plain TCP channel used by the Windows
// child-host launcher (dst/system.js:461-489). There is no hello in this
// branch: the launcher has already accepted the connection.
func openChannelAddr(value string) (io.Reader, io.Writer, error) {
	host, port, err := channelAddrParts(value)
	if err != nil {
		return nil, nil, err
	}
	conn, err := net.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, nil, fmt.Errorf("TEAR_CHANNEL_ADDR %q: %w", value, err)
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	return conn, conn, nil
}

type channelSocketTCPTarget struct {
	host string
	port int
}

// channelSocketTarget parses TEAR_SOCKET exactly as tcpTarget does
// (channel.js:30-68). A path is returned as nil so dialChannelSocket uses an
// IPC socket; a tcp:// value that is not an address is an error.
func channelSocketTarget(value string) (*channelSocketTCPTarget, error) {
	text := strings.TrimSpace(value)
	prefixed := strings.HasPrefix(text, "tcp://")
	rest := text
	if prefixed {
		rest = rest[len("tcp://"):]
	}
	if strings.HasSuffix(rest, "/") {
		rest = strings.TrimSuffix(rest, "/")
	}
	if !prefixed && (strings.Contains(rest, "/") || strings.HasPrefix(rest, ".") || strings.HasPrefix(rest, "~")) {
		return nil, nil
	}
	var host, portText string
	if match := channelSocketBracketPattern.FindStringSubmatch(rest); match != nil {
		host, portText = match[1], match[2]
	} else if at := strings.LastIndex(rest, ":"); at > 0 && channelDigits(rest[at+1:]) {
		host, portText = rest[:at], rest[at+1:]
	} else if prefixed {
		return nil, fmt.Errorf("TEAR_SOCKET %s: tcp:// needs an address like 127.0.0.1:54321", value)
	} else {
		return nil, nil
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("TEAR_SOCKET %s: %s is not a TCP port (0-65535)", value, portText)
	}
	loopback := host == "localhost" || host == "::1" || channelLoopbackPattern.MatchString(host)
	if !loopback {
		return nil, fmt.Errorf("TEAR_SOCKET %s: a host dials a loopback address only (127.0.0.1:PORT, [::1]:PORT or localhost:PORT); reach another machine with adb reverse or a tunnel", value)
	}
	if host == "localhost" {
		host = "127.0.0.1"
	}
	return &channelSocketTCPTarget{host: host, port: int(port)}, nil
}

func channelDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// dialChannelSocket dials TEAR_SOCKET and writes the JSON hello before the
// request stream starts (channel.js:77-117). The hello fields and their
// order are v, hello, name, and token only when the token is non-empty.
func dialChannelSocket(target string) (net.Conn, error) {
	name := "main"
	if value, ok := os.LookupEnv("TEAR_HOST"); ok {
		name = value
	}
	token := os.Getenv("TEAR_SOCKET_TOKEN")
	// The reference validates the hello strings before it parses or dials the
	// target, so a bad name or token wins over a target error (channel.js:
	// 77-85).
	if !utf8.ValidString(name) {
		return nil, fmt.Errorf("dial: the host's name holds half a character (a lone surrogate): %q", name)
	}
	if !utf8.ValidString(token) {
		return nil, fmt.Errorf("dial: the host's token holds half a character (a lone surrogate): %q", token)
	}
	tcp, err := channelSocketTarget(target)
	if err != nil {
		return nil, err
	}
	network, address := "unix", target
	if tcp != nil {
		network = "tcp"
		address = net.JoinHostPort(tcp.host, strconv.Itoa(tcp.port))
	}
	conn, err := net.Dial(network, address)
	if err != nil {
		return nil, err
	}
	if tcp != nil {
		if tcpConn, ok := conn.(*net.TCPConn); ok {
			_ = tcpConn.SetNoDelay(true)
		}
	}
	hello := struct {
		V     int    `json:"v"`
		Hello string `json:"hello"`
		Name  string `json:"name"`
		Token string `json:"token,omitempty"`
	}{V: protocolVersion, Hello: "host", Name: name, Token: token}
	encoded, err := json.Marshal(hello)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	encoded = append(encoded, '\n')
	if err := writeChannelAll(conn, encoded); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func openChannelSocket(target string) (io.Reader, io.Writer, error) {
	conn, err := dialChannelSocket(target)
	if err != nil {
		return nil, nil, err
	}
	// The token belongs to this host, not to any app it starts. The
	// reference deletes it only after a successful socket dial (channel.js:
	// 268-274).
	_ = os.Unsetenv("TEAR_SOCKET_TOKEN")
	return conn, conn, nil
}

func writeChannelAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := writer.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// closeChannel closes the network connection after serve returns. FDS and
// stdio keep their existing process-lifetime files, as in the reference's
// channel-specific done functions.
func closeChannel(in io.Reader) {
	if conn, ok := in.(net.Conn); ok {
		_ = conn.Close()
		return
	}
	if file, ok := in.(*os.File); ok && file != os.Stdin {
		// The FDS branch destroys its input stream; stdio is left alone.
		_ = file.Close()
	}
}
