package discovery

import (
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	firstQueryInterval = time.Second
	maxQueryInterval   = time.Hour
	// maxRecordTTL bounds how long an unreasonable advertised TTL is believed.
	maxRecordTTL = 75 * time.Minute
	// maxQuerySize keeps queries within one Ethernet frame.
	maxQuerySize          = 1400
	maxQuestionsPerPacket = 16
	refreshAttempts       = 4
)

var castService = dnsmessage.MustNewName("_googlecast._tcp.local.")

// schedule spaces continuous service queries as RFC 6762 section 5.2 requires:
// one second apart at first, then at doubling intervals up to an hour. Record
// maintenance, not repeated browsing, keeps known devices current.
type schedule struct {
	last, next time.Time
	interval   time.Duration
}

func (s *schedule) due(now time.Time) bool {
	if now.Before(s.next) {
		return false
	}
	if s.interval == 0 {
		s.interval = firstQueryInterval
	}
	s.last, s.next = now, now.Add(s.interval)
	s.interval = min(s.interval*2, maxQueryInterval)
	return true
}

// restart begins a new query series without breaking the minimum spacing.
func (s *schedule) restart() {
	s.interval = 0
	s.next = s.last.Add(firstQueryInterval)
}

type recordKey struct {
	kind dnsmessage.Type
	name string
	// target distinguishes the PTR records sharing the service name.
	target string
}

type lifetime struct {
	// Original names preserve case: responders may compare known answers bytewise.
	name, target dnsmessage.Name
	received     time.Time
	ttl          time.Duration
	jitter       time.Duration
	attempts     int
}

func newLifetime(name dnsmessage.Name, ttl time.Duration, now time.Time) lifetime {
	return lifetime{name: name, received: now, ttl: ttl, jitter: time.Duration(rand.Float64() * 0.02 * float64(ttl))}
}

func (l lifetime) expires() time.Time { return l.received.Add(l.ttl) }

// stale lists questions for device records nearing expiry, at 80, 85, 90 and 95%
// of their TTL. Records of unrelated services are never refreshed.
func (r *records) stale(now time.Time) []dnsmessage.Question {
	r.mu.Lock()
	defer r.mu.Unlock()
	hosts := map[string]bool{}
	for instance, srv := range r.srv {
		if isCastInstance(instance) {
			hosts[strings.ToLower(srv.Target.String())] = true
		}
	}
	var questions []dnsmessage.Question
	for key, l := range r.lifetimes {
		relevant := key.kind == dnsmessage.TypePTR || isCastInstance(key.name) || key.kind == dnsmessage.TypeA && hosts[key.name]
		if !relevant || l.attempts >= refreshAttempts {
			continue
		}
		threshold := func(attempt int) time.Time {
			return l.received.Add(l.ttl*time.Duration(80+5*attempt)/100 + l.jitter)
		}
		if now.Before(threshold(l.attempts)) {
			continue
		}
		// Skip thresholds that already passed, such as after a stalled process.
		for l.attempts < refreshAttempts && !now.Before(threshold(l.attempts)) {
			l.attempts++
		}
		r.lifetimes[key] = l
		q := dnsmessage.Question{Name: l.name, Type: key.kind, Class: dnsmessage.ClassINET}
		if !slices.Contains(questions, q) {
			questions = append(questions, q)
		}
	}
	return questions
}

// knownAnswers lists devices that need not reply to a service query. RFC 6762
// section 7.1 excludes records past half their lifetime.
func (r *records) knownAnswers(now time.Time) []dnsmessage.Resource {
	r.mu.Lock()
	defer r.mu.Unlock()
	var answers []dnsmessage.Resource
	for key, l := range r.lifetimes {
		remaining := l.expires().Sub(now)
		if key.kind != dnsmessage.TypePTR || remaining <= l.ttl/2 {
			continue
		}
		answers = append(answers, dnsmessage.Resource{
			Header: dnsmessage.ResourceHeader{Name: l.name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET, TTL: uint32(remaining / time.Second)},
			Body:   &dnsmessage.PTRResource{PTR: l.target},
		})
	}
	return answers
}

// queries packs everything that should be asked now. An empty result is normal.
func (r *records) queries(now time.Time, browse bool) ([][]byte, error) {
	questions := r.stale(now)
	service := dnsmessage.Question{Name: castService, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}
	if browse && !slices.Contains(questions, service) {
		questions = append(questions, service)
	}
	var packets [][]byte
	for chunk := range slices.Chunk(questions, maxQuestionsPerPacket) {
		m := dnsmessage.Message{Questions: chunk}
		if slices.Contains(chunk, service) {
			m.Answers = r.knownAnswers(now)
		}
		data, err := m.Pack()
		// Suppression is an optimization, so drop answers that do not fit.
		for err == nil && len(data) > maxQuerySize && len(m.Answers) > 0 {
			m.Answers = m.Answers[:len(m.Answers)/2]
			data, err = m.Pack()
		}
		if err != nil {
			return nil, err
		}
		packets = append(packets, data)
	}
	return packets, nil
}

func isCastInstance(name string) bool {
	return strings.HasSuffix(name, "."+castService.String())
}
