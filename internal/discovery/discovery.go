package discovery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

type Device struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Model string `json:"model"`
	Host  string `json:"host"`
	Port  int    `json:"port"`
}

// interfaceCheckSeconds is how often continuous discovery looks for network changes.
const interfaceCheckSeconds = 10

type records struct {
	mu        sync.Mutex
	txt       map[string]map[string]string
	srv       map[string]dnsmessage.SRVResource
	ips       map[string]string
	lifetimes map[recordKey]lifetime
}

func newRecords() *records {
	return &records{txt: map[string]map[string]string{}, srv: map[string]dnsmessage.SRVResource{}, ips: map[string]string{}}
}

func (r *records) ingest(data []byte) {
	var m dnsmessage.Message
	// Queries, including our own looped back, carry known answers with reduced
	// TTLs. Only responses describe the current state of a device.
	if m.Unpack(data) != nil || !m.Header.Response {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lifetimes == nil {
		r.lifetimes = make(map[recordKey]lifetime)
	}
	now := time.Now()
	all := append(append(m.Answers, m.Authorities...), m.Additionals...)
	for _, a := range all {
		name := strings.ToLower(a.Header.Name.String())
		life := newLifetime(a.Header.Name, min(time.Duration(a.Header.TTL)*time.Second, maxRecordTTL), now)
		key := recordKey{kind: a.Header.Type, name: name}
		switch b := a.Body.(type) {
		case *dnsmessage.PTRResource:
			if name != castService.String() {
				continue
			}
			key.target = strings.ToLower(b.PTR.String())
			life.target = b.PTR
		case *dnsmessage.TXTResource:
			p := map[string]string{}
			for _, v := range b.TXT {
				k, val, ok := strings.Cut(v, "=")
				if ok {
					p[k] = val
				}
			}
			r.txt[name] = p
		case *dnsmessage.SRVResource:
			r.srv[name] = *b
		case *dnsmessage.AResource:
			r.ips[name] = net.IP(b.A[:]).String()
		default:
			continue
		}
		r.lifetimes[key] = life
	}
}

// Discover uses IPv4 mDNS directly and does not require a system discovery daemon.
func Discover(ctx context.Context) ([]Device, error) {
	return discover(ctx, "", newRecords(), nil)
}

// Find returns as soon as all address records for the selected receiver arrive.
func Find(ctx context.Context, id string) (Device, error) {
	if id == "" {
		return Device{}, errors.New("receiver ID is empty")
	}
	devices, err := discover(ctx, id, newRecords(), nil)
	if err != nil {
		return Device{}, err
	}
	for _, d := range devices {
		if d.ID == id {
			return d, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return Device{}, err
	}
	return Device{}, errors.New("selected receiver not found")
}

// multicastInterfaces returns interfaces able to carry IPv4 discovery, and a
// fingerprint that changes when sockets must be reopened to follow them.
func multicastInterfaces() ([]net.Interface, string, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, "", err
	}
	var usable []net.Interface
	var fingerprint strings.Builder
	for _, iface := range all {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		found := false
		for _, address := range addresses {
			if n, ok := address.(*net.IPNet); ok && n.IP.To4() != nil {
				found = true
				fmt.Fprintf(&fingerprint, "%d %s %s\n", iface.Index, iface.Name, n)
			}
		}
		if found {
			usable = append(usable, iface)
		}
	}
	return usable, fingerprint.String(), nil
}

// discover runs until the context ends or the receiver id is resolved. With a
// browser it also publishes changes, and returns early to follow interface changes.
func discover(ctx context.Context, id string, r *records, browser *Browser) ([]Device, error) {
	interfaces, fingerprint, err := multicastInterfaces()
	if err != nil {
		return nil, err
	}
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	updated := make(chan struct{}, 1)
	failed := make(chan error, 1)
	var wg sync.WaitGroup
	var connections []*net.UDPConn
	for _, iface := range interfaces {
		conn, err := net.ListenMulticastUDP("udp4", &iface, group)
		if err != nil {
			continue
		}
		pc := ipv4.NewPacketConn(conn)
		if pc.SetMulticastInterface(&iface) != nil {
			conn.Close()
			continue
		}
		if pc.SetMulticastTTL(255) != nil {
			conn.Close()
			continue
		}
		connections = append(connections, conn)
		wg.Add(1)
		go func() {
			defer wg.Done()
			b := make([]byte, 65536)
			for {
				n, _, err := conn.ReadFromUDP(b)
				if err != nil {
					select {
					case failed <- err:
					default:
					}
					return
				}
				r.ingest(b[:n])
				select {
				case updated <- struct{}{}:
				default:
				}
			}
		}()
	}
	if len(connections) == 0 {
		return nil, errors.New("no usable IPv4 multicast interface; configure a receiver address manually")
	}
	defer func() {
		for _, c := range connections {
			c.Close()
		}
		wg.Wait()
	}()
	var browse schedule
	send := func() error {
		now := time.Now()
		packets, err := r.queries(now, browse.due(now))
		if err != nil {
			return err
		}
		for _, packet := range packets {
			for _, c := range connections {
				_, _ = c.WriteToUDP(packet, group)
			}
		}
		return nil
	}
	if err := send(); err != nil {
		return nil, err
	}
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return r.devices(), nil
		case err := <-failed:
			if browser != nil {
				return nil, fmt.Errorf("receive discovery replies: %w", err)
			}
		case <-updated:
			if browser != nil {
				r.expire(time.Now())
				browser.publish(r.devices())
			}
			if id != "" {
				for _, d := range r.devices() {
					if d.ID == id {
						return []Device{d}, nil
					}
				}
			}
		case <-timer.C:
			if browser != nil {
				r.expire(time.Now())
				browser.publish(r.devices())
				if browser.refresh.Swap(false) {
					browse.restart()
				}
				ticks++
				if ticks%interfaceCheckSeconds == 0 {
					if _, current, err := multicastInterfaces(); err == nil && current != fingerprint {
						return nil, nil
					}
				}
			}
			if err := send(); err != nil {
				return nil, err
			}
		}
	}
}

func (r *records) devices() []Device {
	r.mu.Lock()
	defer r.mu.Unlock()
	var devices []Device
	for instance, srv := range r.srv {
		if !isCastInstance(instance) {
			continue
		}
		p := r.txt[instance]
		host := r.ips[strings.ToLower(srv.Target.String())]
		if host == "" || p["fn"] == "" || p["id"] == "" {
			continue
		}
		devices = append(devices, Device{ID: p["id"], Name: p["fn"], Model: p["md"], Host: host, Port: int(srv.Port)})
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].Name < devices[j].Name })
	return devices
}

func (r *records) expire(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, life := range r.lifetimes {
		if now.Before(life.expires()) {
			continue
		}
		// Withdrawing the service entry is a goodbye for the whole device.
		if key.kind == dnsmessage.TypePTR && life.ttl == 0 {
			r.remove(recordKey{kind: dnsmessage.TypeTXT, name: key.target})
			r.remove(recordKey{kind: dnsmessage.TypeSRV, name: key.target})
		}
		r.remove(key)
	}
}

// remove requires r.mu.
func (r *records) remove(key recordKey) {
	switch key.kind {
	case dnsmessage.TypeTXT:
		delete(r.txt, key.name)
	case dnsmessage.TypeSRV:
		delete(r.srv, key.name)
	case dnsmessage.TypeA:
		delete(r.ips, key.name)
	}
	delete(r.lifetimes, key)
}
