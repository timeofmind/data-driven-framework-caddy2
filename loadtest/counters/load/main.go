// load: many clients add one to counters through every node of the
// five-node counters app (see ../README.md), each from the record as the node it asked has it
// (GET, then PUT with If-Match). A refused change (409) is made again. At
// the end each counter must be the number of additions that were answered
// as saved, on every node; and the values the saved additions wrote must be
// 1..n, each once. Two that wrote the same value: one was lost. A counter
// above its additions: one was counted twice.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ports   = []string{"19101", "19102", "19103", "19104", "19105"}
	cookie  string
	csrf    string
	client  = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 64}}
	logMu   sync.Mutex
	logFile *os.File
)

type op struct {
	T       string `json:"t"`
	Worker  int    `json:"w"`
	Node    int    `json:"node"`
	Counter int64  `json:"counter"`
	Slot    string `json:"slot"`
	ReadVer int64  `json:"read_ver"`
	Read    int64  `json:"read"`
	Wrote   int64  `json:"wrote"`
	Status  int    `json:"status"`
	NewVer  int64  `json:"new_ver,omitempty"`
	Got     int64  `json:"got,omitempty"` // the slot's value in the answer to the save
	Body    string `json:"body,omitempty"`
	Ms      int64  `json:"ms"`
}

func record(o op) {
	b, _ := json.Marshal(o)
	logMu.Lock()
	logFile.Write(append(b, '\n'))
	logMu.Unlock()
}

func call(method string, node int, path string, body any, ifMatch int64) (int, map[string]any, string) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, "http://127.0.0.1:"+ports[node]+"/api/v1"+path, rd)
	req.Header.Set("Cookie", cookie)
	if method != "GET" {
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Content-Type", "application/json")
	}
	if ifMatch != 0 {
		req.Header.Set("If-Match", fmt.Sprintf("\"%d\"", ifMatch))
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err.Error()
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	dec.Decode(&out)
	return resp.StatusCode, out, string(raw)
}

func num(v any) int64 {
	n, _ := v.(json.Number)
	i, _ := n.Int64()
	return i
}

type saved struct {
	mu sync.Mutex
	n  map[string]int  // counter/slot: additions answered as saved
	u  map[string]int  // answered neither as saved nor as refused
	w  map[string][]op // the saved additions
}

func key(id int64, slot string) string { return fmt.Sprintf("%d/%s", id, slot) }

// bump adds one to a slot through nodes, a different node at each try.
func bump(s *saved, w, node int, id int64, slot string) error {
	for try := 0; try < 2000; try++ {
		n := (node + try) % len(ports)
		st, rec, raw := call("GET", n, fmt.Sprintf("/counters/%d", id), nil, 0)
		if st != 200 {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		o := op{T: time.Now().Format("15:04:05.000000"), Worker: w, Node: n + 1, Counter: id, Slot: slot, ReadVer: num(rec["_version"]), Read: num(rec[slot])}
		o.Wrote = o.Read + 1
		t0 := time.Now()
		st, rec, raw = call("PUT", n, fmt.Sprintf("/counters/%d", id), map[string]any{slot: o.Wrote}, o.ReadVer)
		o.Status, o.Ms = st, time.Since(t0).Milliseconds()
		if st == 200 {
			o.NewVer, o.Got = num(rec["_version"]), num(rec[slot])
		} else {
			o.Body = raw
			if len(o.Body) > 300 {
				o.Body = o.Body[:300]
			}
		}
		record(o)
		switch {
		case st == 200:
			s.mu.Lock()
			s.n[key(id, slot)]++
			s.w[key(id, slot)] = append(s.w[key(id, slot)], o)
			s.mu.Unlock()
			return nil
		case st == 409:
			time.Sleep(time.Duration(1+try%5) * time.Millisecond)
		default:
			// Not known to be saved or refused: counted apart, and the
			// addition is not made again (it may have been taken).
			s.mu.Lock()
			s.u[key(id, slot)]++
			s.mu.Unlock()
			return nil
		}
	}
	return fmt.Errorf("counter %d %s: never taken", id, slot)
}

func main() {
	records := flag.Int("records", 6, "counters")
	workers := flag.Int("workers", 15, "workers on visits")
	each := flag.Int("each", 40, "additions by each worker")
	rounds := flag.Int("rounds", 1, "rounds, each on new counters; stops at the first that is wrong")
	jar := flag.String("jar", "work/jar", "curl cookie jar of a signed-in session (nodes.sh fresh makes one)")
	portList := flag.String("ports", strings.Join(ports, ","), "the nodes' HTTP ports on 127.0.0.1")
	out := flag.String("log", "ops.jsonl", "every save, as JSON lines")
	flag.Parse()
	ports = strings.Split(*portList, ",")
	b, err := os.ReadFile(*jar)
	if err != nil {
		panic(err)
	}
	var cs []string
	for _, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimPrefix(ln, "#HttpOnly_")
		f := strings.Split(ln, "\t")
		if len(f) == 7 && !strings.HasPrefix(ln, "#") {
			cs = append(cs, f[5]+"="+f[6])
		}
	}
	cookie = strings.Join(cs, "; ")
	_, me, _ := call("GET", 0, "/me", nil, 0)
	csrf, _ = me["csrf_token"].(string)
	if me["authenticated"] != true {
		panic("not signed in")
	}
	logFile, _ = os.Create(*out)
	defer logFile.Close()
	bad := 0
	for round := 1; round <= *rounds; round++ {
		if !oneRound(round, *records, *workers, *each) {
			bad++
			break
		}
	}
	if bad > 0 {
		os.Exit(1)
	}
}

