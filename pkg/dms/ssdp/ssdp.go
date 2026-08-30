package ssdp

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/ipv4"
)

const (
	AddrString = "239.255.255.250:1900"
	rootDevice = "upnp:rootdevice"
	aliveNTS   = "ssdp:alive"
	byebyeNTS  = "ssdp:byebye"

	// maxMX bounds the M-SEARCH MX header per the UPnP spec. Clamping also
	// prevents int64 overflow in the response-delay calculation, which
	// crashed the process via rand.Int63n on a negative value.
	maxMX = 5
)

// parseMX parses and clamps an M-SEARCH MX header value to [1, maxMX].
func parseMX(ctx context.Context, header string) (uint, error) {
	i, err := strconv.ParseUint(header, 0, 0)
	if err != nil {
		return 0, err
	}
	if i < 1 {
		i = 1
	}
	if i > maxMX {
		i = maxMX
	}
	return uint(i), nil
}

var (
	NetAddr *net.UDPAddr
)

func init() {
	var err error
	NetAddr, err = net.ResolveUDPAddr("udp4", AddrString)
	if err != nil {
		slog.Error("could not resolve SSDP address", "addr", AddrString, "error", err)
		panic(err)
	}
}

type badStringError struct {
	what string
	str  string
}

func (e *badStringError) Error() string { return fmt.Sprintf("%s %q", e.what, e.str) }

func ReadRequest(ctx context.Context, b *bufio.Reader) (req *http.Request, err error) {
	tp := textproto.NewReader(b)
	var s string
	if s, err = tp.ReadLine(); err != nil {
		return nil, err
	}
	defer func() {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
	}()

	var f []string
	// TODO a split that only allows N values?
	if f = strings.SplitN(s, " ", 3); len(f) < 3 {
		return nil, &badStringError{"malformed request line", s}
	}
	if f[1] != "*" {
		return nil, &badStringError{"bad URL request", f[1]}
	}
	req = &http.Request{
		Method: f[0],
	}
	var ok bool
	if req.ProtoMajor, req.ProtoMinor, ok = http.ParseHTTPVersion(strings.TrimSpace(f[2])); !ok {
		return nil, &badStringError{"malformed HTTP version", f[2]}
	}

	mimeHeader, err := tp.ReadMIMEHeader()
	if err != nil {
		return nil, err
	}
	req.Header = http.Header(mimeHeader)
	return
}

type Server struct {
	conn           *net.UDPConn
	Interface      net.Interface
	Server         string
	Services       []string
	Devices        []string
	Location       func(net.IP) string
	UUID           string
	NotifyInterval time.Duration
	closed         chan struct{}
}

func makeConn(ctx context.Context, ifi net.Interface) (ret *net.UDPConn, err error) {
	ret, err = net.ListenMulticastUDP("udp", &ifi, NetAddr)
	if err != nil {
		return
	}
	p := ipv4.NewPacketConn(ret)
	if err := p.SetMulticastTTL(2); err != nil {
		slog.WarnContext(ctx, "error setting multicast TTL", "error", err)
	}
	if err := p.SetMulticastLoopback(true); err != nil {
		slog.WarnContext(ctx, "error setting multicast loopback", "error", err)
	}
	return
}

func (me *Server) serve(ctx context.Context) {
	for {
		b := make([]byte, me.Interface.MTU)
		n, addr, err := me.conn.ReadFromUDP(b)
		select {
		case <-me.closed:
			return
		default:
		}
		if err != nil {
			slog.ErrorContext(ctx, "error reading from UDP socket", "error", err)
			break
		}
		go me.handle(ctx, b[:n], addr)
	}
}

func (me *Server) Init(ctx context.Context) (err error) {
	me.closed = make(chan struct{})
	me.conn, err = makeConn(ctx, me.Interface)
	return
}

func (me *Server) Close(ctx context.Context) {
	close(me.closed)
	me.sendByeBye(ctx)
	me.conn.Close()
}

func (me *Server) Serve(ctx context.Context) (err error) {
	go me.serve(ctx)
	for {
		addrs, err := me.Interface.Addrs()
		if err != nil {
			return err
		}
		for _, addr := range addrs {
			ip := func() net.IP {
				switch val := addr.(type) {
				case *net.IPNet:
					return val.IP
				case *net.IPAddr:
					return val.IP
				}
				slog.DebugContext(ctx, "unexpected addr type", "addr", addr)
				return nil
			}()
			if ip == nil {
				continue
			}
			extraHdrs := [][2]string{
				{"CACHE-CONTROL", fmt.Sprintf("max-age=%d", 5*me.NotifyInterval/2/time.Second)},
				{"LOCATION", me.Location(ip)},
			}
			me.notifyAll(ctx, aliveNTS, extraHdrs)
		}
		time.Sleep(me.NotifyInterval)
	}
}

func (me *Server) usnFromTarget(target string) string {
	if target == me.UUID {
		return target
	}
	return me.UUID + "::" + target
}

