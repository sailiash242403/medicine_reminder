package main

import (
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

type visitor struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// IPLimiter is a per-client-IP token bucket limiter.
type IPLimiter struct {
	mu       sync.Mutex
	visitors map[string]*visitor
	every    time.Duration // one token is added per this interval
	burst    int
}

func NewIPLimiter(every time.Duration, burst int) *IPLimiter {
	l := &IPLimiter{
		visitors: make(map[string]*visitor),
		every:    every,
		burst:    burst,
	}
	go l.cleanup()
	return l
}

func (l *IPLimiter) get(ip string) *rate.Limiter {
	l.mu.Lock()
	defer l.mu.Unlock()

	v, ok := l.visitors[ip]
	if !ok {
		v = &visitor{limiter: rate.NewLimiter(rate.Every(l.every), l.burst)}
		l.visitors[ip] = v
	}
	v.lastSeen = time.Now()
	return v.limiter
}

// cleanup drops idle entries so the map cannot grow forever.
func (l *IPLimiter) cleanup() {
	for range time.Tick(time.Minute) {
		l.mu.Lock()
		for ip, v := range l.visitors {
			if time.Since(v.lastSeen) > 10*time.Minute {
				delete(l.visitors, ip)
			}
		}
		l.mu.Unlock()
	}
}

// clientIP uses the TCP peer address. If you run behind a reverse proxy or
// load balancer, read the real client IP from the header your proxy sets
// (e.g. X-Forwarded-For) ONLY from trusted proxies, otherwise it can be spoofed.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (l *IPLimiter) Middleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !l.get(clientIP(r)).Allow() {
			w.Header().Set("Retry-After", "30")
			writeJSON(w, http.StatusTooManyRequests, ErrorResponse{"too many requests, slow down"})
			return
		}
		next(w, r)
	}
}