func oneRound(round, records, workers, each int) bool {
	start := time.Now()
	var ids []int64
	for i := 0; i < records; i++ {
		st, rec, raw := call("POST", i%len(ports), "/counters", map[string]any{"name": fmt.Sprintf("c-%d-%d-%d", time.Now().UnixNano(), round, i)}, 0)
		if st != 201 {
			panic(fmt.Sprintf("create: %d %s", st, raw))
		}
		ids = append(ids, num(rec["id"]))
	}
	for _, id := range ids { // every node answers for every counter
		for n := range ports {
			for t := 0; ; t++ {
				if st, _, _ := call("GET", n, fmt.Sprintf("/counters/%d", id), nil, 0); st == 200 {
					break
				}
				if t > 1000 {
					panic("a node never answered for a new counter")
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
	}
	s := &saved{n: map[string]int{}, u: map[string]int{}, w: map[string][]op{}}
	var wg sync.WaitGroup
	var failed sync.Map
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if err := bump(s, w, (w+i)%len(ports), ids[i%records], "visits"); err != nil {
					failed.Store(w, err)
					return
				}
			}
		}(w)
	}
	for k, slot := range []string{"a", "b", "c"} { // three slots of one record, each its own worker's
		wg.Add(1)
		go func(k int, slot string) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if err := bump(s, 100+k, (k+i)%len(ports), ids[0], slot); err != nil {
					failed.Store(100+k, err)
					return
				}
			}
		}(k, slot)
	}
	wg.Wait()
	ok := true
	failed.Range(func(k, v any) bool { fmt.Println("worker", k, v); ok = false; return true })
	// Every node comes to say what was saved; wait for that, then judge.
	keys := make([]string, 0, len(s.n))
	for k := range s.n {
		keys = append(keys, k)
	}
	for k := range s.u {
		if _, in := s.n[k]; !in {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	read := func() map[string][]int64 {
		got := map[string][]int64{}
		for _, id := range ids {
			for n := range ports {
				_, rec, _ := call("GET", n, fmt.Sprintf("/counters/%d", id), nil, 0)
				for _, slot := range []string{"visits", "a", "b", "c"} {
					got[key(id, slot)] = append(got[key(id, slot)], num(rec[slot]))
				}
			}
		}
		return got
	}
	right := func(got map[string][]int64) bool {
		for _, k := range keys {
			for _, v := range got[k] {
				if v != int64(s.n[k]) {
					return false
				}
			}
		}
		return true
	}
	got := read()
	for end := time.Now().Add(20 * time.Second); !right(got) && time.Now().Before(end); got = read() {
		time.Sleep(200 * time.Millisecond)
	}
	total := 0
	for _, k := range keys {
		total += s.n[k]
		wrong := s.u[k] > 0
		for _, v := range got[k] {
			if v != int64(s.n[k]) {
				wrong = true
			}
		}
		// The saved additions wrote 1..n, each once.
		seen := map[int64][]op{}
		for _, o := range s.w[k] {
			seen[o.Wrote] = append(seen[o.Wrote], o)
		}
		for v, os := range seen {
			if len(os) > 1 {
				wrong = true
				fmt.Printf("round %d: %s: %d additions were answered as saved having written %d:\n", round, k, len(os), v)
				for _, o := range os {
					b, _ := json.Marshal(o)
					fmt.Printf("    %s\n", b)
				}
			}
		}
		if wrong {
			ok = false
			fmt.Printf("round %d: WRONG %s: saved %d, unknown %d, the nodes say %v\n", round, k, s.n[k], s.u[k], got[k])
		}
	}
	fmt.Printf("round %d: %d additions in %s: %v\n", round, total, time.Since(start).Round(time.Millisecond), map[bool]string{true: "right", false: "WRONG"}[ok])
	return ok
}