func (me *Server) makeNotifyMessage(target, nts string, extraHdrs [][2]string) []byte {
	lines := [...][2]string{
		{"HOST", AddrString},
		{"NT", target},
		{"NTS", nts},
		{"SERVER", me.Server},
		{"USN", me.usnFromTarget(target)},
	}
	buf := &bytes.Buffer{}
	fmt.Fprint(buf, "NOTIFY * HTTP/1.1\r\n")
	writeHdr := func(keyValue [2]string) {
		fmt.Fprintf(buf, "%s: %s\r\n", keyValue[0], keyValue[1])
	}
	for _, pair := range lines {
		writeHdr(pair)
	}
	for _, pair := range extraHdrs {
		writeHdr(pair)
	}
	fmt.Fprint(buf, "\r\n")
	return buf.Bytes()
}

func (me *Server) send(ctx context.Context, buf []byte, addr *net.UDPAddr) {
	if n, err := me.conn.WriteToUDP(buf, addr); err != nil {
		slog.ErrorContext(ctx, "error writing to UDP socket", "error", err)
	} else if n != len(buf) {
		slog.WarnContext(ctx, "short write", "written", n, "total", len(buf))
	}
}

func (me *Server) delayedSend(ctx context.Context, delay time.Duration, buf []byte, addr *net.UDPAddr) {
	go func() {
		select {
		case <-time.After(delay):
			me.send(ctx, buf, addr)
		case <-me.closed:
		}
	}()
}

func (me *Server) sendByeBye(ctx context.Context) {
	for _, type_ := range me.allTypes() {
		buf := me.makeNotifyMessage(type_, byebyeNTS, nil)
		me.send(ctx, buf, NetAddr)
	}
}

func (me *Server) notifyAll(ctx context.Context, nts string, extraHdrs [][2]string) {
	for _, type_ := range me.allTypes() {
		buf := me.makeNotifyMessage(type_, nts, extraHdrs)
		delay := time.Duration(rand.Int63n(int64(100 * time.Millisecond)))
		me.delayedSend(ctx, delay, buf, NetAddr)
	}
}

func (me *Server) allTypes() (ret []string) {
	for _, a := range [][]string{
		{rootDevice, me.UUID},
		me.Devices,
		me.Services,
	} {
		ret = append(ret, a...)
	}
	return
}

func (me *Server) handle(ctx context.Context, buf []byte, sender *net.UDPAddr) {
	req, err := ReadRequest(ctx, bufio.NewReader(bytes.NewReader(buf)))
	if err != nil {
		slog.DebugContext(ctx, "error parsing SSDP request", "error", err)
		return
	}
	if req.Method != "M-SEARCH" || req.Header.Get("man") != `"ssdp:discover"` {
		return
	}
	var mx uint
	if req.Header.Get("Host") == AddrString {
		mxHeader := req.Header.Get("mx")
		i, err := parseMX(ctx, mxHeader)
		if err != nil {
			slog.DebugContext(ctx, "invalid mx header", "mx", mxHeader, "error", err)
			return
		}
		mx = i
	} else {
		mx = 1
	}
	types := func(st string) []string {
		if st == "ssdp:all" {
			return me.allTypes()
		}
		for _, t := range me.allTypes() {
			if t == st {
				return []string{t}
			}
		}
		return nil
	}(req.Header.Get("st"))
	for _, ip := range func() (ret []net.IP) {
		addrs, err := me.Interface.Addrs()
		if err != nil {
			slog.ErrorContext(ctx, "error getting interface addresses", "error", err)
			return
		}
		for _, addr := range addrs {
			if ip, ok := func() (net.IP, bool) {
				switch data := addr.(type) {
				case *net.IPNet:
					if data.Contains(sender.IP) {
						return data.IP, true
					}
					return nil, false
				case *net.IPAddr:
					return data.IP, true
				}
				slog.DebugContext(ctx, "unexpected addr type", "addr", addr)
				return nil, false
			}(); ok {
				ret = append(ret, ip)
			}
		}
		return
	}() {
		for _, type_ := range types {
			resp := me.makeResponse(ctx, ip, type_, req)
			if resp == nil {
				continue
			}
			delay := time.Duration(rand.Int63n(int64(time.Second) * int64(mx)))
			me.delayedSend(ctx, delay, resp, sender)
		}
	}
}

func (me *Server) makeResponse(ctx context.Context, ip net.IP, targ string, req *http.Request) (ret []byte) {
	resp := &http.Response{
		StatusCode: 200,
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     make(http.Header),
		Request:    req,
	}
	for _, pair := range [...][2]string{
		{"CACHE-CONTROL", fmt.Sprintf("max-age=%d", 5*me.NotifyInterval/2/time.Second)},
		{"EXT", ""},
		{"LOCATION", me.Location(ip)},
		{"SERVER", me.Server},
		{"ST", targ},
		{"USN", me.usnFromTarget(targ)},
	} {
		resp.Header.Set(pair[0], pair[1])
	}
	buf := &bytes.Buffer{}
	if err := resp.Write(buf); err != nil {
		slog.ErrorContext(ctx, "error writing SSDP response", "error", err)
		return nil
	}
	return buf.Bytes()
}
