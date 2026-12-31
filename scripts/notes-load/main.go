// notes-load drives the notes service with create/read/update/list/delete
// cycles from many workers at once and checks every response body.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type note struct {
	ID        int64    `json:"id"`
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Tags      []string `json:"tags"`
	CreatedAt int64    `json:"created_at"`
	UpdatedAt int64    `json:"updated_at"`
}

type page struct {
	Notes []note `json:"notes"`
	Next  *int64 `json:"next"`
}

var (
	addr      = flag.String("addr", "127.0.0.1:20480", "server address")
	workers   = flag.Int("c", 16, "concurrent workers")
	duration  = flag.Duration("d", 0, "how long to run")
	total     = flag.Int64("n", 0, "how many requests to send (instead of -d)")
	closeConn = flag.Bool("close", false, "a new connection for every request")
	bodyMax   = flag.Int("body", 2000, "largest note body in bytes")
)

var (
	sent     atomic.Int64
	failures atomic.Int64
	failMu   sync.Mutex
	failLog  []string
)

func fail(format string, args ...any) {
	failures.Add(1)
	failMu.Lock()
	if len(failLog) < 20 {
		failLog = append(failLog, fmt.Sprintf(format, args...))
	}
	failMu.Unlock()
}

const alphabet = "abcdefghijklmnopqrstuvwxyz \"\\/\n\tüñï✓€𝄞<>&'"

func text(r *rand.Rand, n int) string {
	runes := []rune(alphabet)
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteRune(runes[r.Intn(len(runes))])
	}
	return b.String()
}

type worker struct {
	id     int
	client *http.Client
	r      *rand.Rand
	lat    []time.Duration
}

