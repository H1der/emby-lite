package discovery

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
)

const (
	DefaultUDPPort   = 7359
	EmbyProbeMessage = "who is EmbyServer?"
)

// ServerInfoFunc supplies live server identity and custom discovery address ("", "BLOCKED", or "http(s)://host:port").
type ServerInfoFunc func() (serverID, serverName, customAddress string)

// Responder listens on UDP 7359 and answers Emby LAN server discovery broadcasts.
type Responder struct {
	listenAddr string
	httpPort   string
	infoFn     ServerInfoFunc

	mu     sync.Mutex
	conn   *net.UDPConn
	stopCh chan struct{}
	doneCh chan struct{}
}

// NewResponder creates an Emby UDP 7359 discovery responder.
func NewResponder(listenAddr, httpPort string, infoFn ServerInfoFunc) *Responder {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = fmt.Sprintf(":%d", DefaultUDPPort)
	}
	if strings.TrimSpace(httpPort) == "" {
		httpPort = "8096"
	}
	return &Responder{
		listenAddr: listenAddr,
		httpPort:   strings.TrimPrefix(strings.TrimSpace(httpPort), ":"),
		infoFn:     infoFn,
	}
}

// Start binds the UDP socket and begins answering Emby discovery requests.
// If the port is busy, returns an error so callers can log a warning without aborting startup.
func (r *Responder) Start() error {
	addr, err := net.ResolveUDPAddr("udp4", r.listenAddr)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return err
	}

	r.mu.Lock()
	r.conn = conn
	r.stopCh = make(chan struct{})
	r.doneCh = make(chan struct{})
	r.mu.Unlock()

	go r.serve(conn)
	return nil
}

// LocalAddr returns the bound UDP address (useful in tests binding ":0").
func (r *Responder) LocalAddr() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn == nil {
		return ""
	}
	return r.conn.LocalAddr().String()
}

// Stop closes the UDP socket and waits for the serve loop to exit.
func (r *Responder) Stop() {
	r.mu.Lock()
	conn := r.conn
	stopCh := r.stopCh
	doneCh := r.doneCh
	r.conn = nil
	r.mu.Unlock()

	if stopCh != nil {
		select {
		case <-stopCh:
		default:
			close(stopCh)
		}
	}
	if conn != nil {
		_ = conn.Close()
	}
	if doneCh != nil {
		<-doneCh
	}
}

func (r *Responder) serve(conn *net.UDPConn) {
	defer close(r.doneCh)
	buf := make([]byte, 1024)
	for {
		n, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-r.stopCh:
				return
			default:
				continue
			}
		}
		msg := strings.TrimSpace(string(buf[:n]))
		if !strings.EqualFold(msg, EmbyProbeMessage) {
			continue
		}
		payload, ok := r.BuildResponse()
		if !ok {
			continue
		}
		if _, wErr := conn.WriteToUDP(payload, remote); wErr != nil {
			slog.Debug("udp discovery write failed", "remote", remote.String(), "err", wErr)
		}
	}
}

// BuildResponse constructs the JSON discovery payload, returning (nil, false) when BLOCKED.
func (r *Responder) BuildResponse() ([]byte, bool) {
	serverID := "emby-lite-server"
	serverName := "Emby-Lite"
	customAddr := ""
	if r.infoFn != nil {
		serverID, serverName, customAddr = r.infoFn()
	}
	if strings.EqualFold(strings.TrimSpace(customAddr), "BLOCKED") {
		return nil, false
	}
	address := strings.TrimRight(strings.TrimSpace(customAddr), "/")
	if address == "" {
		address = fmt.Sprintf("http://%s:%s", detectLANIPv4(), r.httpPort)
	}
	resp := map[string]any{
		"Address":         address,
		"Id":              serverID,
		"Name":            serverName,
		"EndpointAddress": nil,
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return nil, false
	}
	return b, true
}

func detectLANIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
				if ip4 := ipNet.IP.To4(); ip4 != nil && !ip4.IsLoopback() && !ip4.IsLinkLocalUnicast() {
					return ip4.String()
				}
			}
		}
	}
	return "127.0.0.1"
}
