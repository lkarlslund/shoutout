package discovery

import (
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func castResponse(t *testing.T, ttl uint32) []byte {
	t.Helper()
	instance := dnsmessage.MustNewName("Room-ID._googlecast._tcp.local.")
	host := dnsmessage.MustNewName("Speaker.local.")
	header := func(name dnsmessage.Name, kind dnsmessage.Type) dnsmessage.ResourceHeader {
		return dnsmessage.ResourceHeader{Name: name, Type: kind, Class: dnsmessage.ClassINET, TTL: ttl}
	}
	data, err := (&dnsmessage.Message{
		Header:  dnsmessage.Header{Response: true},
		Answers: []dnsmessage.Resource{{Header: header(castService, dnsmessage.TypePTR), Body: &dnsmessage.PTRResource{PTR: instance}}},
		Additionals: []dnsmessage.Resource{
			{Header: header(instance, dnsmessage.TypeTXT), Body: &dnsmessage.TXTResource{TXT: []string{"fn=Room", "id=one"}}},
			{Header: header(instance, dnsmessage.TypeSRV), Body: &dnsmessage.SRVResource{Target: host, Port: 8009}},
			{Header: header(host, dnsmessage.TypeA), Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}}},
			{Header: header(dnsmessage.MustNewName("Printer.local."), dnsmessage.TypeA), Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 9}}},
		},
	}).Pack()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func unpack(t *testing.T, packets [][]byte) dnsmessage.Message {
	t.Helper()
	if len(packets) != 1 {
		t.Fatalf("got %d packets, want 1", len(packets))
	}
	var m dnsmessage.Message
	if err := m.Unpack(packets[0]); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestServiceQueriesBackOff(t *testing.T) {
	var s schedule
	start := time.Now()
	var sent []time.Duration
	for elapsed := time.Duration(0); elapsed <= 24*time.Hour; elapsed += time.Second {
		if s.due(start.Add(elapsed)) {
			sent = append(sent, elapsed)
		}
	}
	previous := time.Duration(0)
	for i := 1; i < len(sent); i++ {
		gap := sent[i] - sent[i-1]
		if want := min(max(time.Second, previous*2), time.Hour); gap != want {
			t.Fatalf("query %d after %v, want %v", i, gap, want)
		}
		previous = gap
	}
	if previous != time.Hour {
		t.Fatalf("interval settled at %v", previous)
	}
	now := s.last
	s.restart()
	if s.due(now.Add(999*time.Millisecond)) || !s.due(now.Add(time.Second)) {
		t.Fatal("restart ignored minimum spacing")
	}
}

func TestKnownDevicesAreSuppressed(t *testing.T) {
	r := newRecords()
	now := time.Now()
	if m := unpack(t, must(r.queries(now, true))); len(m.Questions) != 1 || len(m.Answers) != 0 {
		t.Fatalf("first query: %+v", m)
	}
	r.ingest(castResponse(t, 120))
	m := unpack(t, must(r.queries(now.Add(10*time.Second), true)))
	if len(m.Answers) != 1 || m.Response {
		t.Fatalf("known answers: %+v", m)
	}
	answer := m.Answers[0]
	if answer.Body.(*dnsmessage.PTRResource).PTR.String() != "Room-ID._googlecast._tcp.local." || answer.Header.TTL < 109 || answer.Header.TTL > 110 {
		t.Fatalf("known answer must keep case and carry remaining TTL: %+v", answer)
	}
	// Past half its lifetime a record must be answered again.
	if m := unpack(t, must(r.queries(now.Add(61*time.Second), true))); len(m.Answers) != 0 {
		t.Fatal("suppressed an ageing record")
	}
}

func TestExpiringRecordsAreRefreshed(t *testing.T) {
	r := newRecords()
	r.ingest(castResponse(t, 100))
	now := time.Now()
	if packets := must(r.queries(now.Add(79*time.Second), false)); len(packets) != 0 {
		t.Fatal("refreshed too early")
	}
	attempts := 0
	for elapsed := 79; elapsed < 100; elapsed++ {
		packets := must(r.queries(now.Add(time.Duration(elapsed)*time.Second), false))
		if len(packets) == 0 {
			continue
		}
		for _, q := range unpack(t, packets).Questions {
			if q.Name.String() == "Printer.local." {
				t.Fatal("refreshed a record of another service")
			}
			if q.Type == dnsmessage.TypeSRV {
				attempts++
			}
		}
	}
	if attempts != 4 {
		t.Fatalf("%d refresh attempts, want 4", attempts)
	}
	r.ingest(castResponse(t, 100))
	if packets := must(r.queries(time.Now().Add(79*time.Second), false)); len(packets) != 0 {
		t.Fatal("reply did not renew the record")
	}
}

func TestQueriesDoNotRefreshRecords(t *testing.T) {
	r := newRecords()
	r.ingest(castResponse(t, 120))
	key := recordKey{kind: dnsmessage.TypePTR, name: castService.String(), target: "room-id._googlecast._tcp.local."}
	before := r.lifetimes[key]
	r.ingest(must(r.queries(time.Now().Add(30*time.Second), true))[0])
	if r.lifetimes[key] != before {
		t.Fatal("looped-back known answer changed the cache")
	}
}

func TestServiceGoodbyeRemovesDevice(t *testing.T) {
	r := newRecords()
	r.ingest(castResponse(t, 120))
	if len(r.devices()) != 1 {
		t.Fatal("device missing")
	}
	data, err := (&dnsmessage.Message{Header: dnsmessage.Header{Response: true}, Answers: []dnsmessage.Resource{{
		Header: dnsmessage.ResourceHeader{Name: castService, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET},
		Body:   &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName("Room-ID._googlecast._tcp.local.")},
	}}}).Pack()
	if err != nil {
		t.Fatal(err)
	}
	r.ingest(data)
	r.expire(time.Now())
	if len(r.devices()) != 0 {
		t.Fatal("service goodbye ignored")
	}
}

func must(packets [][]byte, err error) [][]byte {
	if err != nil {
		panic(err)
	}
	return packets
}