func (w *worker) do(method, path string, body []byte) (int, http.Header, []byte, bool) {
	sent.Add(1)
	req, _ := http.NewRequest(method, "http://"+*addr+path, bytes.NewReader(body))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	start := time.Now()
	resp, err := w.client.Do(req)
	if err != nil {
		fail("%s %s: %v", method, path, err)
		return 0, nil, nil, true
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	w.lat = append(w.lat, time.Since(start))
	if err != nil {
		fail("%s %s: reading body: %v", method, path, err)
		return 0, nil, nil, true
	}
	return resp.StatusCode, resp.Header, data, true
}

func same(got note, want note) bool {
	if len(got.Tags) != len(want.Tags) {
		return false
	}
	for i := range got.Tags {
		if got.Tags[i] != want.Tags[i] {
			return false
		}
	}
	return got.ID == want.ID && got.Title == want.Title && got.Body == want.Body
}

func (w *worker) tags() []string {
	// The worker's own tag, which only its one live note has, and others.
	tags := []string{fmt.Sprintf("w%d", w.id)}
	for i := w.r.Intn(4); i > 0; i-- {
		tags = append(tags, text(w.r, 1+w.r.Intn(8)))
	}
	return tags
}

func payloadOf(n note) []byte {
	b, _ := json.Marshal(map[string]any{"title": n.Title, "body": n.Body, "tags": n.Tags})
	return b
}

// cycle is one note's life: 8 requests.
func (w *worker) cycle(seq int) bool {
	in := note{Title: fmt.Sprintf("w%d-%d %s", w.id, seq, text(w.r, 10)), Body: text(w.r, w.r.Intn(*bodyMax+1)), Tags: w.tags()}
	payload := payloadOf(in)
	status, hdr, data, more := w.do("POST", "/notes", payload)
	if !more {
		return false
	}
	var made note
	if status != 201 || json.Unmarshal(data, &made) != nil || !same(made, note{ID: made.ID, Title: in.Title, Body: in.Body, Tags: in.Tags}) || made.ID <= 0 || made.CreatedAt != made.UpdatedAt {
		fail("create: %d %q", status, trunc(data))
		return true
	}
	if hdr.Get("Location") != fmt.Sprintf("/notes/%d", made.ID) {
		fail("create: location %q for %d", hdr.Get("Location"), made.ID)
	}
	path := fmt.Sprintf("/notes/%d", made.ID)

	status, _, data, more = w.do("GET", path, nil)
	if !more {
		return false
	}
	var got note
	if status != 200 || json.Unmarshal(data, &got) != nil || !same(got, made) {
		fail("read: %d %q want %d", status, trunc(data), made.ID)
	}

	// Again, which the server's cache answers.
	status, _, data, more = w.do("GET", path, nil)
	if !more {
		return false
	}
	got = note{}
	if status != 200 || json.Unmarshal(data, &got) != nil || !same(got, made) {
		fail("second read: %d %q want %d", status, trunc(data), made.ID)
	}

	changed := note{ID: made.ID, Title: in.Title + " (changed)", Body: text(w.r, w.r.Intn(*bodyMax+1)), Tags: w.tags()}
	payload = payloadOf(changed)
	status, _, data, more = w.do("PUT", path, payload)
	if !more {
		return false
	}
	got = note{}
	if status != 200 || json.Unmarshal(data, &got) != nil || !same(got, changed) || got.CreatedAt != made.CreatedAt || got.UpdatedAt < made.UpdatedAt {
		fail("update: %d %q", status, trunc(data))
	}

	status, _, data, more = w.do("GET", path, nil)
	if !more {
		return false
	}
	got = note{}
	if status != 200 || json.Unmarshal(data, &got) != nil || !same(got, changed) {
		fail("read after update: %d %q want %q", status, trunc(data), changed.Title)
	}

	// Every other cycle lists by id, and the rest by the worker's own tag,
	// which only this note has.
	var listPath string
	if seq%2 == 0 {
		listPath = fmt.Sprintf("/notes?after=%d&limit=1", made.ID-1)
	} else {
		listPath = fmt.Sprintf("/notes?tag=w%d&limit=5", w.id)
	}
	status, _, data, more = w.do("GET", listPath, nil)
	if !more {
		return false
	}
	var p page
	if status != 200 || json.Unmarshal(data, &p) != nil || len(p.Notes) != 1 || !same(p.Notes[0], changed) {
		fail("list %s: %d %q want %d", listPath, status, trunc(data), made.ID)
	}

	status, _, data, more = w.do("DELETE", path, nil)
	if !more {
		return false
	}
	if status != 204 || len(data) != 0 {
		fail("delete: %d %q", status, trunc(data))
	}

	status, _, data, more = w.do("GET", path, nil)
	if !more {
		return false
	}
	if status != 404 || string(data) != fmt.Sprintf(`{"error":"no note %d"}`, made.ID) {
		fail("read after delete: %d %q", status, trunc(data))
	}
	return true
}

func trunc(b []byte) string {
	if len(b) > 200 {
		return string(b[:200]) + "..."
	}
	return string(b)
}

func main() {
	flag.Parse()
	transport := &http.Transport{MaxIdleConnsPerHost: *workers, MaxIdleConns: *workers, DisableKeepAlives: *closeConn}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	deadline := time.Now().Add(*duration)
	ws := make([]*worker, *workers)
	var wg sync.WaitGroup
	start := time.Now()
	for i := range ws {
		ws[i] = &worker{id: i, client: client, r: rand.New(rand.NewSource(int64(i) + time.Now().UnixNano()))}
		wg.Add(1)
		go func(w *worker) {
			defer wg.Done()
			for seq := 0; ; seq++ {
				if *total == 0 && time.Now().After(deadline) {
					return
				}
				// A cycle once begun is finished, so every note made is
				// deleted and the server ends with what it began with.
				if *total > 0 && sent.Load() >= *total {
					return
				}
				if !w.cycle(seq) {
					return
				}
			}
		}(ws[i])
	}
	for i := 0; i < *abusers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for k := i; ; k++ {
				if *total == 0 && time.Now().After(deadline) {
					return
				}
				if *total > 0 && sent.Load() >= *total {
					return
				}
				abuse(k)
			}
		}(i)
	}
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				fmt.Fprintf(os.Stderr, "  %6.0fs  %d requests  %d failures\n", time.Since(start).Seconds(), sent.Load(), failures.Load())
			}
		}
	}()
	wg.Wait()
	close(stop)
	elapsed := time.Since(start)
	transport.CloseIdleConnections()
	var all []time.Duration
	for _, w := range ws {
		all = append(all, w.lat...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	pct := func(p float64) time.Duration {
		if len(all) == 0 {
			return 0
		}
		return all[int(float64(len(all)-1)*p)]
	}
	fmt.Printf("requests=%d failures=%d seconds=%.1f rps=%.0f p50=%s p90=%s p99=%s max=%s\n",
		len(all), failures.Load(), elapsed.Seconds(), float64(len(all))/elapsed.Seconds(),
		pct(0.5).Round(time.Microsecond), pct(0.9).Round(time.Microsecond), pct(0.99).Round(time.Microsecond), pct(1).Round(time.Microsecond))
	if *abusers > 0 {
		fmt.Printf("abuse=%d\n", abuseRan.Load())
	}
	for _, f := range failLog {
		fmt.Println("  FAIL", f)
	}
	if failures.Load() > 0 {
		os.Exit(1)
	}
}
